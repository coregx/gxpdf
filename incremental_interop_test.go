package gxpdf

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/coregx/gxpdf/internal/testutil"
)

// TestAddTextAnnotationIncremental_PDFCPUInterop validates incremental outputs
// with an external pdfcpu binary when GXPDF_PDFCPU_BIN is set. It is skipped in
// CI where no binary is present.
func TestAddTextAnnotationIncremental_PDFCPUInterop(t *testing.T) {
	bin := os.Getenv("GXPDF_PDFCPU_BIN")
	if bin == "" {
		t.Skip("GXPDF_PDFCPU_BIN not set")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("GXPDF_PDFCPU_BIN: %v", err)
	}

	xrefStream, _ := buildXRefStreamPDF(t)
	classicBase := testutil.BuildPDF(incrementalFixtureObjects()...)
	first, err := AddTextAnnotationIncremental(classicBase, 1, sampleAnnotation())
	if err != nil {
		t.Fatalf("first classic update: %v", err)
	}
	chained, err := AddTextAnnotationIncremental(first, 2, Annotation{
		Subtype:  AnnotationSubtypeText,
		Rect:     Rect{X1: 5, Y1: 6, X2: 7, Y2: 8},
		Contents: "chained",
	})
	if err != nil {
		t.Fatalf("chained classic update: %v", err)
	}
	firstStream, err := AddTextAnnotationIncremental(xrefStream, 1, sampleAnnotation())
	if err != nil {
		t.Fatalf("first xref-stream update: %v", err)
	}
	chainedStream, err := AddTextAnnotationIncremental(firstStream, 1, Annotation{
		Subtype:  AnnotationSubtypeText,
		Rect:     Rect{X1: 5, Y1: 6, X2: 7, Y2: 8},
		Contents: "chained",
	})
	if err != nil {
		t.Fatalf("chained xref-stream update: %v", err)
	}
	cases := []struct {
		name string
		pdf  []byte
	}{
		{"classic", classicBase},
		{"classic-chain", chained},
		{"xref-stream", xrefStream},
		{"xref-stream-chain", chainedStream},
		{"objstm", buildObjStmPDF(t)},
		{"hybrid", buildHybridPDF(t)},
		{"header-offset", append([]byte("  \n"), validPDFBytes(t, repairObjects()...)...)},
		{"xref-stream-gen", buildXRefStreamGenPDF(t)},
	}
	dir := t.TempDir()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := AddTextAnnotationIncremental(tc.pdf, 1, sampleAnnotation())
			if err != nil {
				t.Fatalf("update: %v", err)
			}
			if !bytes.HasPrefix(out, tc.pdf) {
				t.Fatal("prefix not preserved")
			}
			path := filepath.Join(dir, tc.name+".pdf")
			if err := os.WriteFile(path, out, 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(bin, "validate", "-mode", "strict", path)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("pdfcpu validate failed: %v\n%s", err, output)
			}
		})
	}
}
