package gxpdf

import (
	"errors"
	"fmt"
)

// Validate checks the structural integrity of the opened document.
//
// It is strict about document structure: the page tree must have no skipped,
// duplicate or depth-limited nodes and its /Count must match the reachable
// pages; every page must resolve and have a valid geometry; /Annots must be a
// valid array when present.
//
// Content-level anomalies are tolerated so that real-world files pass: null or
// non-dictionary /Annots entries are skipped, unknown annotation subtypes are
// accepted, unresolved destinations yield page 0, missing /Outlines or /Info
// are fine, and malformed outline entries are skipped.
//
// The structural strictness is intentional: a /Count mismatch, an unresolved
// page-tree kid and an unresolved /Annots reference are reported as errors.
// There is no relaxed validation mode that silently downgrades them.
//
// Validation is lazy: page content streams and arbitrary referenced objects are
// not parsed.
func (d *Document) Validate() error {
	if d == nil || d.reader == nil {
		return fmt.Errorf("document is not open: %w", ErrInvalidPDF)
	}
	ctx := d.docContext()
	if err := ctx.Err(); err != nil {
		return err
	}
	r := d.reader

	issues, err := r.PageTreeIssues()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCorrupted, err)
	}
	if len(issues) > 0 {
		errs := make([]error, 0, len(issues))
		for _, issue := range issues {
			errs = append(errs, fmt.Errorf("%w: page tree object %d: %s (%s)",
				ErrCorrupted, issue.ObjectNum, issue.Message, issue.Kind))
		}
		return errors.Join(errs...)
	}

	count, err := r.GetPageCount()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCorrupted, err)
	}
	for i := 0; i < count; i++ {
		if i%256 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		page, err := r.GetPageWithContext(ctx, i)
		if err != nil {
			return fmt.Errorf("page %d: %w", i+1, err)
		}
		if _, err := parsePageGeometry(r, page); err != nil {
			return fmt.Errorf("page %d: %w", i+1, err)
		}
	}

	st, err := d.docStructure()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCorrupted, err)
	}
	// Content-level issues are deliberately collected and discarded here:
	// Validate is only strict about structure.
	sink := &issueSink{logWarnings: false}
	if _, err := d.outlineWithStructure(ctx, st, sink); err != nil {
		return fmt.Errorf("outline: %w", err)
	}
	for i := 0; i < count; i++ {
		if i%256 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		page, err := r.GetPageWithContext(ctx, i)
		if err != nil {
			return fmt.Errorf("page %d: %w", i+1, err)
		}
		if _, err := parsePageAnnotations(ctx, r, st, page, i+1, sink); err != nil {
			return fmt.Errorf("page %d: %w", i+1, err)
		}
	}
	return nil
}
