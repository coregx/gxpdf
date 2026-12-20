package writer

import (
	"testing"
	"time"

	"github.com/coregx/gxpdf/internal/document"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateTextAnnotationObject_OptionalFields(t *testing.T) {
	annot := document.NewTextAnnotation([4]float64{10, 20, 110, 80}, "Note text", "Alice")
	annot.Name = "note-1"
	annot.Icon = "Comment"
	annot.Modified = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	annot.Flags = 4

	obj := createTextAnnotationObject(7, annot, 3)
	require.Equal(t, 7, obj.Number)
	got := string(obj.Data)
	assert.Contains(t, got, "/NM (note-1)")
	assert.Contains(t, got, "/Name /Comment")
	assert.Contains(t, got, "/M (D:20261221120000+00'00')")
	assert.Contains(t, got, "/F 4")
	assert.Contains(t, got, "/P 3 0 R")
}

func TestCreateTextAnnotationObject_DefaultsOmitOptionals(t *testing.T) {
	annot := document.NewTextAnnotation([4]float64{100, 700, 120, 720}, "Test note", "Author")
	got := string(createTextAnnotationObject(1, annot, 0).Data)
	assert.NotContains(t, got, "/NM")
	assert.NotContains(t, got, "/Name")
	assert.NotContains(t, got, "/M ")
	assert.NotContains(t, got, "/F ")
	assert.NotContains(t, got, "/P ")
	assert.Contains(t, got, "/Subtype /Text")
	assert.Contains(t, got, "/Contents (Test note)")
}

func TestWriteAllAnnotationsForPage_PageRefAndIconEscaping(t *testing.T) {
	w := newTestPdfWriter(t)
	page := document.NewPage(0, document.A4)
	annot := document.NewTextAnnotation([4]float64{1, 2, 3, 4}, "x", "y")
	annot.Name = "id"
	annot.Icon = "Comment Icon"
	require.NoError(t, page.AddTextAnnotation(annot))

	objs, refs, err := w.WriteAllAnnotationsForPage(page, 12)
	require.NoError(t, err)
	require.Len(t, refs, 1)
	require.Len(t, objs, 1)
	got := string(objs[0].Data)
	assert.Contains(t, got, "/Name /Comment#20Icon")
	assert.Contains(t, got, "/P 12 0 R")

	legacyObjs, _, err := w.WriteAllAnnotations(page)
	require.NoError(t, err)
	require.Len(t, legacyObjs, 1)
	assert.NotContains(t, string(legacyObjs[0].Data), "/P ")
}
