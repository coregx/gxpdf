package gxpdf

import (
	"context"
	"fmt"
	"math"

	"github.com/coregx/gxpdf/internal/parser"
)

// AnnotationSubtype identifies the PDF annotation /Subtype.
type AnnotationSubtype string

// Annotation subtypes handled explicitly by callers; unknown PDF subtypes are
// kept as their raw name in Annotation.Subtype.
const (
	AnnotationSubtypeText AnnotationSubtype = "Text"
	AnnotationSubtypeLink AnnotationSubtype = "Link"
)

// maxAnnotationEntries bounds the number of /Annots entries read from one page.
const maxAnnotationEntries = 100000

// Annotation is one page annotation in document order.
//
// Rect is in PDF page user space, normalized (X1 <= X2, Y1 <= Y2); it is not
// rotated or rebased to the CropBox.
type Annotation struct {
	Subtype  AnnotationSubtype // PDF /Subtype without the leading slash
	Rect     Rect              // /Rect, normalized
	Contents string            // /Contents decoded text
	Title    string            // /T author
	Name     string            // /NM annotation name
	Modified string            // /M modification date string
	Color    []float64         // /C color components, nil if absent
	Open     bool              // /Open (text annotations)
	Icon     string            // /Name icon name (e.g. "Comment")
	URI      string            // /A /URI target, empty if none
	DestPage int               // 1-based internal destination page; 0 if none/unresolved
}

// Annotations returns the annotations of the page in document order.
//
// A page without /Annots returns an empty slice and nil error. A /Annots value
// that does not resolve to an array is an error. Entries that do not resolve to
// dictionaries (including null) are skipped and recorded as warnings.
func (p *Page) Annotations() ([]Annotation, error) {
	if p == nil || p.doc == nil || p.doc.reader == nil {
		return nil, fmt.Errorf("page is not attached to a document")
	}
	ctx := p.doc.docContext()
	pageDict, err := p.doc.reader.GetPageWithContext(ctx, p.index)
	if err != nil {
		return nil, fmt.Errorf("page %d: %w", p.index+1, err)
	}
	st, err := p.doc.docStructure()
	if err != nil {
		return nil, err
	}
	sink := &issueSink{logWarnings: true}
	return parsePageAnnotations(ctx, p.doc.reader, st, pageDict, p.index+1, sink)
}

// Annotations returns the annotations of a page. pageNum is 1-based.
func (d *Document) Annotations(pageNum int) ([]Annotation, error) {
	if d == nil || d.reader == nil {
		return nil, fmt.Errorf("document is not open")
	}
	index, err := d.pageNumberIndex(pageNum)
	if err != nil {
		return nil, err
	}
	return d.Page(index).Annotations()
}

func parsePageAnnotations(
	ctx context.Context,
	r *parser.Reader,
	st *documentStructure,
	page *parser.Dictionary,
	pageNum int,
	sink *issueSink,
) ([]Annotation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	annotsObj := page.Get("Annots")
	if annotsObj == nil || isPDFNull(r, annotsObj) {
		return nil, nil
	}
	resolved := resolvePDFObject(r, annotsObj)
	if resolved == nil {
		if _, isRef := annotsObj.(*parser.IndirectReference); isRef {
			return nil, fmt.Errorf("%w: page %d: /Annots reference could not be resolved", ErrCorrupted, pageNum)
		}
		return nil, fmt.Errorf("%w: page %d: /Annots is not an array", ErrCorrupted, pageNum)
	}
	arr, ok := resolved.(*parser.Array)
	if !ok || arr == nil {
		return nil, fmt.Errorf("%w: page %d: /Annots is not an array (got %T)", ErrCorrupted, pageNum, resolved)
	}
	if arr.Len() > maxAnnotationEntries {
		return nil, fmt.Errorf("page %d: /Annots has %d entries (limit %d): %w",
			pageNum, arr.Len(), maxAnnotationEntries, ErrResourceLimitExceeded)
	}
	var out []Annotation
	for i := 0; i < arr.Len(); i++ {
		if i%256 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		entry := arr.Get(i)
		if ref, isRef := entry.(*parser.IndirectReference); isRef {
			objNum := 0
			if ref != nil {
				objNum = ref.Number
			}
			entry = resolvePDFObject(r, entry)
			if entry == nil {
				sink.add(issueUnresolvedReference, "annotation", pageNum, objNum,
					"annotation entry could not be resolved, skipped")
				continue
			}
		}
		if entry == nil {
			continue
		}
		if _, isNull := entry.(*parser.Null); isNull {
			continue
		}
		dict, ok := entry.(*parser.Dictionary)
		if !ok || dict == nil {
			sink.add(issueSkippedEntry, "annotation", pageNum, 0,
				"annotation entry is not a dictionary, skipped")
			continue
		}
		out = append(out, parseAnnotationDict(r, st, dict, pageNum, sink))
	}
	return out, nil
}

func parseAnnotationDict(
	r *parser.Reader,
	st *documentStructure,
	dict *parser.Dictionary,
	pageNum int,
	sink *issueSink,
) Annotation {
	a := Annotation{
		Subtype:  AnnotationSubtype(pdfObjectName(r, dict.Get("Subtype"))),
		Contents: pdfTextString(r, dict.Get("Contents")),
		Title:    pdfTextString(r, dict.Get("T")),
		Name:     pdfTextString(r, dict.Get("NM")),
		Modified: pdfTextString(r, dict.Get("M")),
		Icon:     pdfObjectName(r, dict.Get("Name")),
	}
	if rectObj := dict.Get("Rect"); rectObj != nil && !isPDFNull(r, rectObj) {
		if rect, err := parsePDFRect(r, rectObj); err != nil {
			sink.add(issueInvalidValue, "annotation", pageNum, 0,
				"invalid annotation /Rect ignored")
		} else {
			a.Rect = rect
		}
	}
	if colorObj := dict.Get("C"); colorObj != nil && !isPDFNull(r, colorObj) {
		if color := parseAnnotationColor(r, colorObj); color != nil {
			a.Color = color
		} else {
			sink.add(issueInvalidValue, "annotation", pageNum, 0,
				"invalid annotation /C ignored")
		}
	}
	if b, ok := resolvePDFObject(r, dict.Get("Open")).(*parser.Boolean); ok && b != nil {
		a.Open = b.Value()
	}
	if a.Subtype == AnnotationSubtypeLink {
		action := resolvePDFDict(r, dict.Get("A"))
		if action != nil && pdfObjectName(r, action.Get("S")) == "URI" {
			a.URI = pdfTextString(r, action.Get("URI"))
		}
		if destIdx := st.dictInternalDestinationPage(r, dict); destIdx >= 0 {
			a.DestPage = destIdx + 1
		}
	}
	return a
}

func parseAnnotationColor(r *parser.Reader, obj parser.PdfObject) []float64 {
	arr, ok := resolvePDFObject(r, obj).(*parser.Array)
	if !ok || arr == nil {
		return nil
	}
	n := arr.Len()
	switch n {
	case 1, 3, 4:
	default:
		return nil
	}
	color := make([]float64, 0, n)
	for i := 0; i < n; i++ {
		v, ok := pdfNumber(r, arr.Get(i))
		if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
			return nil
		}
		color = append(color, v)
	}
	return color
}
