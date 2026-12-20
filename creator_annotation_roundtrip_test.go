package gxpdf

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/coregx/gxpdf/creator"
)

func TestCreatorTextAnnotation_RoundTripOptionalFields(t *testing.T) {
	c := creator.New()
	page, err := c.NewPage()
	if err != nil {
		t.Fatalf("NewPage: %v", err)
	}
	modified := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	note := creator.NewTextAnnotation(10, 20, "Review note").
		SetAuthor("Alice").
		SetRect([4]float64{150, 100, 50, 60}).
		SetName("note-42").
		SetIcon("Comment").
		SetModified(modified).
		SetFlags(4)
	if err := page.AddTextAnnotation(note); err != nil {
		t.Fatalf("AddTextAnnotation: %v", err)
	}
	path := filepath.Join(t.TempDir(), "annot.pdf")
	if err := c.WriteToFile(path); err != nil {
		t.Fatalf("WriteToFile: %v", err)
	}

	doc, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = doc.Close() }()
	if err := doc.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	annots, err := doc.Annotations(1)
	if err != nil {
		t.Fatalf("Annotations: %v", err)
	}
	if len(annots) != 1 {
		t.Fatalf("got %d annotations, want 1", len(annots))
	}
	a := annots[0]
	if a.Subtype != AnnotationSubtypeText {
		t.Errorf("Subtype = %q, want Text", a.Subtype)
	}
	if !rectNear(a.Rect, Rect{50, 60, 150, 100}) {
		t.Errorf("Rect = %+v, want normalized 50,60,150,100", a.Rect)
	}
	if a.Contents != "Review note" || a.Title != "Alice" {
		t.Errorf("Contents=%q Title=%q", a.Contents, a.Title)
	}
	if a.Name != "note-42" {
		t.Errorf("Name = %q, want note-42", a.Name)
	}
	if a.Icon != "Comment" {
		t.Errorf("Icon = %q, want Comment", a.Icon)
	}
	if a.Modified != "D:20261221120000+00'00'" {
		t.Errorf("Modified = %q", a.Modified)
	}
	// The written PDF must carry the /F and /P entries.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !bytes.Contains(data, []byte("/F 4")) {
		t.Error("written PDF lacks /F 4")
	}
	if !bytes.Contains(data, []byte("/P ")) {
		t.Error("written PDF lacks /P page reference")
	}
}
