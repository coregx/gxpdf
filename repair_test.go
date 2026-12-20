package gxpdf

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/coregx/gxpdf/internal/testutil"
)

func repairObjects() []string {
	return []string{
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 200 300] >>`,
		`<< /Type /Page /Parent 2 0 R >>`,
	}
}

func validPDFBytes(t *testing.T, objects ...string) []byte {
	t.Helper()
	pdf := testutil.BuildPDF(objects...)
	if _, err := OpenFromBytes(pdf); err != nil {
		t.Fatalf("fixture is not valid: %v", err)
	}
	return pdf
}

func withStartXRefOffset(pdf []byte, offset string) []byte {
	idx := bytes.LastIndex(pdf, []byte("startxref"))
	if idx < 0 {
		panic("fixture has no startxref")
	}
	out := make([]byte, 0, idx+len(offset)+32)
	out = append(out, pdf[:idx]...)
	out = append(out, "startxref\n"...)
	out = append(out, offset...)
	out = append(out, "\n%%EOF\n"...)
	return out
}

func withoutStartXRef(pdf []byte) []byte {
	idx := bytes.LastIndex(pdf, []byte("startxref"))
	if idx < 0 {
		panic("fixture has no startxref")
	}
	out := make([]byte, idx)
	copy(out, pdf[:idx])
	return out
}

func TestStrictOpenRejectsBrokenStartXRef(t *testing.T) {
	broken := withStartXRefOffset(validPDFBytes(t, repairObjects()...), "999999999")
	if _, err := OpenFromBytes(broken); err == nil {
		t.Fatal("OpenFromBytes on broken startxref = nil error, want error")
	}
	if _, err := OpenFromBytesWithOptions(broken, OpenOptions{Repair: false}); err == nil {
		t.Fatal("OpenFromBytesWithOptions(Repair:false) on broken startxref = nil error, want error")
	}
}

func TestRepairOutOfRangeStartXRef(t *testing.T) {
	broken := withStartXRefOffset(validPDFBytes(t, repairObjects()...), "999999999")
	doc, err := OpenFromBytesWithOptions(broken, OpenOptions{Repair: true})
	if err != nil {
		t.Fatalf("OpenFromBytesWithOptions(Repair:true): %v", err)
	}
	defer func() { _ = doc.Close() }()
	if !doc.Repaired() {
		t.Error("Repaired() = false, want true")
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
	if err := doc.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	// A normally opened document is never reported as repaired.
	normal := openTestPDF(t, repairObjects()...)
	if normal.Repaired() {
		t.Error("normal OpenFromBytes reports Repaired() = true")
	}
}

func TestRepairMissingStartXRef(t *testing.T) {
	broken := withoutStartXRef(validPDFBytes(t, repairObjects()...))
	if _, err := OpenFromBytes(broken); err == nil {
		t.Fatal("strict open of PDF without startxref: want error")
	}
	doc, err := OpenFromBytesWithOptions(broken, OpenOptions{Repair: true})
	if err != nil {
		t.Fatalf("repair open without startxref: %v", err)
	}
	defer func() { _ = doc.Close() }()
	if !doc.Repaired() || doc.PageCount() != 1 {
		t.Errorf("Repaired=%v PageCount=%d, want true, 1", doc.Repaired(), doc.PageCount())
	}
}

func TestRepairTruncatedTail(t *testing.T) {
	pdf := validPDFBytes(t, repairObjects()...)
	idx := bytes.LastIndex(pdf, []byte("startxref"))
	broken := append([]byte(nil), pdf[:idx+len("startxref\n12")]...)
	if _, err := OpenFromBytes(broken); err == nil {
		t.Fatal("strict open of truncated tail: want error")
	}
	doc, err := OpenFromBytesWithOptions(broken, OpenOptions{Repair: true})
	if err != nil {
		t.Fatalf("repair open of truncated tail: %v", err)
	}
	defer func() { _ = doc.Close() }()
	if !doc.Repaired() || doc.PageCount() != 1 {
		t.Errorf("Repaired=%v PageCount=%d, want true, 1", doc.Repaired(), doc.PageCount())
	}
}

func TestRepairFileAndReaderOptions(t *testing.T) {
	broken := withStartXRefOffset(validPDFBytes(t, repairObjects()...), "999999999")

	path := filepath.Join(t.TempDir(), "broken.pdf")
	if err := os.WriteFile(path, broken, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := OpenWithOptions(path, OpenOptions{Repair: false}); err == nil {
		t.Error("OpenWithOptions(strict) on broken file: want error")
	}
	doc, err := OpenWithOptions(path, OpenOptions{Repair: true})
	if err != nil {
		t.Fatalf("OpenWithOptions(repair) file: %v", err)
	}
	if !doc.Repaired() || doc.PageCount() != 1 {
		t.Errorf("file repair: Repaired=%v PageCount=%d", doc.Repaired(), doc.PageCount())
	}
	_ = doc.Close()

	if _, err := OpenReaderWithOptions(bytes.NewReader(broken), OpenOptions{Repair: false}); err == nil {
		t.Error("OpenReaderWithOptions(strict) on broken bytes: want error")
	}
	rdoc, err := OpenReaderWithOptions(bytes.NewReader(broken), OpenOptions{Repair: true})
	if err != nil {
		t.Fatalf("OpenReaderWithOptions(repair): %v", err)
	}
	defer func() { _ = rdoc.Close() }()
	if !rdoc.Repaired() || rdoc.Path() != "<reader>" || rdoc.PageCount() != 1 {
		t.Errorf("reader repair: Repaired=%v Path=%q PageCount=%d", rdoc.Repaired(), rdoc.Path(), rdoc.PageCount())
	}
}

func TestRepairAdoptsNewestValidSection(t *testing.T) {
	base := testutil.BuildPDF(incrementalFixtureObjects()...)
	updated, err := AddTextAnnotationIncremental(base, 1, sampleAnnotation())
	if err != nil {
		t.Fatalf("incremental update: %v", err)
	}
	// Corrupt only the newest startxref number: the older startxref marker in
	// the original revision stays valid and points to the older xref section.
	idx := bytes.LastIndex(updated, []byte("startxref"))
	broken := make([]byte, 0, idx+32)
	broken = append(broken, updated[:idx]...)
	broken = append(broken, "startxref\n999999999\n%%EOF\n"...)
	if _, err := OpenFromBytes(broken); err == nil {
		t.Fatal("strict open of corrupted newest startxref: want error")
	}
	doc, err := OpenFromBytesWithOptions(broken, OpenOptions{Repair: true})
	if err != nil {
		t.Fatalf("repair open: %v", err)
	}
	defer func() { _ = doc.Close() }()
	if !doc.Repaired() {
		t.Error("Repaired() = false, want true")
	}
	annots, err := doc.Annotations(1)
	if err != nil {
		t.Fatalf("Annotations: %v", err)
	}
	if len(annots) != 2 {
		t.Fatalf("repair adopted an older xref section: got %d annotations, want 2", len(annots))
	}
}

func TestRepairGarbageWithFakeStartXRef(t *testing.T) {
	pdf := validPDFBytes(t, repairObjects()...)
	broken := append(append([]byte(nil), pdf...), []byte("\n<html>garbage</html>\nstartxref\n999999\n%%EOF\n")...)
	if _, err := OpenFromBytes(broken); err == nil {
		t.Fatal("strict open with fake trailing startxref: want error")
	}
	doc, err := OpenFromBytesWithOptions(broken, OpenOptions{Repair: true})
	if err != nil {
		t.Fatalf("repair open with trailing garbage: %v", err)
	}
	defer func() { _ = doc.Close() }()
	if !doc.Repaired() || doc.PageCount() != 1 {
		t.Errorf("Repaired=%v PageCount=%d, want true, 1", doc.Repaired(), doc.PageCount())
	}
	g, err := doc.PageGeometry(1)
	if err != nil || !rectNear(g.MediaBox, Rect{0, 0, 200, 300}) {
		t.Errorf("geometry = %+v, %v", g, err)
	}
}

func TestRepairNoValidSectionFails(t *testing.T) {
	broken := []byte("%PDF-1.7\nthis file has no xref section at all\n")
	if _, err := OpenFromBytesWithOptions(broken, OpenOptions{Repair: true}); err == nil {
		t.Fatal("repair open of garbage with no xref: want error")
	}
}

func TestRepairHostileObjectHeaderInStreamIgnored(t *testing.T) {
	fake := `1 0 obj << /Type /Catalog /Pages 99 0 R >> endobj`
	objects := []string{
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 111 222] >>`,
		`<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>`,
		testutil.Stream("", fake+"\nBT ET"),
	}
	broken := withStartXRefOffset(validPDFBytes(t, objects...), "999999999")
	doc, err := OpenFromBytesWithOptions(broken, OpenOptions{Repair: true})
	if err != nil {
		t.Fatalf("repair open: %v", err)
	}
	defer func() { _ = doc.Close() }()
	if !doc.Repaired() || doc.PageCount() != 1 {
		t.Fatalf("Repaired=%v PageCount=%d, want true, 1", doc.Repaired(), doc.PageCount())
	}
	g, err := doc.PageGeometry(1)
	if err != nil || !rectNear(g.MediaBox, Rect{0, 0, 111, 222}) {
		t.Fatalf("catalog/page was substituted: geometry=%+v err=%v", g, err)
	}
}

func TestRepairHostileDuplicateObjectHeaderIgnored(t *testing.T) {
	pdf := validPDFBytes(t, repairObjects()...)
	var buf bytes.Buffer
	buf.Write(pdf)
	buf.WriteString("\n1 0 obj << /Type /Catalog /Pages 99 0 R >> endobj\nstartxref\n999999\n%%EOF\n")
	doc, err := OpenFromBytesWithOptions(buf.Bytes(), OpenOptions{Repair: true})
	if err != nil {
		t.Fatalf("repair open with duplicate catalog header: %v", err)
	}
	defer func() { _ = doc.Close() }()
	g, err := doc.PageGeometry(1)
	if err != nil || !rectNear(g.MediaBox, Rect{0, 0, 200, 300}) {
		t.Fatalf("duplicate object header substituted the catalog: geometry=%+v err=%v", g, err)
	}
}

func TestRepairHostileFakeXRefInStreamIgnored(t *testing.T) {
	fakeXRef := "xref\n0 1\n0000000000 65535 f \ntrailer\n<< /Size 1 /Root 1 0 R >>\n"
	objects := []string{
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 123 456] >>`,
		`<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>`,
		testutil.Stream("", fakeXRef),
	}
	broken := withStartXRefOffset(validPDFBytes(t, objects...), "999999999")
	doc, err := OpenFromBytesWithOptions(broken, OpenOptions{Repair: true})
	if err != nil {
		t.Fatalf("repair open with fake xref inside stream: %v", err)
	}
	defer func() { _ = doc.Close() }()
	g, err := doc.PageGeometry(1)
	if err != nil || !rectNear(g.MediaBox, Rect{0, 0, 123, 456}) {
		t.Fatalf("fake in-stream xref changed the document: geometry=%+v err=%v", g, err)
	}
}

// buildXRefStreamPDF builds a minimal PDF using an uncompressed xref stream and
// returns the bytes and the xref stream's offset.
func buildXRefStreamPDF(t *testing.T) ([]byte, int) {
	t.Helper()
	objects := []string{
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 321 654] >>`,
		`<< /Type /Page /Parent 2 0 R >>`,
	}
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.5\n%\xE2\xE3\xCF\xD3\n")
	offsets := make([]int, len(objects)+2) // 0-based: object N at index N
	for i, body := range objects {
		offsets[i+1] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", i+1, body)
	}
	xrefOffset := buf.Len()
	xrefObjNum := len(objects) + 1
	offsets[xrefObjNum] = xrefOffset

	const entrySize = 4 // /W [1 2 1]
	entries := make([]byte, 0, (xrefObjNum+1)*entrySize)
	// Entry 0: free list head.
	entries = append(entries, 0, 0, 0, 0)
	for i := 1; i <= xrefObjNum; i++ {
		entries = append(entries, 1)
		var off [2]byte
		binary.BigEndian.PutUint16(off[:], uint16(offsets[i]))
		entries = append(entries, off[0], off[1], 0)
	}
	fmt.Fprintf(&buf, "%d 0 obj\n<< /Type /XRef /Size %d /W [1 2 1] /Root 1 0 R /Length %d >>\nstream\n",
		xrefObjNum, xrefObjNum+1, len(entries))
	buf.Write(entries)
	buf.WriteString("\nendstream\nendobj\n")
	fmt.Fprintf(&buf, "startxref\n%d\n%%%%EOF\n", xrefOffset)
	return buf.Bytes(), xrefOffset
}

func TestRepairXRefStreamCandidate(t *testing.T) {
	pdf, _ := buildXRefStreamPDF(t)
	if _, err := OpenFromBytes(pdf); err != nil {
		t.Fatalf("strict open of xref-stream fixture: %v", err)
	}
	broken := withStartXRefOffset(pdf, "999999999")
	if _, err := OpenFromBytes(broken); err == nil {
		t.Fatal("strict open of broken xref stream: want error")
	}
	doc, err := OpenFromBytesWithOptions(broken, OpenOptions{Repair: true})
	if err != nil {
		t.Fatalf("repair open of xref stream: %v", err)
	}
	defer func() { _ = doc.Close() }()
	if !doc.Repaired() {
		t.Error("Repaired() = false, want true")
	}
	g, err := doc.PageGeometry(1)
	if err != nil || !rectNear(g.MediaBox, Rect{0, 0, 321, 654}) {
		t.Errorf("geometry = %+v, %v", g, err)
	}
}
