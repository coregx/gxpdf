package gxpdf

import (
	"context"
	"fmt"
	"unicode/utf16"

	"github.com/coregx/gxpdf/internal/parser"
	"github.com/coregx/gxpdf/logging"
)

const (
	// maxStructureResolveDepth bounds chains of indirect references followed
	// while resolving structure objects (destinations, actions, parents).
	maxStructureResolveDepth = 32
	// maxNamedDestinations bounds the number of named destinations indexed per
	// document.
	maxNamedDestinations = 100000
	// maxNameTreeWalkNodes bounds the number of name tree nodes visited.
	maxNameTreeWalkNodes = 100000
	// maxNameTreeDepth bounds the nesting of /Kids in a name tree.
	maxNameTreeDepth = 32
)

// documentStructure is the immutable per-Document index of page references and
// named destinations. It is built once via Document.structureOnce and never
// mutated afterwards, so concurrent readers may share it.
type documentStructure struct {
	pageCount    int
	pageByObjNum map[int]int
	pageByDict   map[*parser.Dictionary]int
	// namedRaw holds the raw destination value of each named destination (from
	// the catalog /Dests dictionary or /Names /Dests name tree).
	namedRaw map[string]parser.PdfObject
	// namedDests maps every named destination to its 0-based page index, or -1
	// when the destination does not resolve to a page of this document.
	namedDests map[string]int
}

// structureIssueKind labels a non-fatal content-level anomaly found by a
// tolerant structure walk (annotations, outline, destinations).
type structureIssueKind string

const (
	issueUnresolvedReference structureIssueKind = "unresolved-reference"
	issueSkippedEntry        structureIssueKind = "skipped-entry"
	issueInvalidValue        structureIssueKind = "invalid-value"
	issueCycleOrDuplicate    structureIssueKind = "cycle-or-duplicate"
	issueLimitExceeded       structureIssueKind = "limit-exceeded"
)

// structureIssue is one non-fatal anomaly recorded during a structure walk.
type structureIssue struct {
	Kind    structureIssueKind
	Scope   string
	Page    int // 1-based page number; 0 when not page-specific
	Object  int // indirect object number when known
	Message string
}

// issueSink collects tolerated content-level anomalies during one walk.
// Structural corruption is returned as an error; the sink records only what
// the tolerant walkers skip or reduce to zero values.
type issueSink struct {
	issues      []structureIssue
	logWarnings bool
}

func (s *issueSink) add(kind structureIssueKind, scope string, page, object int, msg string) {
	if s == nil {
		return
	}
	s.issues = append(s.issues, structureIssue{
		Kind:    kind,
		Scope:   scope,
		Page:    page,
		Object:  object,
		Message: msg,
	})
	if s.logWarnings {
		logging.Logger().Warn(msg,
			"scope", scope,
			"kind", string(kind),
			"page", page,
			"object", object)
	}
}

// docContext returns the Document context, or context.Background when unset.
func (d *Document) docContext() context.Context {
	if d.ctx != nil {
		return d.ctx
	}
	return context.Background()
}

// pageNumberIndex validates a 1-based page number and converts it to a 0-based
// index.
func (d *Document) pageNumberIndex(pageNum int) (int, error) {
	count, err := d.reader.GetPageCount()
	if err != nil {
		return 0, err
	}
	if pageNum < 1 || pageNum > count {
		return 0, fmt.Errorf("page %d out of range (1-%d): %w", pageNum, count, ErrPageNotFound)
	}
	return pageNum - 1, nil
}

// docStructure returns the per-Document structure index, building it on first
// use. Safe for concurrent callers.
func (d *Document) docStructure() (*documentStructure, error) {
	d.structureOnce.Do(func() {
		d.structure, d.structureErr = buildDocumentStructure(d.docContext(), d.reader)
	})
	if d.structureErr != nil {
		return nil, d.structureErr
	}
	return d.structure, nil
}

func buildDocumentStructure(ctx context.Context, r *parser.Reader) (*documentStructure, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	st := &documentStructure{
		pageByObjNum: make(map[int]int),
		pageByDict:   make(map[*parser.Dictionary]int),
		namedRaw:     make(map[string]parser.PdfObject),
		namedDests:   make(map[string]int),
	}
	count, err := r.GetPageCount()
	if err != nil {
		return nil, err
	}
	st.pageCount = count
	for i := 0; i < count; i++ {
		if i%256 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		page, err := r.GetPageWithContext(ctx, i)
		if err != nil {
			return nil, fmt.Errorf("page %d: %w", i+1, err)
		}
		st.pageByDict[page] = i
		objNum, err := r.PageObjectNumber(i)
		if err != nil {
			return nil, fmt.Errorf("page %d object number: %w", i+1, err)
		}
		if objNum > 0 {
			st.pageByObjNum[objNum] = i
		}
	}
	if err := st.loadNamedDestinations(ctx, r); err != nil {
		return nil, err
	}
	return st, nil
}

// loadNamedDestinations collects named destinations from the catalog /Dests
// dictionary and the /Names /Dests name tree, then resolves each to a page.
func (st *documentStructure) loadNamedDestinations(ctx context.Context, r *parser.Reader) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	catalog, err := r.GetCatalog()
	if err != nil || catalog == nil {
		return nil
	}
	if dests := resolvePDFDict(r, catalog.Get("Dests")); dests != nil {
		for _, key := range dests.Keys() {
			if len(st.namedRaw) >= maxNamedDestinations {
				logging.Logger().Warn("named destinations exceed limit, remaining entries ignored")
				break
			}
			st.namedRaw[key] = dests.Get(key)
		}
	}
	if names := resolvePDFDict(r, catalog.Get("Names")); names != nil {
		if root := resolvePDFDict(r, names.Get("Dests")); root != nil {
			if err := st.walkNameTree(ctx, r, root); err != nil {
				return err
			}
		}
	}
	resolved := 0
	for name := range st.namedRaw {
		if resolved%256 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		resolved++
		st.resolveNamedDest(r, name, 0, make(map[string]struct{}))
	}
	return nil
}

type nameTreeFrame struct {
	node  *parser.Dictionary
	depth int
}

// walkNameTree adds every key/value pair of a /Names /Dests tree to namedRaw.
// The walk is iterative and bounded by node count, depth, cycles and the total
// number of named destinations.
func (st *documentStructure) walkNameTree(ctx context.Context, r *parser.Reader, root *parser.Dictionary) error {
	visitedDicts := make(map[*parser.Dictionary]struct{})
	visitedRefs := make(map[int]struct{})
	stack := []nameTreeFrame{{node: root, depth: 1}}
	nodes := 0
	for len(stack) > 0 {
		if nodes%256 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if nodes >= maxNameTreeWalkNodes || len(st.namedRaw) >= maxNamedDestinations {
			logging.Logger().Warn("named destination tree exceeds limits, remaining entries ignored")
			return nil
		}
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		nodes++
		if top.node == nil {
			continue
		}
		if _, seen := visitedDicts[top.node]; seen {
			continue
		}
		visitedDicts[top.node] = struct{}{}
		st.addNameTreeEntries(r, top.node)
		if top.depth < maxNameTreeDepth {
			st.pushNameTreeKids(r, top.node, top.depth+1, visitedRefs, &stack)
		}
	}
	return nil
}

// addNameTreeEntries adds the key/value pairs of one name tree node's /Names
// array to namedRaw.
func (st *documentStructure) addNameTreeEntries(r *parser.Reader, node *parser.Dictionary) {
	namesObj := node.Get("Names")
	if namesObj == nil {
		return
	}
	arr, ok := resolvePDFObject(r, namesObj).(*parser.Array)
	if !ok || arr == nil {
		return
	}
	for i := 0; i+1 < arr.Len(); i += 2 {
		if len(st.namedRaw) >= maxNamedDestinations {
			return
		}
		key, ok := pdfDestinationName(r, arr.Get(i))
		if !ok {
			continue
		}
		st.namedRaw[key] = arr.Get(i + 1)
	}
}

// pushNameTreeKids pushes the resolvable /Kids nodes of one name tree node onto
// the walk stack, skipping already visited references and malformed entries.
func (st *documentStructure) pushNameTreeKids(
	r *parser.Reader,
	node *parser.Dictionary,
	childDepth int,
	visitedRefs map[int]struct{},
	stack *[]nameTreeFrame,
) {
	kidsObj := node.Get("Kids")
	if kidsObj == nil {
		return
	}
	kids, ok := resolvePDFObject(r, kidsObj).(*parser.Array)
	if !ok || kids == nil {
		return
	}
	for i := kids.Len() - 1; i >= 0; i-- {
		kid := kids.Get(i)
		if ref, isRef := kid.(*parser.IndirectReference); isRef {
			if ref == nil || ref.Number <= 0 {
				continue
			}
			if _, seen := visitedRefs[ref.Number]; seen {
				continue
			}
			visitedRefs[ref.Number] = struct{}{}
		}
		dict, ok := resolvePDFObject(r, kid).(*parser.Dictionary)
		if !ok || dict == nil {
			continue
		}
		*stack = append(*stack, nameTreeFrame{node: dict, depth: childDepth})
	}
}

// pdfDestinationName returns the text of a name tree key (a PDF string or name).
func pdfDestinationName(r *parser.Reader, obj parser.PdfObject) (string, bool) {
	switch v := resolvePDFObject(r, obj).(type) {
	case *parser.String:
		if v == nil {
			return "", false
		}
		return decodePDFTextString(v.Value()), true
	case *parser.Name:
		if v == nil {
			return "", false
		}
		return v.Value(), true
	default:
		return "", false
	}
}

// resolveNamedDest resolves one named destination to a 0-based page index, or
// -1 when unresolved. Results are cached in namedDests; seen prevents cycles.
func (st *documentStructure) resolveNamedDest(r *parser.Reader, name string, depth int, seen map[string]struct{}) int {
	if idx, ok := st.namedDests[name]; ok {
		return idx
	}
	if depth > maxStructureResolveDepth {
		return -1
	}
	raw, ok := st.namedRaw[name]
	if !ok {
		return -1
	}
	if _, cycling := seen[name]; cycling {
		return -1
	}
	seen[name] = struct{}{}
	idx := st.resolveDestPage(r, raw, depth+1, seen)
	delete(seen, name)
	st.namedDests[name] = idx
	return idx
}

// resolveDestPage resolves a destination object (a destination array, a
// dictionary with /D, or a named destination) to a 0-based page index, or -1
// when it cannot be resolved to a page of this document.
func (st *documentStructure) resolveDestPage(r *parser.Reader, obj parser.PdfObject, depth int, seen map[string]struct{}) int {
	if obj == nil || depth > maxStructureResolveDepth {
		return -1
	}
	switch v := resolvePDFObject(r, obj).(type) {
	case *parser.Array:
		if v == nil {
			return -1
		}
		return st.pageFromDestArray(r, v, depth, seen)
	case *parser.Dictionary:
		if v == nil {
			return -1
		}
		if d := v.Get("D"); d != nil {
			return st.resolveDestPage(r, d, depth+1, seen)
		}
		if d := v.Get("Dest"); d != nil {
			return st.resolveDestPage(r, d, depth+1, seen)
		}
		return -1
	case *parser.Name:
		if v == nil {
			return -1
		}
		return st.resolveNamedDest(r, v.Value(), depth+1, seen)
	case *parser.String:
		if v == nil {
			return -1
		}
		return st.resolveNamedDest(r, decodePDFTextString(v.Value()), depth+1, seen)
	default:
		return -1
	}
}

func (st *documentStructure) pageFromDestArray(r *parser.Reader, arr *parser.Array, depth int, seen map[string]struct{}) int {
	if arr.Len() == 0 {
		return -1
	}
	first := arr.Get(0)
	if ref, ok := first.(*parser.IndirectReference); ok && ref != nil && ref.Number > 0 {
		if idx, found := st.pageByObjNum[ref.Number]; found {
			return idx
		}
	}
	switch v := resolvePDFObject(r, first).(type) {
	case *parser.Dictionary:
		if v == nil {
			return -1
		}
		if idx, found := st.pageByDict[v]; found {
			return idx
		}
		return -1
	case *parser.Integer:
		if v == nil {
			return -1
		}
		num := v.Value()
		if num >= 0 && num < int64(st.pageCount) {
			return int(num)
		}
		return -1
	case *parser.Name:
		if v == nil {
			return -1
		}
		return st.resolveNamedDest(r, v.Value(), depth+1, seen)
	case *parser.String:
		if v == nil {
			return -1
		}
		return st.resolveNamedDest(r, decodePDFTextString(v.Value()), depth+1, seen)
	default:
		return -1
	}
}

// dictInternalDestinationPage resolves the internal destination of an
// annotation or outline item dictionary: its /Dest entry when present, else
// the /D entry of a /GoTo action. It returns a 0-based page index or -1 when
// there is no internal destination or it cannot be resolved.
func (st *documentStructure) dictInternalDestinationPage(r *parser.Reader, dict *parser.Dictionary) int {
	if destObj := dict.Get("Dest"); destObj != nil && !isPDFNull(r, destObj) {
		return st.resolveDestPage(r, destObj, 0, make(map[string]struct{}))
	}
	return st.dictGoToPage(r, resolvePDFDict(r, dict.Get("A")))
}

// dictGoToPage resolves the /D destination of an already resolved action
// dictionary when the action is /GoTo; any other action (URI, GoToR, ...)
// yields -1.
func (st *documentStructure) dictGoToPage(r *parser.Reader, action *parser.Dictionary) int {
	if action == nil {
		return -1
	}
	if pdfObjectName(r, action.Get("S")) != "GoTo" {
		return -1
	}
	dest := action.Get("D")
	if dest == nil {
		return -1
	}
	return st.resolveDestPage(r, dest, 0, make(map[string]struct{}))
}

// resolvePDFObject follows a chain of indirect references, bounded by
// maxStructureResolveDepth. It returns nil when a reference cannot be resolved
// or the chain is too deep.
func resolvePDFObject(r *parser.Reader, obj parser.PdfObject) parser.PdfObject {
	for depth := maxStructureResolveDepth; depth > 0; depth-- {
		if obj == nil {
			return nil
		}
		ref, ok := obj.(*parser.IndirectReference)
		if !ok {
			return obj
		}
		if ref == nil || ref.Number <= 0 {
			return nil
		}
		resolved, err := r.GetObject(ref.Number)
		if err != nil {
			return nil
		}
		obj = resolved
	}
	return nil
}

// isPDFNull reports whether obj is the PDF null object, either directly or
// through an indirect reference that resolves to null. In PDF a dictionary
// entry whose value is null is equivalent to an absent entry (ISO 32000-1
// §7.3.9), so callers use this to decide whether an entry is present.
func isPDFNull(r *parser.Reader, obj parser.PdfObject) bool {
	switch v := obj.(type) {
	case nil:
		return true
	case *parser.Null:
		return true
	case *parser.IndirectReference:
		if v == nil || v.Number <= 0 {
			return false
		}
		resolved, err := r.GetObject(v.Number)
		if err != nil {
			return false
		}
		_, isNull := resolved.(*parser.Null)
		return isNull
	default:
		return false
	}
}

// resolvePDFDict resolves obj to a dictionary, or returns nil.
func resolvePDFDict(r *parser.Reader, obj parser.PdfObject) *parser.Dictionary {
	dict, _ := resolvePDFObject(r, obj).(*parser.Dictionary)
	return dict
}

// pdfObjectName resolves obj to a PDF name and returns its value without the
// leading slash; it returns "" for missing or non-name objects.
func pdfObjectName(r *parser.Reader, obj parser.PdfObject) string {
	if name, ok := resolvePDFObject(r, obj).(*parser.Name); ok && name != nil {
		return name.Value()
	}
	return ""
}

// pdfTextString resolves obj to a PDF text string and decodes it.
func pdfTextString(r *parser.Reader, obj parser.PdfObject) string {
	if s, ok := resolvePDFObject(r, obj).(*parser.String); ok && s != nil {
		return decodePDFTextString(s.Value())
	}
	return ""
}

// decodePDFTextString decodes a PDF text string: UTF-16BE or UTF-16LE with a
// byte order mark, UTF-8 with BOM, otherwise PDFDocEncoding.
func decodePDFTextString(raw string) string {
	b := []byte(raw)
	if len(b) >= 2 {
		if b[0] == 0xFE && b[1] == 0xFF {
			return decodeUTF16String(b[2:], true)
		}
		if b[0] == 0xFF && b[1] == 0xFE {
			return decodeUTF16String(b[2:], false)
		}
	}
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return string(b[3:])
	}
	var sb []rune
	if len(b) == 0 {
		return ""
	}
	ascii := true
	for _, c := range b {
		if c >= 0x80 || (c >= 0x18 && c <= 0x1F) || c == 0x7F {
			ascii = false
			break
		}
	}
	if ascii {
		return raw
	}
	sb = make([]rune, 0, len(b))
	for _, c := range b {
		sb = append(sb, pdfDocEncodingRune(c))
	}
	return string(sb)
}

func decodeUTF16String(b []byte, bigEndian bool) string {
	units := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		if bigEndian {
			units = append(units, uint16(b[i])<<8|uint16(b[i+1]))
		} else {
			units = append(units, uint16(b[i+1])<<8|uint16(b[i]))
		}
	}
	return string(utf16.Decode(units))
}

// pdfDocEncodingRune maps a byte to its Unicode code point in PDFDocEncoding
// (ISO 32000-1 Annex D.2). Bytes 0x18-0x1F, 0x80-0xA0 differ from Latin-1;
// 0x7F and 0x9F are undefined and map to U+FFFD.
func pdfDocEncodingRune(c byte) rune {
	switch {
	case c >= 0x18 && c <= 0x1F:
		return pdfDocEncodingControl(c)
	case c >= 0x80 && c <= 0x8F:
		return pdfDocEncodingHighA(c)
	case c >= 0x90 && c <= 0x9F:
		return pdfDocEncodingHighB(c)
	case c == 0x7F:
		return '�'
	case c == 0xA0:
		return '€'
	default:
		return rune(c)
	}
}

func pdfDocEncodingControl(c byte) rune {
	switch c {
	case 0x18:
		return '˘'
	case 0x19:
		return 'ˇ'
	case 0x1A:
		return 'ˆ'
	case 0x1B:
		return '˙'
	case 0x1C:
		return '˝'
	case 0x1D:
		return '˛'
	case 0x1E:
		return '˚'
	default: // 0x1F
		return '˜'
	}
}

func pdfDocEncodingHighA(c byte) rune {
	switch c {
	case 0x80:
		return '•'
	case 0x81:
		return '†'
	case 0x82:
		return '‡'
	case 0x83:
		return '…'
	case 0x84:
		return '—'
	case 0x85:
		return '–'
	case 0x86:
		return 'ƒ'
	case 0x87:
		return '⁄'
	case 0x88:
		return '‹'
	case 0x89:
		return '›'
	case 0x8A:
		return '−'
	case 0x8B:
		return '‰'
	case 0x8C:
		return '„'
	case 0x8D:
		return '“'
	case 0x8E:
		return '”'
	default: // 0x8F
		return '‘'
	}
}

func pdfDocEncodingHighB(c byte) rune {
	switch c {
	case 0x90:
		return '’'
	case 0x91:
		return '‚'
	case 0x92:
		return '™'
	case 0x93:
		return 'ﬁ'
	case 0x94:
		return 'ﬂ'
	case 0x95:
		return 'Ł'
	case 0x96:
		return 'Œ'
	case 0x97:
		return 'Š'
	case 0x98:
		return 'Ÿ'
	case 0x99:
		return 'Ž'
	case 0x9A:
		return 'ı'
	case 0x9B:
		return 'ł'
	case 0x9C:
		return 'œ'
	case 0x9D:
		return 'š'
	case 0x9E:
		return 'ž'
	default: // 0x9F is undefined in PDFDocEncoding
		return '�'
	}
}
