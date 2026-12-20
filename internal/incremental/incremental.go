// Package incremental appends incremental updates to an existing PDF while
// preserving the original file bytes as an exact prefix.
package incremental

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"github.com/coregx/gxpdf/internal/parser"
	"github.com/coregx/gxpdf/internal/security"
)

// Sentinel errors returned by incremental updates. Callers map them to their
// public error taxonomy with errors.Is.
var (
	ErrUnsupported    = errors.New("incremental update unsupported")
	ErrPageOutOfRange = errors.New("incremental update page out of range")
	ErrCorrupted      = errors.New("incremental update source is corrupted")
	ErrResourceLimit  = errors.New("incremental update resource limit exceeded")
)

// TextAnnotation is the text annotation written by an incremental update.
// The rectangle must be finite, normalized (X1 <= X2, Y1 <= Y2) and have
// positive width and height.
type TextAnnotation struct {
	X1, Y1, X2, Y2 float64
	Contents       string
	Title          string
	Name           string
	Icon           string
	Modified       string
	Color          []float64
	Open           bool
}

// SourceValidator performs structural validation on an opened source before
// any update is built. A non-nil error rejects the source with ErrCorrupted.
type SourceValidator func(r *parser.Reader) error

// AddTextAnnotation appends an incremental update that adds a text annotation
// to pageNum (1-based) and returns a fresh byte slice: the original pdf bytes
// followed by the update. The input slice is not modified and the result does
// not share its backing array.
//
// Encrypted sources are rejected with an error wrapping ErrUnsupported. The
// original bytes are preserved as a prefix, but this function does not verify
// DocMDP permissions or keep existing digital signatures valid; updating a
// signed or certified document is the caller's responsibility.
func AddTextAnnotation(pdf []byte, pageNum int, annot TextAnnotation, validate SourceValidator) ([]byte, error) {
	if pdf == nil {
		return nil, fmt.Errorf("%w: empty input", ErrCorrupted)
	}
	suffix, prefixLen, err := buildTextAnnotationUpdate(bytes.NewReader(pdf), pageNum, annot, validate)
	if err != nil {
		return nil, err
	}
	if prefixLen != int64(len(pdf)) {
		return nil, fmt.Errorf("%w: source size changed during update", ErrCorrupted)
	}
	total, err := checkedTotal(prefixLen, int64(len(suffix)))
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, int(total))
	out = append(out, pdf...)
	out = append(out, suffix...)
	return out, nil
}

// AddTextAnnotationTo writes an incremental text-annotation update to dst,
// copying the original source bytes from src followed by the update suffix.
//
// The whole source is parsed and validated before anything is written to dst.
// If an I/O error occurs while copying the source or writing the update, dst
// may contain a partial output; AddTextAnnotation returns no output on error.
// The caller owns src; it is read from offset 0 and not closed.
//
// Encrypted sources are rejected with an error wrapping ErrUnsupported. The
// original bytes are preserved as a prefix, but this function does not verify
// DocMDP permissions or keep existing digital signatures valid; updating a
// signed or certified document is the caller's responsibility.
func AddTextAnnotationTo(dst io.Writer, src io.ReadSeeker, pageNum int, annot TextAnnotation, validate SourceValidator) error {
	if dst == nil {
		return fmt.Errorf("nil destination writer")
	}
	if src == nil {
		return fmt.Errorf("nil source reader")
	}
	suffix, prefixLen, err := buildTextAnnotationUpdate(src, pageNum, annot, validate)
	if err != nil {
		return err
	}
	if _, err := checkedTotal64(prefixLen, int64(len(suffix))); err != nil {
		return err
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("seek source: %w", err)
	}
	if _, err := io.CopyN(dst, src, prefixLen); err != nil {
		return fmt.Errorf("copy original PDF: %w", err)
	}
	n, err := dst.Write(suffix)
	if err != nil {
		return fmt.Errorf("write incremental update: %w", err)
	}
	if n != len(suffix) {
		return io.ErrShortWrite
	}
	return nil
}

// sourceInfo holds the validated metadata of an incremental-update source.
type sourceInfo struct {
	reader       *parser.Reader
	trailer      *parser.Dictionary
	pageNum      int
	pageObjNum   int
	pageGen      int
	pageDict     *parser.Dictionary
	fileSize     int64
	headerOffset int64
	startXRef    int64
}

func inspectSource(src io.ReadSeeker, pageNum int, validate SourceValidator) (*sourceInfo, error) {
	r, err := parser.OpenPDFFromReadSeekerWithOptions(src, parser.OpenOptions{Strict: true})
	if err != nil {
		// Encrypted sources are unsupported regardless of the encryption
		// algorithm or password state; preserve the security cause.
		if errors.Is(err, security.ErrPasswordRequired) ||
			errors.Is(err, security.ErrInvalidPassword) ||
			errors.Is(err, security.ErrUnsupportedVersion) {
			return nil, fmt.Errorf("%w: encrypted PDF: %w", ErrUnsupported, err)
		}
		return nil, fmt.Errorf("%w: %w", ErrCorrupted, err)
	}
	if r.Repaired() || r.Recovered() {
		_ = r.Close()
		return nil, fmt.Errorf("%w: recovered or repaired source cannot be updated incrementally", ErrCorrupted)
	}
	info, err := inspectOpenReader(r, pageNum)
	if err != nil {
		_ = r.Close()
		return nil, err
	}
	if validate != nil {
		if err := validate(r); err != nil {
			_ = r.Close()
			return nil, fmt.Errorf("%w: source failed structural validation: %w", ErrCorrupted, err)
		}
	}
	return info, nil
}

func inspectOpenReader(r *parser.Reader, pageNum int) (*sourceInfo, error) {
	trailer := r.Trailer()
	if trailer == nil {
		return nil, fmt.Errorf("%w: missing trailer", ErrCorrupted)
	}
	if trailer.Get("Encrypt") != nil {
		return nil, fmt.Errorf("%w: encrypted PDF cannot be updated incrementally", ErrUnsupported)
	}
	count, err := r.GetPageCount()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCorrupted, err)
	}
	if pageNum > count {
		return nil, fmt.Errorf("%w: page %d out of range (1-%d)", ErrPageOutOfRange, pageNum, count)
	}
	pageIndex := pageNum - 1
	pageObjNum, err := r.PageObjectNumber(pageIndex)
	if err != nil {
		return nil, fmt.Errorf("%w: page %d object number: %v", ErrCorrupted, pageNum, err)
	}
	if pageObjNum <= 0 {
		return nil, fmt.Errorf("%w: page %d is stored directly in the page tree", ErrUnsupported, pageNum)
	}
	pageGen, err := pageGeneration(r, pageObjNum)
	if err != nil {
		return nil, err
	}
	pageDict, err := r.GetPage(pageIndex)
	if err != nil {
		return nil, fmt.Errorf("%w: page %d: %v", ErrCorrupted, pageNum, err)
	}
	fileSize := r.FileSize()
	headerOffset := r.HeaderOffset()
	startXRef := r.StartXRef()
	if fileSize <= 0 || headerOffset < 0 || headerOffset > fileSize {
		return nil, fmt.Errorf("%w: invalid source offsets", ErrCorrupted)
	}
	if startXRef < 0 || headerOffset+startXRef >= fileSize {
		return nil, fmt.Errorf("%w: invalid startxref offset %d", ErrCorrupted, startXRef)
	}
	return &sourceInfo{
		reader:       r,
		trailer:      trailer,
		pageNum:      pageNum,
		pageObjNum:   pageObjNum,
		pageGen:      pageGen,
		pageDict:     pageDict,
		fileSize:     fileSize,
		headerOffset: headerOffset,
		startXRef:    startXRef,
	}, nil
}

func pageGeneration(r *parser.Reader, pageObjNum int) (int, error) {
	xref := r.XRefTable()
	if xref == nil {
		return 0, fmt.Errorf("%w: missing xref table", ErrCorrupted)
	}
	entry, ok := xref.GetEntry(pageObjNum)
	if !ok || entry == nil || entry.Type == parser.XRefEntryFree {
		return 0, fmt.Errorf("%w: page object %d has no usable xref entry", ErrCorrupted, pageObjNum)
	}
	if entry.Generation < 0 || entry.Generation > 65535 {
		return 0, fmt.Errorf("%w: page object %d generation %d is out of range",
			ErrCorrupted, pageObjNum, entry.Generation)
	}
	return entry.Generation, nil
}

func buildTextAnnotationUpdate(src io.ReadSeeker, pageNum int, annot TextAnnotation, validate SourceValidator) ([]byte, int64, error) {
	if err := validateTextAnnotation(&annot); err != nil {
		return nil, 0, err
	}
	if pageNum < 1 {
		return nil, 0, fmt.Errorf("%w: page %d", ErrPageOutOfRange, pageNum)
	}
	info, err := inspectSource(src, pageNum, validate)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = info.reader.Close() }()

	annotNum, err := nextObjectNumber(info.reader, info.trailer)
	if err != nil {
		return nil, 0, err
	}
	annotRef := parser.NewIndirectReference(int(annotNum), 0)
	annotsArray, err := extendedAnnotsArray(info.reader, info.pageDict, annotRef)
	if err != nil {
		return nil, 0, err
	}
	pageBody, err := serializePageWithAnnots(info.pageDict, annotsArray)
	if err != nil {
		return nil, 0, err
	}
	annotBody := serializeTextAnnotation(&annot, info.pageObjNum, info.pageGen)

	lastByte, err := readLastByte(src, info.fileSize)
	if err != nil {
		return nil, 0, fmt.Errorf("%w: read source tail: %v", ErrCorrupted, err)
	}
	style, err := detectXRefStyle(src, info.headerOffset+info.startXRef, info.fileSize)
	if err != nil {
		return nil, 0, err
	}
	suffix, err := assembleUpdate(info, lastByte, style, annotNum, annotBody, pageBody)
	if err != nil {
		return nil, 0, err
	}
	return suffix, info.fileSize, nil
}

func assembleUpdate(
	info *sourceInfo,
	lastByte byte,
	style xrefStyle,
	annotNum int64,
	annotBody string,
	pageBody []byte,
) ([]byte, error) {
	var suffix bytes.Buffer
	if lastByte != '\n' && lastByte != '\r' {
		suffix.WriteByte('\n')
	}
	annotAbs := info.fileSize + int64(suffix.Len())
	fmt.Fprintf(&suffix, "%d 0 obj\n%s\nendobj\n", annotNum, annotBody)
	pageAbs := info.fileSize + int64(suffix.Len())
	fmt.Fprintf(&suffix, "%d %d obj\n", info.pageObjNum, info.pageGen)
	suffix.Write(pageBody)
	suffix.WriteString("\nendobj\n")

	annotOffset := annotAbs - info.headerOffset
	pageOffset := pageAbs - info.headerOffset
	if annotOffset < 0 || pageOffset < 0 {
		return nil, fmt.Errorf("%w: computed negative object offset", ErrCorrupted)
	}
	var err error
	if style == xrefStyleStream {
		err = appendXRefStream(&suffix, info.trailer, info.fileSize, info.headerOffset, info.startXRef,
			annotNum, annotOffset, info.pageObjNum, pageOffset, info.pageGen)
	} else {
		err = appendClassicXRef(&suffix, info.trailer, info.fileSize, info.headerOffset, info.startXRef,
			annotNum, annotOffset, info.pageObjNum, pageOffset, info.pageGen)
	}
	if err != nil {
		return nil, err
	}
	if suffix.Len() == 0 {
		return nil, fmt.Errorf("%w: empty update", ErrCorrupted)
	}
	return suffix.Bytes(), nil
}

func serializePageWithAnnots(pageDict *parser.Dictionary, annotsArray *parser.Array) ([]byte, error) {
	clone := pageDict.Clone()
	if clone == nil {
		return nil, fmt.Errorf("%w: page dictionary could not be cloned", ErrCorrupted)
	}
	clone.Set("Annots", annotsArray)
	var buf bytes.Buffer
	if _, err := clone.WriteTo(&buf); err != nil {
		return nil, fmt.Errorf("serialize page dictionary: %w", err)
	}
	return buf.Bytes(), nil
}

// extendedAnnotsArray returns a new array containing the page's existing
// /Annots entries followed by annotRef. Existing array elements are cloned so
// the shared parser objects and any shared indirect /Annots array are never
// mutated.
func extendedAnnotsArray(r *parser.Reader, page *parser.Dictionary, annotRef *parser.IndirectReference) (*parser.Array, error) {
	newArray := parser.NewArray()
	oldObj := page.Get("Annots")
	if oldObj == nil {
		newArray.Append(annotRef)
		return newArray, nil
	}
	resolved := resolveObject(r, oldObj, 32)
	if resolved == nil {
		return nil, fmt.Errorf("%w: page /Annots could not be resolved", ErrCorrupted)
	}
	if _, isNull := resolved.(*parser.Null); !isNull {
		if err := appendExistingAnnots(newArray, resolved); err != nil {
			return nil, err
		}
	}
	newArray.Append(annotRef)
	return newArray, nil
}

func appendExistingAnnots(dst *parser.Array, resolved parser.PdfObject) error {
	arr, ok := resolved.(*parser.Array)
	if !ok || arr == nil {
		return fmt.Errorf("%w: page /Annots is not an array", ErrCorrupted)
	}
	if arr.Len() > maxExistingAnnotations {
		return fmt.Errorf("%w: page /Annots exceeds %d entries", ErrResourceLimit, maxExistingAnnotations)
	}
	for i := 0; i < arr.Len(); i++ {
		dst.Append(parser.Clone(arr.Get(i)))
	}
	return nil
}

func resolveObject(r *parser.Reader, obj parser.PdfObject, depth int) parser.PdfObject {
	for depth > 0 {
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
		depth--
	}
	return nil
}

func readLastByte(src io.ReadSeeker, size int64) (byte, error) {
	if size <= 0 {
		return 0, errors.New("empty source")
	}
	if _, err := src.Seek(size-1, io.SeekStart); err != nil {
		return 0, err
	}
	var b [1]byte
	if _, err := io.ReadFull(src, b[:]); err != nil {
		return 0, err
	}
	return b[0], nil
}

func checkedTotal64(prefixLen, suffixLen int64) (int64, error) {
	if prefixLen < 0 || suffixLen < 0 || prefixLen > (1<<63-1)-suffixLen {
		return 0, fmt.Errorf("%w: output size overflow", ErrResourceLimit)
	}
	return prefixLen + suffixLen, nil
}

func checkedTotal(prefixLen, suffixLen int64) (int64, error) {
	total, err := checkedTotal64(prefixLen, suffixLen)
	if err != nil {
		return 0, err
	}
	maxInt := int64(^uint(0) >> 1)
	if total > maxInt {
		return 0, fmt.Errorf("%w: output size %d exceeds platform limits", ErrResourceLimit, total)
	}
	return total, nil
}
