package gxpdf

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/coregx/gxpdf/internal/incremental"
	"github.com/coregx/gxpdf/internal/parser"
)

// AddTextAnnotationIncremental returns a new PDF byte slice with a text
// annotation added to pageNum (1-based) as an incremental update.
//
// The result is the original pdf bytes exactly as a prefix followed by new
// annotation and page objects, a new cross-reference section (classic table or
// xref stream matching the input's newest section) and a trailer /Prev chain.
// The input slice is not modified and the result never shares its backing
// array. Page geometry, /CropBox, /Rotate and all other page entries are
// preserved; the original page object number and generation are reused.
//
// annot.Subtype must be empty or AnnotationSubtypeText. annot.Rect must be in
// PDF user space, finite, normalized (X1 <= X2, Y1 <= Y2) with positive width
// and height. annot.Icon defaults to "Comment" when empty. /NM, /T, /C, /M are
// written when set; /Open and /F 4 are always written.
//
// Encrypted PDFs (including password-protected PDFs and unsupported
// encryption algorithms) are rejected with an error wrapping
// ErrUnsupportedFeature. Structurally invalid PDFs and PDFs that require
// cross-reference repair are rejected with an error wrapping ErrCorrupted.
// The original bytes are preserved, but this function does not verify DocMDP
// permissions or keep existing digital signatures valid; updating a signed or
// certified document is the caller's responsibility.
func AddTextAnnotationIncremental(pdf []byte, pageNum int, annot Annotation) ([]byte, error) {
	spec, err := incrementalAnnotationInput(annot)
	if err != nil {
		return nil, err
	}
	out, err := incremental.AddTextAnnotation(pdf, pageNum, spec, validateIncrementalSource)
	if err != nil {
		return nil, mapIncrementalError(err)
	}
	return out, nil
}

// validateIncrementalSource applies the public structural validation policy to
// a strict-opened source reader before an incremental update is built.
func validateIncrementalSource(r *parser.Reader) error {
	doc := &Document{reader: r, ctx: context.Background(), path: "<incremental>"}
	return doc.Validate()
}

// AddTextAnnotationIncrementalTo streams an incremental text-annotation update
// to dst: it reads the original PDF from src and writes the original bytes
// followed by the incremental update.
//
// The source is parsed and validated strictly before anything is written to
// dst. src is read from offset 0 and is not closed; the caller owns it. If a
// write error or a read error during the final copy occurs, dst may contain a
// partial output; on any validation or parse error dst is not written to.
//
// The annotation and page requirements, error classification and signature
// policy match AddTextAnnotationIncremental.
func AddTextAnnotationIncrementalTo(dst io.Writer, src io.ReadSeeker, pageNum int, annot Annotation) error {
	if dst == nil {
		return fmt.Errorf("gxpdf: nil destination writer")
	}
	if src == nil {
		return fmt.Errorf("gxpdf: nil source reader")
	}
	spec, err := incrementalAnnotationInput(annot)
	if err != nil {
		return err
	}
	if err := incremental.AddTextAnnotationTo(dst, src, pageNum, spec, validateIncrementalSource); err != nil {
		return mapIncrementalError(err)
	}
	return nil
}

func incrementalAnnotationInput(annot Annotation) (incremental.TextAnnotation, error) {
	if annot.Subtype != "" && annot.Subtype != AnnotationSubtypeText {
		return incremental.TextAnnotation{}, fmt.Errorf(
			"gxpdf: incremental annotation subtype %q is not supported: %w",
			annot.Subtype, ErrUnsupportedFeature)
	}
	if annot.URI != "" || annot.DestPage != 0 {
		return incremental.TextAnnotation{}, fmt.Errorf(
			"gxpdf: a text annotation cannot carry URI or DestPage")
	}
	return incremental.TextAnnotation{
		X1:       annot.Rect.X1,
		Y1:       annot.Rect.Y1,
		X2:       annot.Rect.X2,
		Y2:       annot.Rect.Y2,
		Contents: annot.Contents,
		Title:    annot.Title,
		Name:     annot.Name,
		Icon:     annot.Icon,
		Modified: annot.Modified,
		Color:    annot.Color,
		Open:     annot.Open,
	}, nil
}

func mapIncrementalError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrPasswordRequired) || errors.Is(err, ErrWrongPassword) {
		return fmt.Errorf("%w: encrypted PDF cannot be updated incrementally: %w", ErrUnsupportedFeature, err)
	}
	switch {
	case errors.Is(err, incremental.ErrUnsupported):
		return fmt.Errorf("%w: %w", ErrUnsupportedFeature, err)
	case errors.Is(err, incremental.ErrPageOutOfRange):
		return fmt.Errorf("%w: %v", ErrPageNotFound, err)
	case errors.Is(err, incremental.ErrResourceLimit):
		return fmt.Errorf("%w: %v", ErrResourceLimitExceeded, err)
	case errors.Is(err, incremental.ErrCorrupted):
		return fmt.Errorf("%w: %w", ErrCorrupted, err)
	default:
		return fmt.Errorf("gxpdf: incremental text annotation: %w", err)
	}
}
