package gxpdf

import (
	"fmt"
	"math"

	"github.com/coregx/gxpdf/internal/parser"
)

// maxPageInheritanceDepth bounds the /Parent chain walked for inherited page
// attributes (MediaBox, CropBox, Rotate).
const maxPageInheritanceDepth = 256

// Rect is a rectangle in PDF page user space, in points. Coordinates are
// normalized so that X1 <= X2 and Y1 <= Y2. No rotation is applied and no
// CropBox origin rebasing is done; callers combine Rect with PageGeometry.
type Rect struct {
	X1, Y1, X2, Y2 float64
}

// Width returns the rectangle width (X2 - X1, non-negative for normalized rects).
func (r Rect) Width() float64 { return r.X2 - r.X1 }

// Height returns the rectangle height (Y2 - Y1, non-negative for normalized rects).
func (r Rect) Height() float64 { return r.Y2 - r.Y1 }

// PageGeometry describes a page's effective boxes and rotation, with inherited
// attributes (/MediaBox, /CropBox, /Rotate) resolved through the page tree.
type PageGeometry struct {
	// MediaBox is the effective media box, normalized.
	MediaBox Rect
	// CropBox is the effective crop box, normalized. When the page and its
	// ancestors have no /CropBox it equals MediaBox and HasCropBox is false.
	CropBox Rect
	// HasCropBox reports whether /CropBox was present on the page or an ancestor.
	HasCropBox bool
	// Rotation is the normalized /Rotate value: 0, 90, 180 or 270.
	Rotation int
}

// Geometry returns the page geometry with inherited attributes resolved.
//
// It returns an error when the page has no valid /MediaBox, when /CropBox is
// present but invalid, or when /Rotate is not an integer multiple of 90.
func (p *Page) Geometry() (PageGeometry, error) {
	if p == nil || p.doc == nil || p.doc.reader == nil {
		return PageGeometry{}, fmt.Errorf("page is not attached to a document")
	}
	page, err := p.doc.reader.GetPageWithContext(p.doc.docContext(), p.index)
	if err != nil {
		return PageGeometry{}, fmt.Errorf("page %d: %w", p.index+1, err)
	}
	return parsePageGeometry(p.doc.reader, page)
}

// PageGeometry returns the geometry of a page. pageNum is 1-based.
func (d *Document) PageGeometry(pageNum int) (PageGeometry, error) {
	if d == nil || d.reader == nil {
		return PageGeometry{}, fmt.Errorf("document is not open")
	}
	index, err := d.pageNumberIndex(pageNum)
	if err != nil {
		return PageGeometry{}, err
	}
	return d.Page(index).Geometry()
}

// inheritedPageAttrs holds the nearest values found for the inheritable page
// attributes along a page's /Parent chain.
type inheritedPageAttrs struct {
	mediaBox parser.PdfObject
	cropBox  parser.PdfObject
	rotate   parser.PdfObject
}

func parsePageGeometry(r *parser.Reader, page *parser.Dictionary) (PageGeometry, error) {
	attrs := collectInheritedPageAttrs(r, page)
	if attrs.mediaBox == nil {
		return PageGeometry{}, fmt.Errorf("%w: page has no /MediaBox", ErrCorrupted)
	}
	media, err := parsePDFRect(r, attrs.mediaBox)
	if err != nil {
		return PageGeometry{}, fmt.Errorf("%w: invalid /MediaBox: %v", ErrCorrupted, err)
	}
	g := PageGeometry{MediaBox: media, CropBox: media}
	if attrs.cropBox != nil {
		crop, err := parsePDFRect(r, attrs.cropBox)
		if err != nil {
			return PageGeometry{}, fmt.Errorf("%w: invalid /CropBox: %v", ErrCorrupted, err)
		}
		g.CropBox = crop
		g.HasCropBox = true
	}
	if attrs.rotate != nil {
		rotation, err := parseRotation(r, attrs.rotate)
		if err != nil {
			return PageGeometry{}, err
		}
		g.Rotation = rotation
	}
	return g, nil
}

// collectInheritedPageAttrs walks the page's /Parent chain (nearest first,
// bounded in depth and cycle-safe) and keeps the first non-null value of each
// inheritable attribute.
func collectInheritedPageAttrs(r *parser.Reader, page *parser.Dictionary) inheritedPageAttrs {
	var attrs inheritedPageAttrs
	visitedDicts := make(map[*parser.Dictionary]struct{})
	visitedRefs := make(map[int]struct{})
	cur := page
	for depth := 0; cur != nil && depth <= maxPageInheritanceDepth; depth++ {
		if _, seen := visitedDicts[cur]; seen {
			break
		}
		visitedDicts[cur] = struct{}{}
		attrs.capture(r, cur)

		parentObj := cur.Get("Parent")
		if parentObj == nil || isPDFNull(r, parentObj) {
			break
		}
		if ref, ok := parentObj.(*parser.IndirectReference); ok {
			if ref == nil || ref.Number <= 0 {
				break
			}
			if _, seen := visitedRefs[ref.Number]; seen {
				break
			}
			visitedRefs[ref.Number] = struct{}{}
		}
		cur = resolvePDFDict(r, parentObj)
	}
	return attrs
}

func (a *inheritedPageAttrs) capture(r *parser.Reader, dict *parser.Dictionary) {
	if a.mediaBox == nil {
		if v := dict.Get("MediaBox"); v != nil && !isPDFNull(r, v) {
			a.mediaBox = v
		}
	}
	if a.cropBox == nil {
		if v := dict.Get("CropBox"); v != nil && !isPDFNull(r, v) {
			a.cropBox = v
		}
	}
	if a.rotate == nil {
		if v := dict.Get("Rotate"); v != nil && !isPDFNull(r, v) {
			a.rotate = v
		}
	}
}

func parseRotation(r *parser.Reader, obj parser.PdfObject) (int, error) {
	rot, ok := pdfInteger(r, obj)
	if !ok || rot%90 != 0 {
		return 0, fmt.Errorf("%w: invalid /Rotate: expected an integer multiple of 90", ErrCorrupted)
	}
	return int(((rot % 360) + 360) % 360), nil
}

// parsePDFRect resolves obj to a 4-number array and returns it normalized.
func parsePDFRect(r *parser.Reader, obj parser.PdfObject) (Rect, error) {
	arr, ok := resolvePDFObject(r, obj).(*parser.Array)
	if !ok || arr == nil {
		return Rect{}, fmt.Errorf("expected a 4-number array")
	}
	if arr.Len() != 4 {
		return Rect{}, fmt.Errorf("expected 4 numbers, got %d", arr.Len())
	}
	var v [4]float64
	for i := 0; i < 4; i++ {
		n, ok := pdfNumber(r, arr.Get(i))
		if !ok || math.IsNaN(n) || math.IsInf(n, 0) {
			return Rect{}, fmt.Errorf("element %d is not a number", i)
		}
		v[i] = n
	}
	x1, x2 := v[0], v[2]
	if x1 > x2 {
		x1, x2 = x2, x1
	}
	y1, y2 := v[1], v[3]
	if y1 > y2 {
		y1, y2 = y2, y1
	}
	return Rect{X1: x1, Y1: y1, X2: x2, Y2: y2}, nil
}

func pdfNumber(r *parser.Reader, obj parser.PdfObject) (float64, bool) {
	switch v := resolvePDFObject(r, obj).(type) {
	case *parser.Integer:
		if v == nil {
			return 0, false
		}
		return float64(v.Value()), true
	case *parser.Real:
		if v == nil {
			return 0, false
		}
		return v.Value(), true
	default:
		return 0, false
	}
}

func pdfInteger(r *parser.Reader, obj parser.PdfObject) (int64, bool) {
	if v, ok := resolvePDFObject(r, obj).(*parser.Integer); ok && v != nil {
		return v.Value(), true
	}
	return 0, false
}
