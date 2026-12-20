package gxpdf

import (
	"context"
	"fmt"
	"io"

	"github.com/coregx/gxpdf/internal/parser"
)

// pathFromReader is the path sentinel reported by Documents opened from an
// io.ReadSeeker.
const pathFromReader = "<reader>"

// OpenOptions configures how a PDF document is opened.
type OpenOptions struct {
	// Repair enables bounded cross-reference section relocation when the
	// normal startxref/xref path fails. Opening is strict by default. Repair
	// adopts the newest structurally valid classic xref table or xref stream
	// found by scanning a bounded tail of the file. It never reconstructs
	// objects or an xref section by scanning raw object headers: files
	// truncated inside the xref table or with a destroyed xref keyword are not
	// repaired by this option. Use Document.Repaired to check whether repair
	// was applied.
	Repair bool
}

// Repaired reports whether the document was opened through opt-in xref repair
// (OpenOptions.Repair). It is false for documents opened with strict Open
// functions.
func (d *Document) Repaired() bool {
	return d != nil && d.repaired
}

// OpenWithOptions opens a PDF file with the given options.
//
// With OpenOptions{Repair: true}, a missing or invalid startxref or xref
// section is recovered by bounded cross-reference relocation. Files that need
// xref reconstruction from raw object headers remain unsupported. The returned
// Document must be closed after use.
func OpenWithOptions(path string, opts OpenOptions) (*Document, error) {
	reader, err := parser.OpenPDFWithOptions(path, parser.OpenOptions{Repair: opts.Repair})
	if err != nil {
		return nil, fmt.Errorf("gxpdf: failed to open %s: %w", path, err)
	}
	return &Document{
		reader:   reader,
		ctx:      context.Background(),
		path:     path,
		repaired: reader.Repaired(),
	}, nil
}

// OpenFromBytesWithOptions opens an in-memory PDF with the given options.
func OpenFromBytesWithOptions(data []byte, opts OpenOptions) (*Document, error) {
	reader, err := parser.OpenPDFFromBytesWithOptions(data, parser.OpenOptions{Repair: opts.Repair})
	if err != nil {
		return nil, fmt.Errorf("gxpdf: failed to open PDF from bytes: %w", err)
	}
	return &Document{
		reader:   reader,
		ctx:      context.Background(),
		path:     pathFromBytes,
		repaired: reader.Repaired(),
	}, nil
}

// OpenReader opens a PDF document from a caller-owned io.ReadSeeker.
//
// The seeker is read from offset 0. Document.Close does not close the seeker.
// A Document (and its underlying seeker) is for single-owner use: the caller
// must not read, seek or write the seeker while the Document is in use.
// Document.Path reports "<reader>".
//
// Use OpenFromBytes when the PDF is already in memory without a seeker, or
// OpenReaderWithContext to set a cancellation context.
func OpenReader(r io.ReadSeeker) (*Document, error) {
	return OpenReaderWithContext(context.Background(), r)
}

// OpenReaderWithContext opens a PDF document from a caller-owned io.ReadSeeker
// with a custom context.
//
// The seeker is read from offset 0 and is not closed by Document.Close. A
// Document is for single-owner use: the caller must not access the seeker
// concurrently with it. Document.Path reports "<reader>".
func OpenReaderWithContext(ctx context.Context, r io.ReadSeeker) (*Document, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	reader, err := parser.OpenPDFFromReadSeeker(r)
	if err != nil {
		return nil, fmt.Errorf("gxpdf: failed to open PDF from reader: %w", err)
	}
	return &Document{
		reader: reader,
		ctx:    ctx,
		path:   pathFromReader,
	}, nil
}

// OpenReaderWithOptions opens a PDF from a caller-owned io.ReadSeeker with the
// given options. The seeker is read from offset 0 and is not closed by
// Document.Close.
func OpenReaderWithOptions(r io.ReadSeeker, opts OpenOptions) (*Document, error) {
	reader, err := parser.OpenPDFFromReadSeekerWithOptions(r, parser.OpenOptions{Repair: opts.Repair})
	if err != nil {
		return nil, fmt.Errorf("gxpdf: failed to open PDF from reader: %w", err)
	}
	return &Document{
		reader:   reader,
		ctx:      context.Background(),
		path:     pathFromReader,
		repaired: reader.Repaired(),
	}, nil
}
