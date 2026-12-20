package gxpdf

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coregx/gxpdf/internal/security"
	"github.com/coregx/gxpdf/internal/testutil"
)

func incrementalFixtureObjects() []string {
	return []string{
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 /MediaBox [0 0 400 500] >>`,
		`<< /Type /Page /Parent 2 0 R /Annots [5 0 R] /Rotate 180 /CropBox [20 30 380 470] >>`,
		`<< /Type /Page /Parent 2 0 R >>`,
		`<< /Type /Annot /Subtype /Text /Rect [10 10 30 30] /Contents (old note) /T (Old) >>`,
	}
}

func sampleAnnotation() Annotation {
	return Annotation{
		Subtype:  AnnotationSubtypeText,
		Rect:     Rect{X1: 100, Y1: 200, X2: 120, Y2: 220},
		Contents: "New note Привет",
		Title:    "Alice",
		Name:     "note-1",
		Icon:     "Comment",
		Modified: "D:20261221120000Z",
		Color:    []float64{1, 0.9, 0},
		Open:     true,
	}
}

func TestAddTextAnnotationIncremental_RoundTripAndChain(t *testing.T) {
	orig := testutil.BuildPDF(incrementalFixtureObjects()...)
	origCopy := append([]byte(nil), orig...)
	annot := sampleAnnotation()

	out, err := AddTextAnnotationIncremental(orig, 1, annot)
	if err != nil {
		t.Fatalf("AddTextAnnotationIncremental: %v", err)
	}
	if !bytes.Equal(orig, origCopy) {
		t.Fatal("input slice was modified")
	}
	if !bytes.HasPrefix(out, orig) {
		t.Fatal("output does not start with the original bytes")
	}
	if len(out) <= len(orig) {
		t.Fatal("output did not grow")
	}
	if &out[0] == &orig[0] {
		t.Fatal("output shares the input backing array")
	}
	out[0] = 'X'
	if orig[0] == 'X' {
		t.Fatal("mutating output modified the input")
	}
	out[0] = orig[0]

	doc, err := OpenFromBytes(out)
	if err != nil {
		t.Fatalf("OpenFromBytes(updated): %v", err)
	}
	defer func() { _ = doc.Close() }()
	if err := doc.Validate(); err != nil {
		t.Fatalf("Validate(updated): %v", err)
	}
	if doc.PageCount() != 2 {
		t.Fatalf("PageCount = %d, want 2", doc.PageCount())
	}
	g, err := doc.PageGeometry(1)
	if err != nil {
		t.Fatalf("PageGeometry: %v", err)
	}
	if !rectNear(g.MediaBox, Rect{0, 0, 400, 500}) ||
		!rectNear(g.CropBox, Rect{20, 30, 380, 470}) ||
		!g.HasCropBox || g.Rotation != 180 {
		t.Errorf("geometry not preserved: %+v", g)
	}
	annots, err := doc.Annotations(1)
	if err != nil {
		t.Fatalf("Annotations(1): %v", err)
	}
	if len(annots) != 2 {
		t.Fatalf("page 1 annotations = %d, want 2", len(annots))
	}
	if annots[0].Contents != "old note" || annots[0].Title != "Old" {
		t.Errorf("existing annotation changed: %+v", annots[0])
	}
	got := annots[1]
	if got.Subtype != AnnotationSubtypeText || !rectNear(got.Rect, annot.Rect) {
		t.Errorf("new annotation subtype/rect = %q %+v", got.Subtype, got.Rect)
	}
	if got.Contents != annot.Contents || got.Title != annot.Title || got.Name != annot.Name {
		t.Errorf("new annotation text fields = %+v", got)
	}
	if got.Icon != "Comment" || got.Modified != annot.Modified || !got.Open {
		t.Errorf("new annotation metadata = Icon:%q Modified:%q Open:%v", got.Icon, got.Modified, got.Open)
	}
	if len(got.Color) != 3 || got.Color[0] != 1 || got.Color[1] != 0.9 || got.Color[2] != 0 {
		t.Errorf("new annotation color = %v", got.Color)
	}
	annots2, err := doc.Annotations(2)
	if err != nil || len(annots2) != 0 {
		t.Errorf("page 2 annotations = %+v, %v; want none", annots2, err)
	}

	// A second incremental update on top of the first must keep the /Prev chain.
	second := Annotation{
		Subtype:  AnnotationSubtypeText,
		Rect:     Rect{X1: 140, Y1: 240, X2: 160, Y2: 260},
		Contents: "second",
	}
	out2, err := AddTextAnnotationIncremental(out, 2, second)
	if err != nil {
		t.Fatalf("second AddTextAnnotationIncremental: %v", err)
	}
	if !bytes.HasPrefix(out2, out) {
		t.Fatal("second output does not preserve the first output prefix")
	}
	doc2, err := OpenFromBytes(out2)
	if err != nil {
		t.Fatalf("OpenFromBytes(second): %v", err)
	}
	defer func() { _ = doc2.Close() }()
	if err := doc2.Validate(); err != nil {
		t.Fatalf("Validate(second): %v", err)
	}
	page1, err := doc2.Annotations(1)
	if err != nil || len(page1) != 2 {
		t.Errorf("page 1 after second update = %d, %v", len(page1), err)
	}
	page2, err := doc2.Annotations(2)
	if err != nil || len(page2) != 1 || page2[0].Contents != "second" {
		t.Errorf("page 2 after second update = %+v, %v", page2, err)
	}
}

func TestAddTextAnnotationIncremental_Defaults(t *testing.T) {
	orig := testutil.BuildPDF(incrementalFixtureObjects()...)
	out, err := AddTextAnnotationIncremental(orig, 2, Annotation{
		Subtype:  AnnotationSubtypeText,
		Rect:     Rect{X1: 10, Y1: 20, X2: 30, Y2: 40},
		Contents: "minimal",
	})
	if err != nil {
		t.Fatalf("AddTextAnnotationIncremental: %v", err)
	}
	suffix := out[len(orig):]
	for _, needle := range []string{"/Name /Comment", "/Open false", "/F 4", "/P 4 0 R", "/Contents (minimal)"} {
		if !bytes.Contains(suffix, []byte(needle)) {
			t.Errorf("update lacks %q: %s", needle, suffix)
		}
	}
	for _, absent := range []string{" /NM ", " /T ", " /M ", " /C "} {
		if bytes.Contains(suffix, []byte(absent)) {
			t.Errorf("update unexpectedly contains %q: %s", absent, suffix)
		}
	}
	doc, err := OpenFromBytes(out)
	if err != nil {
		t.Fatalf("OpenFromBytes: %v", err)
	}
	defer func() { _ = doc.Close() }()
	annots, err := doc.Annotations(2)
	if err != nil || len(annots) != 1 {
		t.Fatalf("Annotations(2) = %+v, %v", annots, err)
	}
	if annots[0].Icon != "Comment" || annots[0].Open || annots[0].Color != nil || annots[0].Name != "" {
		t.Errorf("default annotation = %+v", annots[0])
	}
}

func TestAddTextAnnotationIncremental_XRefStreamSource(t *testing.T) {
	orig, _ := buildXRefStreamPDF(t)
	annot := sampleAnnotation()
	out, err := AddTextAnnotationIncremental(orig, 1, annot)
	if err != nil {
		t.Fatalf("AddTextAnnotationIncremental(xref stream): %v", err)
	}
	if !bytes.HasPrefix(out, orig) {
		t.Fatal("output does not preserve prefix")
	}
	suffix := out[len(orig):]
	if !bytes.Contains(suffix, []byte("/Type /XRef")) || !bytes.Contains(suffix, []byte("/W [1 8 2]")) {
		t.Errorf("new xref stream dictionary missing: %s", suffix)
	}
	if bytes.Contains(suffix, []byte("\nxref\n")) {
		t.Error("xref-stream source must not be followed by a classic xref table")
	}

	doc, err := OpenFromBytes(out)
	if err != nil {
		t.Fatalf("OpenFromBytes: %v", err)
	}
	defer func() { _ = doc.Close() }()
	if err := doc.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	g, err := doc.PageGeometry(1)
	if err != nil || !rectNear(g.MediaBox, Rect{0, 0, 321, 654}) {
		t.Errorf("geometry = %+v, %v", g, err)
	}
	annots, err := doc.Annotations(1)
	if err != nil || len(annots) != 1 || annots[0].Contents != annot.Contents {
		t.Fatalf("annotations = %+v, %v", annots, err)
	}

	// A second update on xref-stream output must keep working.
	out2, err := AddTextAnnotationIncremental(out, 1, Annotation{
		Subtype:  AnnotationSubtypeText,
		Rect:     Rect{X1: 1, Y1: 2, X2: 3, Y2: 4},
		Contents: "second",
	})
	if err != nil {
		t.Fatalf("second update: %v", err)
	}
	doc2, err := OpenFromBytes(out2)
	if err != nil {
		t.Fatalf("OpenFromBytes(second): %v", err)
	}
	defer func() { _ = doc2.Close() }()
	if err := doc2.Validate(); err != nil {
		t.Fatalf("Validate(second): %v", err)
	}
	annots2, err := doc2.Annotations(1)
	if err != nil || len(annots2) != 2 {
		t.Fatalf("after second update annotations = %+v, %v", annots2, err)
	}
}

func buildObjStmPDF(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.5\n%\xE2\xE3\xCF\xD3\n")
	offsets := make(map[int]int64)
	writeObj := func(num int, body string) {
		offsets[num] = int64(buf.Len())
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", num, body)
	}
	writeObj(1, `<< /Type /Catalog /Pages 2 0 R >>`)
	writeObj(2, `<< /Type /Pages /Kids [3 0 R] /Count 1 >>`)
	pageBody := `<< /Type /Page /Parent 2 0 R /MediaBox [0 0 111 222] /Rotate 90 >>`
	const objStmHeader = "3 0 "
	content := objStmHeader + pageBody
	writeObj(4, fmt.Sprintf("<< /Type /ObjStm /N 1 /First %d /Length %d >>\nstream\n%s\nendstream",
		len(objStmHeader), len(content), content))

	xrefOffset := int64(buf.Len())
	offsets[5] = xrefOffset
	const entrySize = 7 // /W [1 4 2]
	entries := make([]byte, 0, 6*entrySize)
	addEntry := func(typ byte, field2 uint32, field3 uint16) {
		var e [entrySize]byte
		e[0] = typ
		binary.BigEndian.PutUint32(e[1:5], field2)
		binary.BigEndian.PutUint16(e[5:7], field3)
		entries = append(entries, e[:]...)
	}
	addEntry(0, 0, 0)
	for _, num := range []int{1, 2} {
		addEntry(1, uint32(offsets[num]), 0)
	}
	addEntry(2, 4, 0) // object 3: compressed in ObjStm 4, index 0
	for _, num := range []int{4, 5} {
		addEntry(1, uint32(offsets[num]), 0)
	}
	fmt.Fprintf(&buf, "5 0 obj\n<< /Type /XRef /Size 6 /W [1 4 2] /Root 1 0 R /Length %d >>\nstream\n",
		len(entries))
	buf.Write(entries)
	buf.WriteString("\nendstream\nendobj\n")
	fmt.Fprintf(&buf, "startxref\n%d\n%%%%EOF\n", xrefOffset)
	return buf.Bytes()
}

func TestAddTextAnnotationIncremental_ObjStmSource(t *testing.T) {
	orig := buildObjStmPDF(t)
	doc, err := OpenFromBytes(orig)
	if err != nil {
		t.Fatalf("source does not open: %v", err)
	}
	if err := doc.Validate(); err != nil {
		t.Fatalf("source Validate: %v", err)
	}
	_ = doc.Close()

	out, err := AddTextAnnotationIncremental(orig, 1, sampleAnnotation())
	if err != nil {
		t.Fatalf("AddTextAnnotationIncremental(objstm source): %v", err)
	}
	if !bytes.HasPrefix(out, orig) {
		t.Fatal("output does not preserve prefix")
	}
	updated, err := OpenFromBytes(out)
	if err != nil {
		t.Fatalf("OpenFromBytes(updated): %v", err)
	}
	defer func() { _ = updated.Close() }()
	if err := updated.Validate(); err != nil {
		t.Fatalf("updated Validate: %v", err)
	}
	g, err := updated.PageGeometry(1)
	if err != nil || !rectNear(g.MediaBox, Rect{0, 0, 111, 222}) || g.Rotation != 90 {
		t.Errorf("geometry = %+v, %v", g, err)
	}
	annots, err := updated.Annotations(1)
	if err != nil || len(annots) != 1 || annots[0].Contents != sampleAnnotation().Contents {
		t.Errorf("annotations = %+v, %v", annots, err)
	}
}

func TestAddTextAnnotationIncremental_SharedIndirectAnnots(t *testing.T) {
	orig := testutil.BuildPDF(
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 /MediaBox [0 0 100 100] >>`,
		`<< /Type /Page /Parent 2 0 R /Annots 5 0 R >>`,
		`<< /Type /Page /Parent 2 0 R /Annots 5 0 R >>`,
		`[6 0 R]`,
		`<< /Type /Annot /Subtype /Text /Rect [1 1 5 5] /Contents (shared) >>`,
	)
	out, err := AddTextAnnotationIncremental(orig, 1, sampleAnnotation())
	if err != nil {
		t.Fatalf("AddTextAnnotationIncremental: %v", err)
	}
	doc, err := OpenFromBytes(out)
	if err != nil {
		t.Fatalf("OpenFromBytes: %v", err)
	}
	defer func() { _ = doc.Close() }()
	page1, err := doc.Annotations(1)
	if err != nil || len(page1) != 2 {
		t.Errorf("page 1 annots = %d, %v; want 2", len(page1), err)
	}
	page2, err := doc.Annotations(2)
	if err != nil || len(page2) != 1 || page2[0].Contents != "shared" {
		t.Errorf("shared indirect /Annots leaked update to page 2: %+v, %v", page2, err)
	}
}

func buildClassicGenPDF(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.7\n%\xE2\xE3\xCF\xD3\n")
	offsets := make(map[int]int64)
	gens := map[int]int{3: 2}
	writeObj := func(num, gen int, body string) {
		offsets[num] = int64(buf.Len())
		fmt.Fprintf(&buf, "%d %d obj\n%s\nendobj\n", num, gen, body)
	}
	writeObj(1, 0, `<< /Type /Catalog /Pages 2 0 R >>`)
	writeObj(2, 0, `<< /Type /Pages /Kids [3 2 R] /Count 1 /MediaBox [0 0 100 100] >>`)
	writeObj(3, 2, `<< /Type /Page /Parent 2 0 R /Rotate 270 >>`)
	xrefOffset := int64(buf.Len())
	fmt.Fprintf(&buf, "xref\n0 4\n0000000000 65535 f \n")
	for _, num := range []int{1, 2, 3} {
		fmt.Fprintf(&buf, "%010d %05d n \n", offsets[num], gens[num])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size 4 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xrefOffset)
	return buf.Bytes()
}

func buildXRefStreamGenPDF(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.5\n%\xE2\xE3\xCF\xD3\n")
	offsets := make([]int64, 5)
	fmt.Fprintf(&buf, "1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	fmt.Fprintf(&buf, "2 0 obj\n<< /Type /Pages /Kids [3 2 R] /Count 1 >>\nendobj\n")
	offsets[1] = int64(bytes.Index(buf.Bytes(), []byte("1 0 obj")))
	offsets[2] = int64(bytes.Index(buf.Bytes(), []byte("2 0 obj")))
	offsets[3] = int64(buf.Len())
	buf.WriteString("3 2 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Rotate 270 >>\nendobj\n")
	xrefOffset := int64(buf.Len())
	offsets[4] = xrefOffset
	const entrySize = 7
	entries := make([]byte, 0, 5*entrySize)
	addEntry := func(typ byte, field2 uint32, field3 uint16) {
		var e [entrySize]byte
		e[0] = typ
		binary.BigEndian.PutUint32(e[1:5], field2)
		binary.BigEndian.PutUint16(e[5:7], field3)
		entries = append(entries, e[:]...)
	}
	addEntry(0, 0, 0)
	addEntry(1, uint32(offsets[1]), 0)
	addEntry(1, uint32(offsets[2]), 0)
	addEntry(1, uint32(offsets[3]), 2)
	addEntry(1, uint32(offsets[4]), 0)
	fmt.Fprintf(&buf, "4 0 obj\n<< /Type /XRef /Size 5 /W [1 4 2] /Root 1 0 R /Length %d >>\nstream\n", len(entries))
	buf.Write(entries)
	buf.WriteString("\nendstream\nendobj\n")
	fmt.Fprintf(&buf, "startxref\n%d\n%%%%EOF\n", xrefOffset)
	return buf.Bytes()
}

func TestAddTextAnnotationIncremental_NonzeroGeneration(t *testing.T) {
	cases := []struct {
		name string
		pdf  func(*testing.T) []byte
	}{
		{"classic", buildClassicGenPDF},
		{"xref stream", buildXRefStreamGenPDF},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			orig := tc.pdf(t)
			doc, err := OpenFromBytes(orig)
			if err != nil {
				t.Fatalf("source does not open: %v", err)
			}
			_ = doc.Close()

			out, err := AddTextAnnotationIncremental(orig, 1, sampleAnnotation())
			if err != nil {
				t.Fatalf("update: %v", err)
			}
			if !bytes.Contains(out[len(orig):], []byte("/P 3 2 R")) {
				t.Errorf("annotation /P does not preserve page generation: %s", out[len(orig):])
			}
			updated, err := OpenFromBytes(out)
			if err != nil {
				t.Fatalf("OpenFromBytes(updated): %v", err)
			}
			defer func() { _ = updated.Close() }()
			if err := updated.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
			g, err := updated.PageGeometry(1)
			if err != nil || g.Rotation != 270 {
				t.Errorf("geometry = %+v, %v", g, err)
			}
			annots, err := updated.Annotations(1)
			if err != nil || len(annots) != 1 {
				t.Fatalf("annotations = %+v, %v", annots, err)
			}
		})
	}
}

func buildHybridPDF(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.7\n%\xE2\xE3\xCF\xD3\n")
	offsets := make(map[int]int64)
	writeObj := func(num int, body string) {
		offsets[num] = int64(buf.Len())
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", num, body)
	}
	writeObj(1, `<< /Type /Catalog /Pages 2 0 R >>`)
	writeObj(2, `<< /Type /Pages /Kids [3 0 R] /Count 1 >>`)
	const objStmHeader = "3 0 "
	pageBody := `<< /Type /Page /Parent 2 0 R /MediaBox [0 0 333 444] /Rotate 90 >>`
	content := objStmHeader + pageBody
	writeObj(4, fmt.Sprintf("<< /Type /ObjStm /N 1 /First %d /Length %d >>\nstream\n%s\nendstream",
		len(objStmHeader), len(content), content))

	// XRefStm stream object 5: supplies compressed object 3 only.
	offsets[5] = int64(buf.Len())
	const entrySize = 7
	var stmEntry [entrySize]byte
	stmEntry[0] = 2
	binary.BigEndian.PutUint32(stmEntry[1:5], 4)
	binary.BigEndian.PutUint16(stmEntry[5:7], 0)
	fmt.Fprintf(&buf, "5 0 obj\n<< /Type /XRef /Size 6 /W [1 4 2] /Index [3 1] /Root 1 0 R /Length 7 >>\nstream\n")
	buf.Write(stmEntry[:])
	buf.WriteString("\nendstream\nendobj\n")

	xrefOffset := int64(buf.Len())
	fmt.Fprintf(&buf, "xref\n0 3\n0000000000 65535 f \n%010d 00000 n \n%010d 00000 n \n",
		offsets[1], offsets[2])
	fmt.Fprintf(&buf, "4 2\n%010d 00000 n \n%010d 00000 n \n", offsets[4], offsets[5])
	fmt.Fprintf(&buf, "trailer\n<< /Size 6 /Root 1 0 R /XRefStm %d >>\nstartxref\n%d\n%%%%EOF\n",
		offsets[5], xrefOffset)
	return buf.Bytes()
}

func TestAddTextAnnotationIncremental_HybridXRefStmSource(t *testing.T) {
	orig := buildHybridPDF(t)
	doc, err := OpenFromBytes(orig)
	if err != nil {
		t.Fatalf("hybrid source does not open: %v", err)
	}
	if err := doc.Validate(); err != nil {
		t.Fatalf("hybrid source Validate: %v", err)
	}
	_ = doc.Close()

	out, err := AddTextAnnotationIncremental(orig, 1, sampleAnnotation())
	if err != nil {
		t.Fatalf("update hybrid source: %v", err)
	}
	suffix := out[len(orig):]
	if bytes.Contains(suffix, []byte("/XRefStm")) {
		t.Errorf("new trailer must drop /XRefStm: %s", suffix)
	}
	updated, err := OpenFromBytes(out)
	if err != nil {
		t.Fatalf("OpenFromBytes(updated): %v", err)
	}
	defer func() { _ = updated.Close() }()
	if err := updated.Validate(); err != nil {
		t.Fatalf("Validate(updated): %v", err)
	}
	g, err := updated.PageGeometry(1)
	if err != nil || !rectNear(g.MediaBox, Rect{0, 0, 333, 444}) || g.Rotation != 90 {
		t.Errorf("geometry = %+v, %v", g, err)
	}
	annots, err := updated.Annotations(1)
	if err != nil || len(annots) != 1 {
		t.Fatalf("annotations = %+v, %v", annots, err)
	}
}

func TestAddTextAnnotationIncremental_LargeDeclaredSize(t *testing.T) {
	orig := bytes.Replace(validPDFBytes(t, repairObjects()...), []byte("/Size 4"), []byte("/Size 2000000000"), 1)
	if !bytes.Contains(orig, []byte("/Size 2000000000")) {
		t.Fatal("fixture replacement failed")
	}
	doc, err := OpenFromBytes(orig)
	if err != nil {
		t.Fatalf("source with large /Size does not open: %v", err)
	}
	_ = doc.Close()

	out, err := AddTextAnnotationIncremental(orig, 1, sampleAnnotation())
	if err != nil {
		t.Fatalf("update with large /Size: %v", err)
	}
	if len(out)-len(orig) > 4096 {
		t.Errorf("update suffix unexpectedly large: %d bytes", len(out)-len(orig))
	}
	if !bytes.Contains(out[len(orig):], []byte("2000000000 0 obj")) {
		t.Errorf("expected new annotation object number at /Size: %s", out[len(orig):])
	}
	updated, err := OpenFromBytes(out)
	if err != nil {
		t.Fatalf("OpenFromBytes(updated): %v", err)
	}
	defer func() { _ = updated.Close() }()
	annots, err := updated.Annotations(1)
	if err != nil || len(annots) != 1 {
		t.Fatalf("annotations = %+v, %v", annots, err)
	}

	overflow := bytes.Replace(validPDFBytes(t, repairObjects()...), []byte("/Size 4"), []byte("/Size 2147483647"), 1)
	if _, err := AddTextAnnotationIncremental(overflow, 1, sampleAnnotation()); !errors.Is(err, ErrResourceLimitExceeded) {
		t.Errorf("overflow /Size error = %v, want ErrResourceLimitExceeded", err)
	}
}

func TestAddTextAnnotationIncremental_HeaderOffset(t *testing.T) {
	base := validPDFBytes(t, repairObjects()...)
	orig := append([]byte("  \n"), base...)
	doc, err := OpenFromBytes(orig)
	if err != nil {
		t.Fatalf("header-offset source does not open: %v", err)
	}
	_ = doc.Close()

	out, err := AddTextAnnotationIncremental(orig, 1, sampleAnnotation())
	if err != nil {
		t.Fatalf("update header-offset source: %v", err)
	}
	if !bytes.HasPrefix(out, orig) {
		t.Fatal("header-offset prefix not preserved")
	}
	updated, err := OpenFromBytes(out)
	if err != nil {
		t.Fatalf("OpenFromBytes(updated): %v", err)
	}
	defer func() { _ = updated.Close() }()
	if err := updated.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	annots, err := updated.Annotations(1)
	if err != nil || len(annots) != 1 {
		t.Fatalf("annotations = %+v, %v", annots, err)
	}
}

func TestAddTextAnnotationIncremental_HeaderOffsetXRefStream(t *testing.T) {
	base, _ := buildXRefStreamPDF(t)
	orig := append([]byte(" \n"), base...)
	doc, err := OpenFromBytes(orig)
	if err != nil {
		t.Fatalf("header-offset xref stream source does not open: %v", err)
	}
	_ = doc.Close()

	out, err := AddTextAnnotationIncremental(orig, 1, sampleAnnotation())
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if !bytes.HasPrefix(out, orig) {
		t.Fatal("prefix not preserved")
	}
	updated, err := OpenFromBytes(out)
	if err != nil {
		t.Fatalf("OpenFromBytes(updated): %v", err)
	}
	defer func() { _ = updated.Close() }()
	if err := updated.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	annots, err := updated.Annotations(1)
	if err != nil || len(annots) != 1 {
		t.Fatalf("annotations = %+v, %v", annots, err)
	}
}

func TestAddTextAnnotationIncremental_PreservesTrailerKeys(t *testing.T) {
	objects := append(incrementalFixtureObjects(), `<< /Title (Keep Info) >>`)
	orig := testutil.BuildPDF(objects...)
	oldTrailer := []byte("<< /Size 7 /Root 1 0 R >>")
	newTrailer := []byte("<< /Size 7 /Root 1 0 R /Info 6 0 R /ID [<AABB> <AABB>] /CustomKey /KeepMe >>")
	orig = bytes.Replace(orig, oldTrailer, newTrailer, 1)
	if !bytes.Contains(orig, newTrailer) {
		t.Fatal("trailer replacement failed")
	}
	out, err := AddTextAnnotationIncremental(orig, 1, sampleAnnotation())
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	suffix := out[len(orig):]
	for _, needle := range []string{"/Root 1 0 R", "/Info 6 0 R", "/ID [<AABB> <AABB>]", "/CustomKey /KeepMe"} {
		if !bytes.Contains(suffix, []byte(needle)) {
			t.Errorf("new trailer lacks %q: %s", needle, suffix)
		}
	}
	doc, err := OpenFromBytes(out)
	if err != nil {
		t.Fatalf("OpenFromBytes: %v", err)
	}
	defer func() { _ = doc.Close() }()
	if doc.Title() != "Keep Info" {
		t.Errorf("Info lost: Title=%q", doc.Title())
	}
	annots, err := doc.Annotations(1)
	if err != nil || len(annots) != 2 || annots[1].Contents != sampleAnnotation().Contents {
		t.Fatalf("annotations = %+v, %v", annots, err)
	}
}

func TestAddTextAnnotationIncremental_NoTrailingNewline(t *testing.T) {
	orig := bytes.TrimRight(validPDFBytes(t, repairObjects()...), "\r\n")
	out, err := AddTextAnnotationIncremental(orig, 1, sampleAnnotation())
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if !bytes.HasPrefix(out, orig) {
		t.Fatal("prefix not preserved")
	}
	doc, err := OpenFromBytes(out)
	if err != nil {
		t.Fatalf("OpenFromBytes: %v", err)
	}
	defer func() { _ = doc.Close() }()
	if err := doc.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	annots, err := doc.Annotations(1)
	if err != nil || len(annots) != 1 {
		t.Fatalf("annotations = %+v, %v", annots, err)
	}
}

func TestAddTextAnnotationIncremental_Validation(t *testing.T) {
	orig := testutil.BuildPDF(incrementalFixtureObjects()...)
	good := sampleAnnotation()
	cases := []struct {
		name    string
		pdf     []byte
		page    int
		mutate  func(*Annotation)
		wantErr error
	}{
		{"subtype link", orig, 1, func(a *Annotation) { a.Subtype = AnnotationSubtypeLink }, ErrUnsupportedFeature},
		{"uri set", orig, 1, func(a *Annotation) { a.URI = "https://example.org" }, nil},
		{"dest set", orig, 1, func(a *Annotation) { a.DestPage = 1 }, nil},
		{"reversed rect", orig, 1, func(a *Annotation) { a.Rect = Rect{20, 20, 10, 10} }, nil},
		{"zero width rect", orig, 1, func(a *Annotation) { a.Rect = Rect{10, 10, 10, 20} }, nil},
		{"NaN rect", orig, 1, func(a *Annotation) { a.Rect.X1 = math.NaN() }, nil},
		{"Inf rect", orig, 1, func(a *Annotation) { a.Rect.X2 = math.Inf(1) }, nil},
		{"color length 2", orig, 1, func(a *Annotation) { a.Color = []float64{1, 0} }, nil},
		{"color value > 1", orig, 1, func(a *Annotation) { a.Color = []float64{1, 2, 0} }, nil},
		{"undefined contents", orig, 1, func(a *Annotation) { a.Contents = "\xff" }, nil},
		{"oversized contents", orig, 1, func(a *Annotation) { a.Contents = strings.Repeat("a", 1<<20+1) }, ErrResourceLimitExceeded},
		{"page zero", orig, 0, nil, ErrPageNotFound},
		{"page too high", orig, 3, nil, ErrPageNotFound},
		{"nil pdf", nil, 1, nil, ErrCorrupted},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			annot := good
			if tc.mutate != nil {
				tc.mutate(&annot)
			}
			out, err := AddTextAnnotationIncremental(tc.pdf, tc.page, annot)
			if err == nil {
				t.Fatalf("want error, got %d bytes", len(out))
			}
			if out != nil {
				t.Errorf("error path returned %d bytes", len(out))
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Errorf("error = %v, want errors.Is(%v)", err, tc.wantErr)
			}
		})
	}

	// Direct page dictionary in a page tree has no indirect object number.
	direct := testutil.BuildPDF(
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [<< /Type /Page /MediaBox [0 0 100 100] >>] /Count 1 >>`,
	)
	if _, err := AddTextAnnotationIncremental(direct, 1, good); !errors.Is(err, ErrUnsupportedFeature) {
		t.Errorf("direct page error = %v, want ErrUnsupportedFeature", err)
	}

	// Malformed /Annots on the page.
	for name, pageObj := range map[string]string{
		"non-array annots":      `<< /Type /Page /Parent 2 0 R /Annots 42 >>`,
		"unresolved annots ref": `<< /Type /Page /Parent 2 0 R /Annots 99 0 R >>`,
	} {
		t.Run(name, func(t *testing.T) {
			pdf := testutil.BuildPDF(
				`<< /Type /Catalog /Pages 2 0 R >>`,
				`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>`,
				pageObj,
			)
			if _, err := AddTextAnnotationIncremental(pdf, 1, good); !errors.Is(err, ErrCorrupted) {
				t.Errorf("error = %v, want ErrCorrupted", err)
			}
		})
	}
}

func buildEncryptedPDFBytes(t *testing.T, userPassword string) []byte {
	t.Helper()
	const fileID = "0123456789abcdef"
	enc, err := security.NewRC4Encryptor(&security.EncryptionConfig{
		UserPassword:  userPassword,
		OwnerPassword: "owner-secret",
		Permissions:   security.PermissionPrint,
		KeyLength:     128,
		FileID:        fileID,
	})
	if err != nil {
		t.Fatalf("NewRC4Encryptor: %v", err)
	}
	d := enc.GetEncryptionDict()

	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n%\xE2\xE3\xCF\xD3\n")
	offsets := make(map[int]int64)
	writeObj := func(num int, body string) {
		offsets[num] = int64(buf.Len())
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", num, body)
	}
	writeObj(1, `<< /Type /Catalog /Pages 2 0 R >>`)
	writeObj(2, `<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>`)
	writeObj(3, `<< /Type /Page /Parent 2 0 R >>`)
	writeObj(4, fmt.Sprintf("<< /Filter /Standard /V %d /R %d /Length %d /P %d /O <%X> /U <%X> >>",
		d.V, d.R, d.Length, d.P, d.O, d.U))
	xrefOffset := int64(buf.Len())
	fmt.Fprintf(&buf, "xref\n0 5\n0000000000 65535 f \n")
	for num := 1; num <= 4; num++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[num])
	}
	idHex := strings.ToUpper(hex.EncodeToString([]byte(fileID)))
	fmt.Fprintf(&buf, "trailer\n<< /Size 5 /Root 1 0 R /Encrypt 4 0 R /ID [<%s> <%s>] >>\nstartxref\n%d\n%%%%EOF\n",
		idHex, idHex, xrefOffset)
	return buf.Bytes()
}

func buildUnsupportedEncryptionPDF(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.7\n%\xE2\xE3\xCF\xD3\n")
	offsets := make(map[int]int64)
	writeObj := func(num int, body string) {
		offsets[num] = int64(buf.Len())
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", num, body)
	}
	writeObj(1, `<< /Type /Catalog /Pages 2 0 R >>`)
	writeObj(2, `<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>`)
	writeObj(3, `<< /Type /Page /Parent 2 0 R >>`)
	writeObj(4, `<< /Filter /Standard /V 5 /R 6 /Length 256 /P -4 /O <00> /U <00> >>`)
	xrefOffset := int64(buf.Len())
	fmt.Fprintf(&buf, "xref\n0 5\n0000000000 65535 f \n")
	for num := 1; num <= 4; num++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[num])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size 5 /Root 1 0 R /Encrypt 4 0 R /ID [<0102> <0102>] >>\nstartxref\n%d\n%%%%EOF\n", xrefOffset)
	return buf.Bytes()
}

func TestAddTextAnnotationIncremental_ErrorClassification(t *testing.T) {
	// AES-256 V=5 is unsupported encryption: map to ErrUnsupportedFeature and
	// preserve the security cause, not ErrCorrupted.
	v5 := buildUnsupportedEncryptionPDF(t)
	if _, err := OpenFromBytes(v5); err == nil {
		t.Fatal("V=5 fixture unexpectedly opens")
	}
	_, err := AddTextAnnotationIncremental(v5, 1, sampleAnnotation())
	if !errors.Is(err, ErrUnsupportedFeature) {
		t.Errorf("V=5 error = %v, want ErrUnsupportedFeature", err)
	}
	if errors.Is(err, ErrCorrupted) {
		t.Errorf("V=5 error = %v, must not be ErrCorrupted", err)
	}
	if !errors.Is(err, security.ErrUnsupportedVersion) {
		t.Errorf("V=5 error = %v, want preserved security.ErrUnsupportedVersion cause", err)
	}

	// Password-required encrypted input preserves its security cause too.
	protected := buildEncryptedPDFBytes(t, "secret")
	_, err = AddTextAnnotationIncremental(protected, 1, sampleAnnotation())
	if !errors.Is(err, ErrUnsupportedFeature) || errors.Is(err, ErrCorrupted) {
		t.Errorf("password-protected error = %v, want only ErrUnsupportedFeature", err)
	}
	if !errors.Is(err, security.ErrPasswordRequired) {
		t.Errorf("password-protected error = %v, want preserved ErrPasswordRequired cause", err)
	}

	// Malformed and repair-required sources stay ErrCorrupted.
	for name, pdf := range map[string][]byte{
		"malformed":       []byte("not a pdf"),
		"requires repair": withStartXRefOffset(validPDFBytes(t, repairObjects()...), "999999999"),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := AddTextAnnotationIncremental(pdf, 1, sampleAnnotation())
			if !errors.Is(err, ErrCorrupted) {
				t.Errorf("error = %v, want ErrCorrupted", err)
			}
			if errors.Is(err, ErrUnsupportedFeature) {
				t.Errorf("error = %v, must not be ErrUnsupportedFeature", err)
			}
		})
	}
}

func TestAddTextAnnotationIncremental_EncryptedRejected(t *testing.T) {
	for _, userPassword := range []string{"secret", ""} {
		name := "password protected"
		if userPassword == "" {
			name = "empty user password"
		}
		t.Run(name, func(t *testing.T) {
			pdf := buildEncryptedPDFBytes(t, userPassword)
			if _, err := AddTextAnnotationIncremental(pdf, 1, sampleAnnotation()); !errors.Is(err, ErrUnsupportedFeature) {
				t.Errorf("error = %v, want ErrUnsupportedFeature", err)
			}
		})
	}
}

func TestAddTextAnnotationIncremental_InvalidStructureRejected(t *testing.T) {
	cases := map[string][]string{
		"page tree count mismatch": {
			`<< /Type /Catalog /Pages 2 0 R >>`,
			`<< /Type /Pages /Kids [3 0 R] /Count 2 /MediaBox [0 0 100 100] >>`,
			`<< /Type /Page /Parent 2 0 R >>`,
		},
		"unresolved page tree kid": {
			`<< /Type /Catalog /Pages 2 0 R >>`,
			`<< /Type /Pages /Kids [3 0 R 99 0 R] /Count 2 /MediaBox [0 0 100 100] >>`,
			`<< /Type /Page /Parent 2 0 R >>`,
		},
		"missing MediaBox": {
			`<< /Type /Catalog /Pages 2 0 R >>`,
			`<< /Type /Pages /Kids [3 0 R] /Count 1 >>`,
			`<< /Type /Page /Parent 2 0 R >>`,
		},
	}
	for name, objects := range cases {
		t.Run(name, func(t *testing.T) {
			pdf := testutil.BuildPDF(objects...)
			if _, err := AddTextAnnotationIncremental(pdf, 1, sampleAnnotation()); !errors.Is(err, ErrCorrupted) {
				t.Errorf("error = %v, want ErrCorrupted", err)
			}
		})
	}
}

func TestAddTextAnnotationIncremental_RecoveredSourceRejected(t *testing.T) {
	// Corrupt the xref offset of the only page object (object 3) so it points
	// at object 2's header; only lenient object recovery could read page 3.
	// Strict parsing used by incremental writing must reject the source.
	orig := testutil.BuildPDF(
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>`,
		`<< /Type /Page /Parent 2 0 R >>`,
	)
	lines := bytes.Split(orig, []byte("\n"))
	// Locate the in-use entry lines and replace object 3's offset with object
	// 2's offset.
	entryPrefix := []byte(" 00000 n ")
	var entryLines [][]byte
	for _, ln := range lines {
		if len(ln) >= 18 && bytes.HasSuffix(ln, entryPrefix) {
			entryLines = append(entryLines, ln)
		}
	}
	if len(entryLines) < 3 {
		t.Skipf("unexpected xref entry format (%d entries)", len(entryLines))
	}
	obj2Off := append([]byte(nil), entryLines[1][:10]...)
	corrupt := bytes.Replace(orig, entryLines[2], append(append([]byte(nil), obj2Off...), entryPrefix...), 1)
	if bytes.Equal(corrupt, orig) {
		t.Fatal("failed to corrupt xref entry")
	}
	// Strict opening used by incremental writing rejects the corruption.
	if _, err := AddTextAnnotationIncremental(corrupt, 1, sampleAnnotation()); err == nil {
		t.Fatal("incremental update of source requiring recovery must fail")
	}
	// Non-strict reading may recover (nearby scan); if it did, the recovered
	// marker must still prevent incremental writing.
	if doc, err := OpenFromBytes(corrupt); err == nil {
		_ = doc.Close()
	}
}

type failWriter struct {
	err error
}

func (w failWriter) Write([]byte) (int, error) { return 0, w.err }

func FuzzAddTextAnnotationIncremental(f *testing.F) {
	f.Add(testutil.BuildPDF(incrementalFixtureObjects()...))
	f.Fuzz(func(t *testing.T, data []byte) {
		out, err := AddTextAnnotationIncremental(data, 1, Annotation{
			Subtype:  AnnotationSubtypeText,
			Rect:     Rect{X1: 1, Y1: 2, X2: 3, Y2: 4},
			Contents: "fuzz",
		})
		if err != nil {
			return
		}
		if !bytes.HasPrefix(out, data) {
			t.Fatal("output lost the original prefix")
		}
		doc, err := OpenFromBytes(out)
		if err != nil {
			t.Fatalf("updated output does not reopen: %v", err)
		}
		defer func() { _ = doc.Close() }()
		if doc.PageCount() <= 64 {
			if err := doc.Validate(); err != nil {
				t.Fatalf("updated output does not validate: %v", err)
			}
		}
	})
}

func TestAddTextAnnotationIncrementalTo_Streaming(t *testing.T) {
	orig := testutil.BuildPDF(incrementalFixtureObjects()...)
	annot := sampleAnnotation()

	want, err := AddTextAnnotationIncremental(orig, 1, annot)
	if err != nil {
		t.Fatalf("bytes form: %v", err)
	}

	var dst bytes.Buffer
	if err := AddTextAnnotationIncrementalTo(&dst, bytes.NewReader(orig), 1, annot); err != nil {
		t.Fatalf("AddTextAnnotationIncrementalTo: %v", err)
	}
	if !bytes.Equal(dst.Bytes(), want) {
		t.Errorf("streaming output differs from byte-slice output")
	}

	// Caller-owned file is not closed.
	path := filepath.Join(t.TempDir(), "stream.pdf")
	if err := os.WriteFile(path, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	dst.Reset()
	if err := AddTextAnnotationIncrementalTo(&dst, f, 1, annot); err != nil {
		t.Fatalf("streaming from file: %v", err)
	}
	if !bytes.Equal(dst.Bytes(), want) {
		t.Error("streaming from file differs from byte-slice output")
	}
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatalf("caller file was closed: %v", err)
	}

	// Validation and parse errors must not write anything to dst.
	bad := annot
	bad.Rect = Rect{X1: 100, Y1: 100, X2: 50, Y2: 50}
	dst.Reset()
	if err := AddTextAnnotationIncrementalTo(&dst, bytes.NewReader(orig), 1, bad); err == nil {
		t.Error("invalid annotation: want error")
	}
	if dst.Len() != 0 {
		t.Errorf("dst written on validation error: %d bytes", dst.Len())
	}
	dst.Reset()
	if err := AddTextAnnotationIncrementalTo(&dst, bytes.NewReader([]byte("not a pdf")), 1, annot); err == nil {
		t.Error("corrupt source: want error")
	}
	if dst.Len() != 0 {
		t.Errorf("dst written on parse error: %d bytes", dst.Len())
	}

	// Destination write failure is reported.
	writeErr := errors.New("disk full")
	if err := AddTextAnnotationIncrementalTo(failWriter{err: writeErr}, bytes.NewReader(orig), 1, annot); !errors.Is(err, writeErr) {
		t.Errorf("writer error = %v, want %v", err, writeErr)
	}
	// Nil arguments are rejected.
	if err := AddTextAnnotationIncrementalTo(nil, bytes.NewReader(orig), 1, annot); err == nil {
		t.Error("nil dst: want error")
	}
	if err := AddTextAnnotationIncrementalTo(&dst, nil, 1, annot); err == nil {
		t.Error("nil src: want error")
	}
}
