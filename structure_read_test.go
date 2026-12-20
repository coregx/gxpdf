package gxpdf

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/coregx/gxpdf/internal/testutil"
)

func openTestPDF(t *testing.T, objects ...string) *Document {
	t.Helper()
	doc, err := OpenFromBytes(testutil.BuildPDF(objects...))
	if err != nil {
		t.Fatalf("OpenFromBytes: %v", err)
	}
	t.Cleanup(func() { _ = doc.Close() })
	return doc
}

func rectNear(got, want Rect) bool {
	const eps = 1e-9
	return absF(got.X1-want.X1) < eps && absF(got.Y1-want.Y1) < eps &&
		absF(got.X2-want.X2) < eps && absF(got.Y2-want.Y2) < eps
}

func absF(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

// --- geometry -----------------------------------------------------------------

func TestPageGeometry_InheritedAndPageOverride(t *testing.T) {
	doc := openTestPDF(t,
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 /MediaBox [0 0 400 500] /CropBox [20 10 320 410] /Rotate 90 >>`,
		`<< /Type /Page /Parent 2 0 R >>`,
		`<< /Type /Page /Parent 2 0 R /MediaBox [400 500 0 0] /CropBox [320 410 20 10] /Rotate -90 >>`,
	)

	g1, err := doc.Page(0).Geometry()
	if err != nil {
		t.Fatalf("page 0 Geometry: %v", err)
	}
	if !rectNear(g1.MediaBox, Rect{0, 0, 400, 500}) {
		t.Errorf("page 0 MediaBox = %+v", g1.MediaBox)
	}
	if !rectNear(g1.CropBox, Rect{20, 10, 320, 410}) || !g1.HasCropBox {
		t.Errorf("page 0 CropBox = %+v has=%v", g1.CropBox, g1.HasCropBox)
	}
	if g1.Rotation != 90 {
		t.Errorf("page 0 Rotation = %d, want 90", g1.Rotation)
	}

	g2, err := doc.Page(1).Geometry()
	if err != nil {
		t.Fatalf("page 1 Geometry: %v", err)
	}
	if !rectNear(g2.MediaBox, Rect{0, 0, 400, 500}) {
		t.Errorf("page 1 normalized MediaBox = %+v", g2.MediaBox)
	}
	if !rectNear(g2.CropBox, Rect{20, 10, 320, 410}) || !g2.HasCropBox {
		t.Errorf("page 1 normalized CropBox = %+v has=%v", g2.CropBox, g2.HasCropBox)
	}
	if g2.Rotation != 270 { // -90 normalized mod 360
		t.Errorf("page 1 Rotation = %d, want 270", g2.Rotation)
	}

	dg, err := doc.PageGeometry(2)
	if err != nil {
		t.Fatalf("Document.PageGeometry(2): %v", err)
	}
	if dg != g2 {
		t.Errorf("Document.PageGeometry(2) = %+v, want %+v", dg, g2)
	}
}

func TestPageGeometry_DefaultsAndRotationWrap(t *testing.T) {
	doc := openTestPDF(t,
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 /MediaBox [0 0 612 792] >>`,
		`<< /Type /Page /Parent 2 0 R /Rotate 360 >>`,
		`<< /Type /Page /Parent 2 0 R /Rotate 810 >>`,
	)
	g1, err := doc.Page(0).Geometry()
	if err != nil {
		t.Fatalf("page 0: %v", err)
	}
	if !rectNear(g1.CropBox, g1.MediaBox) || g1.HasCropBox {
		t.Errorf("default CropBox = %+v has=%v, want MediaBox %+v with HasCropBox=false", g1.CropBox, g1.HasCropBox, g1.MediaBox)
	}
	if g1.Rotation != 0 {
		t.Errorf("360 rotation = %d, want 0", g1.Rotation)
	}
	g2, err := doc.Page(1).Geometry()
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	if g2.Rotation != 90 {
		t.Errorf("810 rotation = %d, want 90", g2.Rotation)
	}
}

func TestPageGeometry_NullEntriesInherit(t *testing.T) {
	doc := openTestPDF(t,
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 200] /CropBox [10 10 90 190] /Rotate 180 >>`,
		`<< /Type /Page /Parent 2 0 R /MediaBox null /CropBox null /Rotate null >>`,
	)
	g, err := doc.Page(0).Geometry()
	if err != nil {
		t.Fatalf("Geometry: %v", err)
	}
	if !rectNear(g.MediaBox, Rect{0, 0, 100, 200}) {
		t.Errorf("MediaBox = %+v, want inherited 0,0,100,200", g.MediaBox)
	}
	if !rectNear(g.CropBox, Rect{10, 10, 90, 190}) || !g.HasCropBox {
		t.Errorf("CropBox = %+v has=%v, want inherited 10,10,90,190", g.CropBox, g.HasCropBox)
	}
	if g.Rotation != 180 {
		t.Errorf("Rotation = %d, want inherited 180", g.Rotation)
	}
}

func TestPageGeometry_ParentCycleAndDepth(t *testing.T) {
	// A cyclic /Parent chain terminates and still finds inherited attributes.
	doc := openTestPDF(t,
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 >>`,
		`<< /Type /Page /Parent 4 0 R >>`,
		`<< /Type /Page /Parent 5 0 R >>`,
		`<< /Type /Page /Parent 4 0 R /MediaBox [0 0 10 20] >>`,
	)
	g, err := doc.Page(0).Geometry()
	if err != nil {
		t.Fatalf("Geometry with cyclic parent chain: %v", err)
	}
	if !rectNear(g.MediaBox, Rect{0, 0, 10, 20}) {
		t.Errorf("MediaBox = %+v, want 0,0,10,20", g.MediaBox)
	}

	// Attributes placed deeper than maxPageInheritanceDepth are not reached.
	const chain = maxPageInheritanceDepth + 4
	objects := []string{
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 >>`,
		`<< /Type /Page /Parent 4 0 R >>`,
	}
	for i := 0; i < chain; i++ {
		objNum := 4 + i
		if i == chain-1 {
			objects = append(objects, `<< /MediaBox [0 0 10 20] >>`)
		} else {
			objects = append(objects, fmt.Sprintf(`<< /Parent %d 0 R >>`, objNum+1))
		}
	}
	deep := openTestPDF(t, objects...)
	if _, err := deep.Page(0).Geometry(); err == nil {
		t.Fatal("Geometry below the inheritance depth limit: want error")
	}
}

func TestPageGeometry_Errors(t *testing.T) {
	cases := []struct {
		name    string
		objects []string
	}{
		{
			name: "missing MediaBox",
			objects: []string{
				`<< /Type /Catalog /Pages 2 0 R >>`,
				`<< /Type /Pages /Kids [3 0 R] /Count 1 >>`,
				`<< /Type /Page /Parent 2 0 R >>`,
			},
		},
		{
			name: "invalid MediaBox",
			objects: []string{
				`<< /Type /Catalog /Pages 2 0 R >>`,
				`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100] >>`,
				`<< /Type /Page /Parent 2 0 R >>`,
			},
		},
		{
			name: "non-90 rotation",
			objects: []string{
				`<< /Type /Catalog /Pages 2 0 R >>`,
				`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] /Rotate 45 >>`,
				`<< /Type /Page /Parent 2 0 R >>`,
			},
		},
		{
			name: "invalid CropBox",
			objects: []string{
				`<< /Type /Catalog /Pages 2 0 R >>`,
				`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] /CropBox [0 0 100] >>`,
				`<< /Type /Page /Parent 2 0 R >>`,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := openTestPDF(t, tc.objects...)
			if _, err := doc.Page(0).Geometry(); err == nil {
				t.Fatal("Geometry() = nil error, want error")
			}
		})
	}

	doc := openTestPDF(t,
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>`,
		`<< /Type /Page /Parent 2 0 R >>`,
	)
	if _, err := doc.PageGeometry(0); err == nil {
		t.Error("Document.PageGeometry(0) = nil error, want out-of-range error")
	}
	if _, err := doc.PageGeometry(2); err == nil {
		t.Error("Document.PageGeometry(2) = nil error, want out-of-range error")
	}
}

// --- annotations --------------------------------------------------------------

func annotationFixture() []string {
	return []string{
		`<< /Type /Catalog /Pages 2 0 R /Outlines 15 0 R /Names << /Dests 13 0 R >> /Dests << /LegacyDest [3 0 R /Fit] >> >>`,
		`<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 /MediaBox [0 0 400 500] >>`,
		`<< /Type /Page /Parent 2 0 R /Annots [5 0 R 6 0 R 7 0 R 8 0 R 9 0 R 10 0 R 11 0 R null 12 0 R] >>`,
		`<< /Type /Page /Parent 2 0 R >>`,
		`<< /Type /Annot /Subtype /Text /Rect [120 220 100 200] /Contents <FEFF041F04400438043204350442> /T (Reviewer) /NM (note-1) /M (D:20261221000000Z) /C [1 0.9 0] /Open true /Name /Comment >>`,
		`<< /Type /Annot /Subtype /Link /Rect [10 10 110 30] /A << /S /URI /URI (https://example.org/a?b=c) >> >>`,
		`<< /Type /Annot /Subtype /Link /Rect [10 40 110 60] /Dest [4 0 R /Fit] >>`,
		`<< /Type /Annot /Subtype /Link /Rect [10 70 110 90] /Dest (ChapterTwo) >>`,
		`<< /Type /Annot /Subtype /Link /Rect [10 100 110 120] /A << /S /GoTo /D /LegacyDest >> >>`,
		`<< /Type /Annot /Subtype /Link /Rect [10 130 110 150] /Dest [3 0 R /Fit] /A << /S /URI /URI (mailto:a@b.c) >> >>`,
		`<< /Type /Annot /Subtype /Link /Rect [10 160 110 180] /Dest [1 /Fit] >>`,
		`<< /Type /Annot /Subtype /Widget /Rect [0 0 10 10] /FT /Btn >>`,
		`<< /Kids [14 0 R] >>`,
		`<< /Names [(ChapterTwo) [4 0 R /Fit] (PageOne) [3 0 R /Fit]] >>`,
		`<< /Type /Outlines /First 16 0 R /Last 18 0 R /Count 3 >>`,
		`<< /Title (Chapter One) /Parent 15 0 R /Next 18 0 R /First 17 0 R /Last 17 0 R /Dest [3 0 R /Fit] >>`,
		`<< /Title <FEFF0413043B04300432043000200032> /Parent 16 0 R /A << /S /GoTo /D (ChapterTwo) >> >>`,
		`<< /Title (Appendix) /Parent 15 0 R /Prev 16 0 R /Dest (MissingDest) >>`,
	}
}

func TestPageAnnotations_TextAndLinks(t *testing.T) {
	doc := openTestPDF(t, annotationFixture()...)
	annots, err := doc.Page(0).Annotations()
	if err != nil {
		t.Fatalf("Annotations: %v", err)
	}
	if len(annots) != 8 {
		t.Fatalf("got %d annotations, want 8 (null skipped)", len(annots))
	}

	text := annots[0]
	if text.Subtype != AnnotationSubtypeText {
		t.Errorf("annots[0].Subtype = %q", text.Subtype)
	}
	if !rectNear(text.Rect, Rect{100, 200, 120, 220}) {
		t.Errorf("text Rect = %+v, want normalized 100,200,120,220", text.Rect)
	}
	if text.Contents != "Привет" {
		t.Errorf("text Contents = %q, want %q", text.Contents, "Привет")
	}
	if text.Title != "Reviewer" || text.Name != "note-1" || text.Modified != "D:20261221000000Z" {
		t.Errorf("text metadata = T:%q NM:%q M:%q", text.Title, text.Name, text.Modified)
	}
	if len(text.Color) != 3 || absF(text.Color[0]-1) > 1e-9 || absF(text.Color[1]-0.9) > 1e-9 || text.Color[2] != 0 {
		t.Errorf("text Color = %v", text.Color)
	}
	if !text.Open || text.Icon != "Comment" {
		t.Errorf("text Open=%v Icon=%q", text.Open, text.Icon)
	}

	want := []struct {
		uri  string
		dest int
	}{
		{"https://example.org/a?b=c", 0}, // 1 URI
		{"", 2},                          // 2 explicit dest page ref
		{"", 2},                          // 3 named dest in /Names tree
		{"", 1},                          // 4 named dest in /Dests dict via GoTo
		{"mailto:a@b.c", 1},              // 5 both URI and dest
		{"", 2},                          // 6 integer destination (0-based 1)
	}
	for i, w := range want {
		a := annots[1+i]
		if a.Subtype != AnnotationSubtypeLink {
			t.Errorf("annots[%d].Subtype = %q, want Link", 1+i, a.Subtype)
		}
		if a.URI != w.uri || a.DestPage != w.dest {
			t.Errorf("link %d: URI=%q DestPage=%d, want URI=%q DestPage=%d", i, a.URI, a.DestPage, w.uri, w.dest)
		}
	}
	if annots[7].Subtype != "Widget" {
		t.Errorf("unknown subtype = %q, want Widget", annots[7].Subtype)
	}

	// Second page has no annotations.
	empty, err := doc.Page(1).Annotations()
	if err != nil {
		t.Fatalf("page 2 Annotations: %v", err)
	}
	if len(empty) != 0 {
		t.Errorf("page 2 got %d annotations, want 0", len(empty))
	}

	// The same results through the Document helper (1-based page number).
	viaDoc, err := doc.Annotations(1)
	if err != nil {
		t.Fatalf("Document.Annotations(1): %v", err)
	}
	if !reflect.DeepEqual(viaDoc, annots) {
		t.Errorf("Document.Annotations(1) differs from Page.Annotations()")
	}
}

func TestPageAnnotations_NullHandling(t *testing.T) {
	doc := openTestPDF(t,
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 /MediaBox [0 0 100 100] >>`,
		`<< /Type /Page /Parent 2 0 R /Annots null >>`,
		`<< /Type /Page /Parent 2 0 R /Annots [5 0 R] >>`,
		`<< /Type /Annot /Subtype /Link /Rect [0 0 10 10] /Dest null /A << /S /GoTo /D [4 0 R /Fit] >> >>`,
	)
	annots1, err := doc.Page(0).Annotations()
	if err != nil || len(annots1) != 0 {
		t.Errorf("page with /Annots null = %+v, %v; want empty, nil", annots1, err)
	}
	annots2, err := doc.Page(1).Annotations()
	if err != nil {
		t.Fatalf("page 2 Annotations: %v", err)
	}
	if len(annots2) != 1 || annots2[0].DestPage != 2 {
		t.Errorf("link with null /Dest and GoTo action = %+v, want DestPage 2", annots2)
	}
	if err := doc.Validate(); err != nil {
		t.Errorf("Validate: %v", err)
	}
}

func TestNamedDestinationAliasesAndCycles(t *testing.T) {
	doc := openTestPDF(t,
		`<< /Type /Catalog /Pages 2 0 R /Dests << /A (B) /B (A) /Alias /LegacyDest /LegacyDest [3 0 R /Fit] >> >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>`,
		`<< /Type /Page /Parent 2 0 R /Annots [4 0 R 5 0 R] >>`,
		`<< /Type /Annot /Subtype /Link /Rect [0 0 10 10] /Dest (A) >>`,
		`<< /Type /Annot /Subtype /Link /Rect [0 0 10 10] /Dest (Alias) >>`,
	)
	annots, err := doc.Page(0).Annotations()
	if err != nil {
		t.Fatalf("Annotations: %v", err)
	}
	if len(annots) != 2 {
		t.Fatalf("got %d annotations, want 2", len(annots))
	}
	if annots[0].DestPage != 0 {
		t.Errorf("cyclic named destination DestPage = %d, want 0", annots[0].DestPage)
	}
	if annots[1].DestPage != 1 {
		t.Errorf("aliased named destination DestPage = %d, want 1", annots[1].DestPage)
	}
}

func TestPageAnnotations_EntryLimit(t *testing.T) {
	annotsLiteral := "[" + strings.Repeat("0 0 R ", maxAnnotationEntries+1) + "]"
	doc := openTestPDF(t,
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>`,
		`<< /Type /Page /Parent 2 0 R /Annots `+annotsLiteral+` >>`,
	)
	if _, err := doc.Page(0).Annotations(); !errors.Is(err, ErrResourceLimitExceeded) {
		t.Errorf("Annotations error = %v, want ErrResourceLimitExceeded", err)
	}
	if err := doc.Validate(); !errors.Is(err, ErrResourceLimitExceeded) {
		t.Errorf("Validate error = %v, want ErrResourceLimitExceeded", err)
	}
}

func TestPageAnnotations_IndirectArrayAndIndirectField(t *testing.T) {
	doc := openTestPDF(t,
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>`,
		`<< /Type /Page /Parent 2 0 R /Annots 4 0 R >>`,
		`[5 0 R]`,
		`<< /Type /Annot /Subtype /Text /Rect [1 2 3 4] /Contents 6 0 R >>`,
		`(indirect contents)`,
	)
	annots, err := doc.Page(0).Annotations()
	if err != nil {
		t.Fatalf("Annotations: %v", err)
	}
	if len(annots) != 1 || annots[0].Contents != "indirect contents" {
		t.Fatalf("annotations = %+v", annots)
	}
	if !rectNear(annots[0].Rect, Rect{1, 2, 3, 4}) {
		t.Errorf("Rect = %+v", annots[0].Rect)
	}
}

func TestPageAnnotations_MalformedAnnotsArray(t *testing.T) {
	doc := openTestPDF(t,
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>`,
		`<< /Type /Page /Parent 2 0 R /Annots 42 >>`,
	)
	if _, err := doc.Page(0).Annotations(); err == nil {
		t.Fatal("Annotations() on non-array /Annots = nil error, want error")
	}
	if err := doc.Validate(); err == nil {
		t.Fatal("Validate() on non-array /Annots = nil error, want error")
	}
}

func TestPageAnnotations_UnresolvedEntriesSkipped(t *testing.T) {
	doc := openTestPDF(t,
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>`,
		`<< /Type /Page /Parent 2 0 R /Annots [99 0 R (not a dict) 4 0 R] >>`,
		`<< /Type /Annot /Subtype /Text /Rect [5 6 7 8] /Contents (ok) >>`,
	)
	annots, err := doc.Page(0).Annotations()
	if err != nil {
		t.Fatalf("Annotations: %v", err)
	}
	if len(annots) != 1 || annots[0].Contents != "ok" {
		t.Fatalf("annotations = %+v, want only the valid entry", annots)
	}
}

// --- outline ------------------------------------------------------------------

func TestDocumentOutline(t *testing.T) {
	doc := openTestPDF(t, annotationFixture()...)
	items, err := doc.Outline()
	if err != nil {
		t.Fatalf("Outline: %v", err)
	}
	want := []OutlineItem{
		{Title: "Chapter One", Page: 1, Level: 1},
		{Title: "Глава 2", Page: 2, Level: 2},
		{Title: "Appendix", Page: 0, Level: 1},
	}
	if len(items) != len(want) {
		t.Fatalf("got %d outline items, want %d: %+v", len(items), len(want), items)
	}
	for i := range want {
		if items[i] != want[i] {
			t.Errorf("outline[%d] = %+v, want %+v", i, items[i], want[i])
		}
	}
}

func TestDocumentOutline_MissingAndMalformed(t *testing.T) {
	doc := openTestPDF(t,
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>`,
		`<< /Type /Page /Parent 2 0 R >>`,
	)
	items, err := doc.Outline()
	if err != nil || len(items) != 0 {
		t.Fatalf("Outline without /Outlines = %+v, %v; want empty, nil", items, err)
	}

	// Malformed item (bad Dest) is skipped; its sibling still appears; a cycle
	// through /Next must terminate.
	doc2 := openTestPDF(t,
		`<< /Type /Catalog /Pages 2 0 R /Outlines 4 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>`,
		`<< /Type /Page /Parent 2 0 R >>`,
		`<< /Type /Outlines /First 5 0 R /Last 7 0 R >>`,
		`<< /Title (Bad) /Next 6 0 R /Dest [999 0 R /Fit] >>`,
		`<< /Title (Good) /Next 5 0 R /Dest [3 0 R /Fit] >>`,
		`(broken)`,
	)
	items2, err := doc2.Outline()
	if err != nil {
		t.Fatalf("Outline malformed: %v", err)
	}
	if len(items2) != 2 {
		t.Fatalf("outline = %+v, want 2 items (cycle stopped)", items2)
	}
	if items2[0].Title != "Bad" || items2[0].Page != 0 || items2[0].Level != 1 {
		t.Errorf("items2[0] = %+v", items2[0])
	}
	if items2[1].Title != "Good" || items2[1].Page != 1 || items2[1].Level != 1 {
		t.Errorf("items2[1] = %+v", items2[1])
	}
}

// --- validate -----------------------------------------------------------------

func TestValidate_ValidDocument(t *testing.T) {
	doc := openTestPDF(t, annotationFixture()...)
	if err := doc.Validate(); err != nil {
		t.Fatalf("Validate on valid fixture: %v", err)
	}
}

func TestValidate_ToleratesContentAnomalies(t *testing.T) {
	doc := openTestPDF(t,
		`<< /Type /Catalog /Pages 2 0 R /Outlines 6 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>`,
		`<< /Type /Page /Parent 2 0 R /Annots [4 0 R 5 0 R null 99 0 R (junk)] >>`,
		`<< /Type /Annot /Subtype /Link /Rect [0 0 10 10] /Dest (NoSuchDest) /A << /S /GoToR /F (other.pdf) /D [0 /Fit] >> >>`,
		`<< /Type /Annot /Subtype /Mystery /Rect [0 0 5 5] >>`,
		`<< /Title (Broken) /Dest [999 0 R /Fit] >>`,
	)
	if err := doc.Validate(); err != nil {
		t.Fatalf("Validate must tolerate content-level anomalies: %v", err)
	}
}

func TestValidate_PageTreeStructuralErrors(t *testing.T) {
	cases := []struct {
		name    string
		objects []string
	}{
		{
			name: "count mismatch",
			objects: []string{
				`<< /Type /Catalog /Pages 2 0 R >>`,
				`<< /Type /Pages /Kids [3 0 R] /Count 2 /MediaBox [0 0 100 100] >>`,
				`<< /Type /Page /Parent 2 0 R >>`,
			},
		},
		{
			name: "duplicate page in kids",
			objects: []string{
				`<< /Type /Catalog /Pages 2 0 R >>`,
				`<< /Type /Pages /Kids [3 0 R 3 0 R] /Count 2 /MediaBox [0 0 100 100] >>`,
				`<< /Type /Page /Parent 2 0 R >>`,
			},
		},
		{
			name: "unresolved kid",
			objects: []string{
				`<< /Type /Catalog /Pages 2 0 R >>`,
				`<< /Type /Pages /Kids [3 0 R 77 0 R] /Count 2 /MediaBox [0 0 100 100] >>`,
				`<< /Type /Page /Parent 2 0 R >>`,
			},
		},
		{
			name: "missing MediaBox",
			objects: []string{
				`<< /Type /Catalog /Pages 2 0 R >>`,
				`<< /Type /Pages /Kids [3 0 R] /Count 1 >>`,
				`<< /Type /Page /Parent 2 0 R >>`,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := openTestPDF(t, tc.objects...)
			if err := doc.Validate(); err == nil {
				t.Fatal("Validate() = nil, want structural error")
			}
		})
	}
}

func TestRectDimensions(t *testing.T) {
	r := Rect{X1: 10, Y1: 20, X2: 110, Y2: 70}
	if r.Width() != 100 || r.Height() != 50 {
		t.Errorf("Width=%v Height=%v, want 100, 50", r.Width(), r.Height())
	}
}

func TestPDFTextStringDecoding(t *testing.T) {
	doc := openTestPDF(t,
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>`,
		`<< /Type /Page /Parent 2 0 R /Annots [4 0 R 5 0 R] >>`,
		`<< /Type /Annot /Subtype /Text /Rect [0 0 10 10] /Contents <80A0> /T <FFFE1F04> >>`,
		`<< /Type /Annot /Subtype /Text /Rect [0 0 10 10] /Contents (plain) /T <EFBBBF4869> >>`,
	)
	annots, err := doc.Page(0).Annotations()
	if err != nil {
		t.Fatalf("Annotations: %v", err)
	}
	if len(annots) != 2 {
		t.Fatalf("got %d annotations", len(annots))
	}
	if annots[0].Contents != "•€" {
		t.Errorf("PDFDocEncoding Contents = %q, want bullet+euro", annots[0].Contents)
	}
	if annots[0].Title != "П" {
		t.Errorf("UTF-16LE Title = %q, want П", annots[0].Title)
	}
	if annots[1].Contents != "plain" || annots[1].Title != "Hi" {
		t.Errorf("plain/UTF-8 strings = %q / %q", annots[1].Contents, annots[1].Title)
	}
}

func TestDirectPageDictionary(t *testing.T) {
	doc := openTestPDF(t,
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [<< /Type /Page /MediaBox [0 0 30 40] >>] /Count 1 >>`,
	)
	if got := doc.PageCount(); got != 1 {
		t.Fatalf("PageCount = %d, want 1", got)
	}
	g, err := doc.Page(0).Geometry()
	if err != nil {
		t.Fatalf("Geometry: %v", err)
	}
	if !rectNear(g.MediaBox, Rect{0, 0, 30, 40}) {
		t.Errorf("MediaBox = %+v", g.MediaBox)
	}
	annots, err := doc.Page(0).Annotations()
	if err != nil || len(annots) != 0 {
		t.Errorf("Annotations = %+v, %v; want empty, nil", annots, err)
	}
}

func TestDocumentAnnotations_OutOfRange(t *testing.T) {
	doc := openTestPDF(t,
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>`,
		`<< /Type /Page /Parent 2 0 R >>`,
	)
	if _, err := doc.Annotations(0); err == nil {
		t.Error("Annotations(0): want error")
	}
	if _, err := doc.Annotations(2); err == nil {
		t.Error("Annotations(2): want error")
	}
}

func TestPageAnnotations_MalformedOptionalFields(t *testing.T) {
	doc := openTestPDF(t,
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>`,
		`<< /Type /Page /Parent 2 0 R /Annots [4 0 R] >>`,
		`<< /Type /Annot /Subtype /Text /Rect [0 0] /C [1 2] /Contents (keep) >>`,
	)
	annots, err := doc.Page(0).Annotations()
	if err != nil {
		t.Fatalf("Annotations: %v", err)
	}
	if len(annots) != 1 {
		t.Fatalf("got %d annotations, want 1", len(annots))
	}
	if annots[0].Rect != (Rect{}) {
		t.Errorf("malformed Rect = %+v, want zero", annots[0].Rect)
	}
	if annots[0].Color != nil {
		t.Errorf("malformed Color = %v, want nil", annots[0].Color)
	}
	if annots[0].Contents != "keep" {
		t.Errorf("Contents = %q, want keep", annots[0].Contents)
	}
	if err := doc.Validate(); err != nil {
		t.Errorf("Validate must tolerate malformed optional annotation fields: %v", err)
	}
}

func TestReadStructureErrorSentinels(t *testing.T) {
	docNoMedia := openTestPDF(t,
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 >>`,
		`<< /Type /Page /Parent 2 0 R >>`,
	)
	if _, err := docNoMedia.Page(0).Geometry(); !errors.Is(err, ErrCorrupted) {
		t.Errorf("Geometry error = %v, want ErrCorrupted", err)
	}
	if err := docNoMedia.Validate(); !errors.Is(err, ErrCorrupted) {
		t.Errorf("Validate error = %v, want ErrCorrupted", err)
	}

	docBadAnnots := openTestPDF(t,
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>`,
		`<< /Type /Page /Parent 2 0 R /Annots 42 >>`,
	)
	if _, err := docBadAnnots.Page(0).Annotations(); !errors.Is(err, ErrCorrupted) {
		t.Errorf("Annotations error = %v, want ErrCorrupted", err)
	}
	if err := docBadAnnots.Validate(); !errors.Is(err, ErrCorrupted) {
		t.Errorf("Validate error = %v, want ErrCorrupted", err)
	}
}

func TestReadStructure_ContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	doc, err := OpenFromBytesWithContext(ctx, testutil.BuildPDF(annotationFixture()...))
	if err != nil {
		t.Fatalf("OpenFromBytesWithContext: %v", err)
	}
	defer func() { _ = doc.Close() }()
	cancel()

	if _, err := doc.Page(0).Geometry(); !errors.Is(err, context.Canceled) {
		t.Errorf("Geometry error = %v, want context.Canceled", err)
	}
	if _, err := doc.Page(0).Annotations(); !errors.Is(err, context.Canceled) {
		t.Errorf("Annotations error = %v, want context.Canceled", err)
	}
	if _, err := doc.Outline(); !errors.Is(err, context.Canceled) {
		t.Errorf("Outline error = %v, want context.Canceled", err)
	}
	if err := doc.Validate(); !errors.Is(err, context.Canceled) {
		t.Errorf("Validate error = %v, want context.Canceled", err)
	}
}

func TestReadStructure_ConcurrentReads(t *testing.T) {
	doc := openTestPDF(t, annotationFixture()...)
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				g, err := doc.Page(0).Geometry()
				if err != nil || g.Rotation != 0 || g.MediaBox != (Rect{0, 0, 400, 500}) {
					errCh <- fmt.Errorf("Geometry = %+v, %v", g, err)
					return
				}
				annots, err := doc.Page(0).Annotations()
				if err != nil || len(annots) != 8 {
					errCh <- fmt.Errorf("Annotations len=%d, %v", len(annots), err)
					return
				}
				items, err := doc.Outline()
				if err != nil || len(items) != 3 {
					errCh <- fmt.Errorf("Outline len=%d, %v", len(items), err)
					return
				}
				if err := doc.Validate(); err != nil {
					errCh <- fmt.Errorf("Validate: %w", err)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func FuzzReadStructure(f *testing.F) {
	f.Add(testutil.BuildPDF(annotationFixture()...))
	f.Fuzz(func(t *testing.T, data []byte) {
		doc, err := OpenFromBytes(data)
		if err != nil {
			return
		}
		defer func() { _ = doc.Close() }()
		count := doc.PageCount()
		if count > 0 && count <= 64 {
			_, _ = doc.Page(0).Geometry()
			_, _ = doc.Page(0).Annotations()
			_, _ = doc.Outline()
			_ = doc.Validate()
		}
	})
}

func TestValidate_DepthLimitedPageTree(t *testing.T) {
	const depth = 300
	objects := make([]string, 0, depth+2)
	objects = append(objects, `<< /Type /Catalog /Pages 2 0 R >>`)
	for i := 0; i < depth; i++ {
		kids := fmt.Sprintf("%d 0 R", 3+i)
		objects = append(objects, fmt.Sprintf(`<< /Type /Pages /Kids [%s] /Count 1 /MediaBox [0 0 100 100] >>`, kids))
	}
	objects = append(objects, `<< /Type /Page >>`)
	doc := openTestPDF(t, objects...)
	if err := doc.Validate(); err == nil {
		t.Fatal("Validate() on over-deep page tree = nil, want error")
	}
}
