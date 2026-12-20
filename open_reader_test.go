package gxpdf

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coregx/gxpdf/internal/testutil"
)

type failingReadSeeker struct{}

func (failingReadSeeker) Read([]byte) (int, error)       { return 0, errors.New("read failed") }
func (failingReadSeeker) Seek(int64, int) (int64, error) { return 0, errors.New("seek failed") }

func minimalReaderObjects() []string {
	return []string{
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 200 300] >>`,
		`<< /Type /Page /Parent 2 0 R >>`,
	}
}

func TestOpenReader_BytesReaderAndPath(t *testing.T) {
	data := testutil.BuildPDF(minimalReaderObjects()...)
	r := bytes.NewReader(data)
	doc, err := OpenReader(r)
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}
	if doc.Path() != "<reader>" {
		t.Errorf("Path = %q, want <reader>", doc.Path())
	}
	if got := doc.PageCount(); got != 1 {
		t.Fatalf("PageCount = %d, want 1", got)
	}
	g, err := doc.PageGeometry(1)
	if err != nil {
		t.Fatalf("PageGeometry: %v", err)
	}
	if !rectNear(g.MediaBox, Rect{0, 0, 200, 300}) {
		t.Errorf("MediaBox = %+v", g.MediaBox)
	}
	if err := doc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Document.Close must not close the caller's reader.
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		t.Fatalf("reader unusable after Close: %v", err)
	}
	head := make([]byte, 5)
	if _, err := io.ReadFull(r, head); err != nil || string(head) != "%PDF-" {
		t.Fatalf("reader head after Close = %q, %v", head, err)
	}
}

func TestOpenReader_FileNotClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reader.pdf")
	data := testutil.BuildPDF(minimalReaderObjects()...)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("os.Open: %v", err)
	}
	defer func() { _ = f.Close() }()

	doc, err := OpenReader(f)
	if err != nil {
		t.Fatalf("OpenReader(file): %v", err)
	}
	if got := doc.PageCount(); got != 1 {
		t.Fatalf("PageCount = %d, want 1", got)
	}
	if err := doc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatalf("caller file was closed by Document.Close: %v", err)
	}
	head := make([]byte, 5)
	if _, err := io.ReadFull(f, head); err != nil || string(head) != "%PDF-" {
		t.Fatalf("file head after Close = %q, %v", head, err)
	}
}

func TestOpenReader_StringsReader(t *testing.T) {
	data := testutil.BuildPDF(minimalReaderObjects()...)
	doc, err := OpenReader(strings.NewReader(string(data)))
	if err != nil {
		t.Fatalf("OpenReader(strings.Reader): %v", err)
	}
	defer func() { _ = doc.Close() }()
	if err := doc.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestOpenReaderWithContext(t *testing.T) {
	data := testutil.BuildPDF(minimalReaderObjects()...)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := OpenReaderWithContext(ctx, bytes.NewReader(data)); !errors.Is(err, context.Canceled) {
		t.Errorf("OpenReaderWithContext(canceled) error = %v, want context.Canceled", err)
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	doc2, err := OpenReaderWithContext(ctx2, bytes.NewReader(data))
	if err != nil {
		t.Fatalf("OpenReaderWithContext: %v", err)
	}
	defer func() { _ = doc2.Close() }()
	cancel2()
	if _, err := doc2.Page(0).Geometry(); !errors.Is(err, context.Canceled) {
		t.Errorf("Geometry after cancel = %v, want context.Canceled", err)
	}
}

func TestOpenReader_InvalidInputs(t *testing.T) {
	if _, err := OpenReader(nil); err == nil {
		t.Error("OpenReader(nil): want error")
	}
	if _, err := OpenReader(failingReadSeeker{}); err == nil {
		t.Error("OpenReader(failing seeker): want error")
	}
	if _, err := OpenReader(bytes.NewReader([]byte("not a pdf"))); err == nil {
		t.Error("OpenReader(non-PDF): want error")
	}
}
