package gxpdf

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coregx/gxpdf/internal/parser"
	"github.com/coregx/gxpdf/internal/testutil"
)

// hostileCheckWait bounds how long one case may run before the test calls it a
// hang. It is a hang guard, not a performance assertion: every case here stops
// at a fixed limit inside the library, while shared CI runners vary in speed by
// an order of magnitude - the exponential Form graph finished in about 0.1 s on
// a workstation and took more than 10 s on a loaded macOS runner, which is how
// a 10 s leash became a flake. go test's own timeout is ten minutes.
const hostileCheckWait = 2 * time.Minute

// TestHostileDocuments exercises crafted or corrupted object graphs through
// the public API. Each case previously crashed the process (fatal stack
// overflow / out of memory, which recover cannot catch) or ran for minutes.
func TestHostileDocuments(t *testing.T) {
	formBomb := func() []string {
		// Eight Forms, each invoking the next ten times: 10^7 invocations.
		const levels = 8
		var xobjects strings.Builder
		for i := 1; i <= levels; i++ {
			fmt.Fprintf(&xobjects, "/X%d %d 0 R ", i, 5+i)
		}
		res := "<< /Font << /F1 4 0 R >> /XObject << " + xobjects.String() + ">> >>"
		objects := []string{
			"<< /Type /Catalog /Pages 2 0 R >>",
			"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources " + res + " /Contents 5 0 R >>",
			"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
			testutil.Stream("", "/X1 Do"),
		}
		for i := 1; i <= levels; i++ {
			content := "BT /F1 12 Tf 72 700 Td (A) Tj ET"
			if i < levels {
				content += strings.Repeat(fmt.Sprintf(" /X%d Do", i+1), 10)
			}
			objects = append(objects, testutil.Stream("/Type /XObject /Subtype /Form /BBox [0 0 612 792] /Resources "+res, content))
		}
		return objects
	}

	tests := []struct {
		name    string
		objects []string
		check   func(t *testing.T, doc *Document)
	}{
		{
			name: "page tree cycle",
			objects: []string{
				"<< /Type /Catalog /Pages 2 0 R >>",
				"<< /Type /Pages /Kids [2 0 R] /Count 1 >>",
			},
			check: func(t *testing.T, doc *Document) {
				if n := doc.PageCount(); n != 0 {
					t.Errorf("PageCount = %d, want 0", n)
				}
				if _, err := doc.ExtractTextFromPage(1); err == nil {
					t.Error("ExtractTextFromPage on a document without pages: want error")
				}
			},
		},
		{
			name: "inflated /Count",
			objects: []string{
				"<< /Type /Catalog /Pages 2 0 R >>",
				"<< /Type /Pages /Kids [3 0 R] /Count 2000000000 >>",
				"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] >>",
			},
			check: func(t *testing.T, doc *Document) {
				if n := doc.PageCount(); n != 1 {
					t.Errorf("PageCount = %d, want 1", n)
				}
				if _, err := doc.GetImagesWithError(); err != nil {
					t.Errorf("GetImagesWithError: %v", err)
				}
			},
		},
		{
			name: "form field cycle",
			objects: []string{
				"<< /Type /Catalog /Pages 2 0 R /AcroForm << /Fields [4 0 R] >> >>",
				"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
				"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] >>",
				"<< /T (f) /FT /Tx /Kids [4 0 R] >>",
			},
			check: func(t *testing.T, doc *Document) {
				if _, err := doc.GetFormFields(); err != nil {
					t.Errorf("GetFormFields: %v", err)
				}
			},
		},
		{
			// Spec-conformant, not hostile: kids point back to their parent.
			name: "radio group read twice",
			objects: []string{
				"<< /Type /Catalog /Pages 2 0 R /AcroForm << /Fields [4 0 R] >> >>",
				"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
				"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Annots [5 0 R 6 0 R] >>",
				"<< /FT /Btn /Ff 49152 /T (choice) /Kids [5 0 R 6 0 R] >>",
				"<< /Type /Annot /Subtype /Widget /Parent 4 0 R /P 3 0 R /Rect [50 700 70 720] /AS /Off >>",
				"<< /Type /Annot /Subtype /Widget /Parent 4 0 R /P 3 0 R /Rect [50 670 70 690] /AS /Off >>",
			},
			check: func(t *testing.T, doc *Document) {
				for i := 0; i < 2; i++ {
					if _, err := doc.GetFormFields(); err != nil {
						t.Errorf("GetFormFields call %d: %v", i+1, err)
					}
				}
			},
		},
		{
			name: "deeply nested operand inside a Form XObject",
			objects: []string{
				"<< /Type /Catalog /Pages 2 0 R >>",
				"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
				"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /XObject << /X 5 0 R >> >> /Contents 4 0 R >>",
				testutil.Stream("", "/X Do"),
				testutil.Stream("/Type /XObject /Subtype /Form /BBox [0 0 612 792]", strings.Repeat("[", 100)+strings.Repeat("]", 100)+" TJ"),
			},
			check: func(t *testing.T, doc *Document) {
				_, err := doc.ExtractTextFromPage(1)
				if !errors.Is(err, ErrResourceLimitExceeded) {
					t.Errorf("ExtractTextFromPage error = %v, want ErrResourceLimitExceeded", err)
				}
			},
		},
		{
			// A Form whose decoded content crosses one stream's decode limit
			// must fail the page with the public resource sentinel instead of
			// being dropped from the extraction silently.
			name: "Form XObject content past the decode limit",
			objects: []string{
				"<< /Type /Catalog /Pages 2 0 R >>",
				"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
				"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /XObject << /X 5 0 R >> >> /Contents 4 0 R >>",
				testutil.Stream("", "/X Do"),
				testutil.Stream("/Type /XObject /Subtype /Form /BBox [0 0 612 792] /Filter /FlateDecode", flatePastDecodeLimit(t)),
			},
			check: func(t *testing.T, doc *Document) {
				_, err := doc.ExtractTextFromPage(1)
				if !errors.Is(err, ErrResourceLimitExceeded) {
					t.Errorf("ExtractTextFromPage error = %v, want ErrResourceLimitExceeded", err)
				}
				if !errors.Is(err, parser.ErrStreamDecodeLimit) {
					t.Errorf("ExtractTextFromPage error = %v, want the stream decode limit", err)
				}
			},
		},
		{
			name: "deeply nested content stream operand",
			objects: []string{
				"<< /Type /Catalog /Pages 2 0 R >>",
				"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
				"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R >>",
				testutil.Stream("", strings.Repeat("[", 100_000)+strings.Repeat("]", 100_000)+" TJ"),
			},
			check: func(t *testing.T, doc *Document) {
				_, err := doc.ExtractTextFromPage(1)
				if !errors.Is(err, ErrResourceLimitExceeded) {
					t.Errorf("ExtractTextFromPage error = %v, want ErrResourceLimitExceeded", err)
				}
			},
		},
		{
			// The CMap is "begincmap (" and a backslash, hex-encoded so that
			// the decoded data has no spare capacity after the backslash.
			name: "ToUnicode CMap ends inside a string escape",
			objects: []string{
				"<< /Type /Catalog /Pages 2 0 R >>",
				"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
				"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 5 0 R >> >> /Contents 4 0 R >>",
				testutil.Stream("", "BT /F1 12 Tf 72 700 Td (A) Tj ET"),
				"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /ToUnicode 6 0 R >>",
				testutil.Stream("/Filter /ASCIIHexDecode", "626567696e636d617020285c>"),
			},
			check: func(t *testing.T, doc *Document) {
				if _, err := doc.ExtractTextFromPage(1); err != nil {
					t.Errorf("ExtractTextFromPage: %v", err)
				}
			},
		},
		{
			// Spec-conformant, not hostile: the parts of a /Contents array are
			// read as one stream, and an array may name a stream twice. The
			// page content is held to one stream's decode limit as a whole.
			name: "content array names one stream twice",
			objects: []string{
				"<< /Type /Catalog /Pages 2 0 R >>",
				"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
				"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 5 0 R >> >> /Contents [4 0 R 4 0 R] >>",
				testutil.Stream("", "BT /F1 12 Tf 72 700 Td (Twice) Tj ET"),
				"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
			},
			check: func(t *testing.T, doc *Document) {
				text, err := doc.ExtractTextFromPage(1)
				if err != nil {
					t.Fatalf("ExtractTextFromPage: %v", err)
				}
				if n := strings.Count(text, "Twice"); n != 2 {
					t.Errorf("ExtractTextFromPage = %q, want the text twice", text)
				}
				if _, err := doc.ExtractTablesWithOptions(DefaultExtractionOptions()); err != nil {
					t.Errorf("ExtractTablesWithOptions: %v", err)
				}
			},
		},
		{
			// Every line maps all 65,536 codes. Writing every code of every
			// line took 2 to 7 ms a line, so this page took over six minutes.
			name: "ToUnicode CMap repeats a full-width bfrange",
			objects: []string{
				"<< /Type /Catalog /Pages 2 0 R >>",
				"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
				"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 5 0 R >> >> /Contents 4 0 R >>",
				testutil.Stream("", "BT /F1 12 Tf 72 700 Td (A) Tj ET"),
				"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /ToUnicode 6 0 R >>",
				testutil.Stream("", "begincmap\n200000 beginbfrange\n"+
					strings.Repeat("<0000> <FFFF> <0020>\n", 200_000)+
					"<41> <41> <005A>\nendbfrange\nendcmap"),
			},
			check: func(t *testing.T, doc *Document) {
				text, err := doc.ExtractTextFromPage(1)
				if err != nil {
					t.Fatalf("ExtractTextFromPage: %v", err)
				}
				if !strings.Contains(text, "Z") {
					t.Errorf("ExtractTextFromPage = %q, want the ToUnicode mapping A -> Z", text)
				}
			},
		},
		{
			// A long current path followed by more q operators than the
			// graphics state stack holds: q must not copy the path into each
			// saved state, and extra q operators must not fail the page.
			name: "long path followed by unbalanced q operators",
			objects: []string{
				"<< /Type /Catalog /Pages 2 0 R >>",
				"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
				"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R >>",
				testutil.Stream("", "1 1 m\n"+strings.Repeat("2 2 l\n", 500)+strings.Repeat("q\n", 5000)),
			},
			check: func(t *testing.T, doc *Document) {
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				_, err := doc.ExtractTablesWithOptions(DefaultExtractionOptions())
				runtime.ReadMemStats(&after)
				if err != nil {
					t.Errorf("ExtractTablesWithOptions: %v", err)
				}
				// Copying the path on every q allocates about 40 MB here.
				if delta := after.TotalAlloc - before.TotalAlloc; delta > 16<<20 {
					t.Errorf("ExtractTablesWithOptions allocated %d bytes", delta)
				}
			},
		},
		{
			// 1,001 horizontal and 1,001 vertical lines cross a million times
			// in 87 KB. Comparing every intersection with every other one was
			// still running after two minutes; table detection now stops at
			// the intersection limit.
			name:    "ruling lines that cross a million times",
			objects: ruledGridPage(1000),
			check: func(t *testing.T, doc *Document) {
				for _, method := range []ExtractionMethod{MethodLattice, MethodAuto} {
					opts := DefaultExtractionOptions()
					opts.Method = method
					if _, err := doc.ExtractTablesWithOptions(opts); !errors.Is(err, ErrResourceLimitExceeded) {
						t.Errorf("ExtractTablesWithOptions(%v) error = %v, want ErrResourceLimitExceeded", method, err)
					}
				}
				if _, err := doc.ExtractTextFromPage(1); err != nil {
					t.Errorf("ExtractTextFromPage: %v", err)
				}
			},
		},
		{
			// A ruled table of 200 x 200 cells is within the limits.
			name:    "ruled table of 40,000 cells",
			objects: ruledGridPage(200),
			check: func(t *testing.T, doc *Document) {
				opts := DefaultExtractionOptions()
				opts.Method = MethodLattice
				tables, err := doc.ExtractTablesWithOptions(opts)
				if err != nil {
					t.Fatalf("ExtractTablesWithOptions: %v", err)
				}
				if len(tables) != 1 || tables[0].RowCount() != 200 || tables[0].ColumnCount() != 200 {
					t.Fatalf("tables = %d, want one table of 200 x 200 cells", len(tables))
				}
			},
		},
		{
			// The image dictionary says 16 x 16, the JPEG's own header 12,000 x
			// 12,000: decoding allocated the image the header claims, 206 MB
			// here and gigabytes for a header of 65,535 x 65,535.
			name: "JPEG whose header claims a huge image",
			objects: []string{
				"<< /Type /Catalog /Pages 2 0 R >>",
				"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
				"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /XObject << /Im1 4 0 R >> >> /Contents 5 0 R >>",
				testutil.Stream("/Type /XObject /Subtype /Image /Width 16 /Height 16 /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode",
					string(jpegWithHeaderSize(t, 12000, 12000))),
				testutil.Stream("", "q 16 0 0 16 0 0 cm /Im1 Do Q"),
			},
			check: func(t *testing.T, doc *Document) {
				images, err := doc.GetImagesWithError()
				if err != nil || len(images) != 1 {
					t.Fatalf("GetImagesWithError = %d images, %v; want one image", len(images), err)
				}
				if _, err := images[0].ToGoImage(); !errors.Is(err, ErrResourceLimitExceeded) {
					t.Errorf("ToGoImage error = %v, want ErrResourceLimitExceeded", err)
				}
				if err := images[0].SaveToFile(t.TempDir() + "/image.png"); !errors.Is(err, ErrResourceLimitExceeded) {
					t.Errorf("SaveToFile error = %v, want ErrResourceLimitExceeded", err)
				}
			},
		},
		{
			name:    "exponential Form XObject graph",
			objects: formBomb(),
			check: func(t *testing.T, doc *Document) {
				_, err := doc.ExtractTextFromPage(1)
				if !errors.Is(err, ErrResourceLimitExceeded) {
					t.Errorf("ExtractTextFromPage error = %v, want ErrResourceLimitExceeded", err)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc, err := OpenFromBytes(testutil.BuildPDF(tt.objects...))
			if err != nil {
				t.Fatalf("OpenFromBytes: %v", err)
			}
			defer doc.Close()

			done := make(chan struct{})
			go func() {
				defer close(done)
				tt.check(t, doc)
			}()
			select {
			case <-done:
			case <-time.After(hostileCheckWait):
				t.Fatalf("check still running after %v - that is a hang, not slowness", hostileCheckWait)
			}
		})
	}
}

// flatePastDecodeLimit returns a Flate-compressed payload that decodes to one
// byte past the default stream decode limit.
func flatePastDecodeLimit(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	w, err := zlib.NewWriterLevel(&buf, zlib.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	chunk := make([]byte, 1<<20)
	limit := parser.DefaultStreamDecodeOptions().MaxDecodedBytes + 1
	for written := int64(0); written < limit; {
		n := int64(len(chunk))
		if limit-written < n {
			n = limit - written
		}
		if _, err := w.Write(chunk[:n]); err != nil {
			t.Fatal(err)
		}
		written += n
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// jpegWithHeaderSize encodes a 16 x 16 JPEG and rewrites the size in its frame
// header to width x height.
func jpegWithHeaderSize(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 16, 16)), nil); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	sof := bytes.Index(data, []byte{0xFF, 0xC0})
	if sof < 0 {
		t.Fatal("no baseline frame header")
	}
	// Marker, length (2), precision (1), height (2), width (2).
	data[sof+5], data[sof+6] = byte(height>>8), byte(height)
	data[sof+7], data[sof+8] = byte(width>>8), byte(width)
	return data
}

// ruledGridPage returns the objects of a one-page PDF ruled into n x n cells
// of 4 points by n+1 horizontal and n+1 vertical lines, with a word of text in
// the first cell.
func ruledGridPage(n int) []string {
	var content strings.Builder
	size := n * 4
	for i := 0; i <= n; i++ {
		p := i * 4
		fmt.Fprintf(&content, "0 %d m %d %d l S\n%d 0 m %d %d l S\n", p, size, p, p, p, size)
	}
	content.WriteString("BT /F1 2 Tf 0.5 1 Td (A) Tj ET\n")
	return []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %d %d] /Resources << /Font << /F1 5 0 R >> >> /Contents 4 0 R >>", size, size),
		testutil.Stream("", content.String()),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
}

// xrefStreamPDF assembles a PDF whose only cross-reference section is an XRef
// stream (object 3) with the given dictionary entries and data. Object 1 is
// the catalog and object 2 an empty page tree.
func xrefStreamPDF(dict string, data []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.5\n")
	buf.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	buf.WriteString("2 0 obj\n<< /Type /Pages /Kids [] /Count 0 >>\nendobj\n")
	xref := buf.Len()
	fmt.Fprintf(&buf, "3 0 obj\n<< /Type /XRef /Root 1 0 R %s /Length %d >>\nstream\n", dict, len(data))
	buf.Write(data)
	fmt.Fprintf(&buf, "\nendstream\nendobj\nstartxref\n%d\n%%%%EOF\n", xref)
	return buf.Bytes()
}

// objectStreamPDF assembles a PDF whose catalog (object 1) is the first object
// of an object stream (object 3) with the given /N, /First and data. Object 2
// is an empty page tree and object 4 the XRef stream.
func objectStreamPDF(n, first int, data string) []byte {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.5\n")
	offsets := []int{0, 0, buf.Len()}
	buf.WriteString("2 0 obj\n<< /Type /Pages /Kids [] /Count 0 >>\nendobj\n")
	offsets = append(offsets, buf.Len())
	fmt.Fprintf(&buf, "3 0 obj\n<< /Type /ObjStm /N %d /First %d /Length %d >>\nstream\n%s\nendstream\nendobj\n",
		n, first, len(data), data)
	offsets = append(offsets, buf.Len())
	// /W [1 4 2]: object 1 is entry 0 of object stream 3, objects 2 to 4 are
	// at the offsets recorded above.
	var entries bytes.Buffer
	entries.Write([]byte{0, 0, 0, 0, 0, 0xff, 0xff})
	entries.Write([]byte{2, 0, 0, 0, 3, 0, 0})
	for _, offset := range offsets[2:] {
		entries.Write([]byte{1, byte(offset >> 24), byte(offset >> 16), byte(offset >> 8), byte(offset), 0, 0})
	}
	fmt.Fprintf(&buf, "4 0 obj\n<< /Type /XRef /Size 5 /W [1 4 2] /Root 1 0 R /Length %d >>\nstream\n", entries.Len())
	buf.Write(entries.Bytes())
	fmt.Fprintf(&buf, "\nendstream\nendobj\nstartxref\n%d\n%%%%EOF\n", offsets[4])
	return buf.Bytes()
}

// xrefChainPDF assembles a PDF whose newest XRef stream lists the catalog (1),
// an empty page tree (2) and itself (3) and links through /Prev to one older
// XRef stream per entry of older, newest first. Each older stream has the
// given /W and /Index entries and one byte of data.
func xrefChainPDF(older ...string) []byte {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.5\n")
	offsets := []int{0, buf.Len()}
	buf.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	offsets = append(offsets, buf.Len())
	buf.WriteString("2 0 obj\n<< /Type /Pages /Kids [] /Count 0 >>\nendobj\n")
	prev := ""
	for i := len(older) - 1; i >= 0; i-- {
		offset := buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n<< /Type /XRef /Size 4 %s %s /Length 1 >>\nstream\n\x00\nendstream\nendobj\n",
			10+i, older[i], prev)
		prev = fmt.Sprintf("/Prev %d", offset)
	}
	offsets = append(offsets, buf.Len())
	// /W [1 4 2]: object 0 is free, objects 1 to 3 are at the offsets above.
	var entries bytes.Buffer
	entries.Write([]byte{0, 0, 0, 0, 0, 0xff, 0xff})
	for _, offset := range offsets[1:] {
		entries.Write([]byte{1, byte(offset >> 24), byte(offset >> 16), byte(offset >> 8), byte(offset), 0, 0})
	}
	fmt.Fprintf(&buf, "3 0 obj\n<< /Type /XRef /Size 4 /W [1 4 2] /Root 1 0 R %s /Length %d >>\nstream\n", prev, entries.Len())
	buf.Write(entries.Bytes())
	fmt.Fprintf(&buf, "\nendstream\nendobj\nstartxref\n%d\n%%%%EOF\n", offsets[3])
	return buf.Bytes()
}

// objectStreamChainPDF assembles a PDF with n object streams (objects 1 to n)
// that need each other to decode: the /Filter of stream k is object n+k, a
// null stored in stream k+1. Stream 1 holds the catalog (object 2n), so
// resolving the catalog decodes the whole chain. Object 2n+1 is an empty page
// tree and 2n+2 the XRef stream.
func objectStreamChainPDF(n int) []byte {
	catalog, pages, xrefObject := 2*n, 2*n+1, 2*n+2
	offsets := make([]int, 2*n+3)
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.5\n")
	for k := 1; k <= n; k++ {
		header := fmt.Sprintf("%d 0 ", n+k-1)
		body := "null"
		if k == 1 {
			header = fmt.Sprintf("%d 0 ", catalog)
			body = fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R >>", pages)
		}
		filter := ""
		if k < n {
			filter = fmt.Sprintf(" /Filter %d 0 R", n+k)
		}
		offsets[k] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n<< /Type /ObjStm /N 1 /First %d%s /Length %d >>\nstream\n%s%s\nendstream\nendobj\n",
			k, len(header), filter, len(header)+len(body), header, body)
	}
	offsets[pages] = buf.Len()
	fmt.Fprintf(&buf, "%d 0 obj\n<< /Type /Pages /Kids [] /Count 0 >>\nendobj\n", pages)
	offsets[xrefObject] = buf.Len()

	// /W [1 4 2]: object 0 is free, the streams, the page tree and the XRef
	// stream are at the offsets recorded above, and object n+k-1 (k >= 2) and
	// the catalog are entry 0 of streams k and 1.
	var entries bytes.Buffer
	entry := func(kind byte, field2, field3 int) {
		entries.Write([]byte{kind, byte(field2 >> 24), byte(field2 >> 16), byte(field2 >> 8), byte(field2),
			byte(field3 >> 8), byte(field3)})
	}
	entry(0, 0, 0xffff)
	for object := 1; object < len(offsets); object++ {
		switch {
		case object > n && object < catalog:
			entry(2, object-n+1, 0)
		case object == catalog:
			entry(2, 1, 0)
		default:
			entry(1, offsets[object], 0)
		}
	}
	fmt.Fprintf(&buf, "%d 0 obj\n<< /Type /XRef /Size %d /W [1 4 2] /Root %d 0 R /Length %d >>\nstream\n",
		xrefObject, len(offsets), catalog, entries.Len())
	buf.Write(entries.Bytes())
	fmt.Fprintf(&buf, "\nendstream\nendobj\nstartxref\n%d\n%%%%EOF\n", offsets[xrefObject])
	return buf.Bytes()
}

// formFilterChainPDF assembles a PDF whose page invokes Form XObject 5, whose
// /Filter is object 6+n: the first of n object streams (objects 6 to 5+n) that
// need each other to decode. The /Filter of stream i is the object held by
// stream i+1, so resolving the Form's /Filter decodes the chain up to n nested
// object streams. Object 6+2n is the XRef stream.
func formFilterChainPDF(n int) []byte {
	catalog, pages, page, content, form := 1, 2, 3, 4, 5
	firstStream := 6
	firstStored := 6 + n
	xrefObject := 6 + 2*n
	offsets := make([]int, xrefObject+1)
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.5\n")
	offsets[catalog] = buf.Len()
	buf.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	offsets[pages] = buf.Len()
	buf.WriteString("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	offsets[page] = buf.Len()
	buf.WriteString("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /XObject << /X 5 0 R >> >> /Contents 4 0 R >>\nendobj\n")
	const pageContent = "/X Do"
	offsets[content] = buf.Len()
	fmt.Fprintf(&buf, "4 0 obj\n<< /Length %d >>\nstream\n%s\nendstream\nendobj\n", len(pageContent), pageContent)
	const formContent = "BT ET"
	offsets[form] = buf.Len()
	fmt.Fprintf(&buf, "5 0 obj\n<< /Type /XObject /Subtype /Form /BBox [0 0 612 792] /Filter %d 0 R /Length %d >>\nstream\n%s\nendstream\nendobj\n",
		firstStored, len(formContent), formContent)
	for i := 0; i < n; i++ {
		objectNumber := firstStored + i
		header := fmt.Sprintf("%d 0 ", objectNumber)
		body := "null"
		if i == 0 {
			body = "/FlateDecode"
		}
		filter := ""
		if i < n-1 {
			filter = fmt.Sprintf(" /Filter %d 0 R", objectNumber+1)
		}
		offsets[firstStream+i] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n<< /Type /ObjStm /N 1 /First %d%s /Length %d >>\nstream\n%s%s\nendstream\nendobj\n",
			firstStream+i, len(header), filter, len(header)+len(body), header, body)
	}
	offsets[xrefObject] = buf.Len()
	// /W [1 4 2]: type, an absolute offset or the containing object stream
	// number, and the object's index inside that stream.
	var entries bytes.Buffer
	entry := func(kind byte, field2, field3 int) {
		entries.Write([]byte{kind, byte(field2 >> 24), byte(field2 >> 16), byte(field2 >> 8), byte(field2),
			byte(field3 >> 8), byte(field3)})
	}
	entry(0, 0, 0xffff)
	for object := 1; object <= xrefObject; object++ {
		if object >= firstStored && object < xrefObject {
			entry(2, firstStream+(object-firstStored), 0)
		} else {
			entry(1, offsets[object], 0)
		}
	}
	fmt.Fprintf(&buf, "%d 0 obj\n<< /Type /XRef /Size %d /W [1 4 2] /Root %d 0 R /Length %d >>\nstream\n",
		xrefObject, xrefObject+1, catalog, entries.Len())
	buf.Write(entries.Bytes())
	fmt.Fprintf(&buf, "\nendstream\nendobj\nstartxref\n%d\n%%%%EOF\n", offsets[xrefObject])
	return buf.Bytes()
}

// TestFormFilterObjectStreamChainFailsExtraction checks that a Form XObject
// whose /Filter resolves through more nested object streams than the decode
// depth limit allows (17 streams, one more than the 16-stream bound) fails the
// page with ErrResourceLimitExceeded instead of silently losing the Form.
func TestFormFilterObjectStreamChainFailsExtraction(t *testing.T) {
	doc, err := OpenFromBytes(formFilterChainPDF(17))
	if err != nil {
		t.Fatalf("OpenFromBytes: %v", err)
	}
	defer doc.Close()
	if _, err := doc.ExtractTextFromPage(1); !errors.Is(err, ErrResourceLimitExceeded) {
		t.Errorf("ExtractTextFromPage error = %v, want ErrResourceLimitExceeded", err)
	}
}

// TestObjectStreamChainWithinLimitOpens checks that a short chain of object
// streams that need each other to decode still opens.
func TestObjectStreamChainWithinLimitOpens(t *testing.T) {
	doc, err := OpenFromBytes(objectStreamChainPDF(3))
	if err != nil {
		t.Fatal(err)
	}
	defer doc.Close()
	if got := doc.PageCount(); got != 0 {
		t.Fatalf("PageCount() = %d, want 0", got)
	}
}

// TestHostileDocumentsRejectedOnOpen covers malformed files that previously
// crashed the process while being opened. OpenFromBytes must return an error.
func TestHostileDocumentsRejectedOnOpen(t *testing.T) {
	tests := []struct {
		name    string
		pdf     []byte
		wantErr error // nil accepts any error
	}{
		{
			name: "XRef stream /W entry is a name",
			pdf:  xrefStreamPDF("/Size 4 /W [1 /W 1]", make([]byte, 8)),
		},
		{
			name: "XRef stream /Index asks for a billion entries",
			pdf:  xrefStreamPDF("/Size 4 /W [0 0 0] /Index [0 2147483647]", []byte{0}),
		},
		{
			name: "deeply nested catalog entry",
			pdf: testutil.BuildPDF(
				"<< /Type /Catalog /Pages 2 0 R /Nested "+strings.Repeat("[", 100_000)+strings.Repeat("]", 100_000)+" >>",
				"<< /Type /Pages /Kids [] /Count 0 >>",
			),
			wantErr: ErrResourceLimitExceeded,
		},
		{
			name:    "object stream /N far larger than its header",
			pdf:     objectStreamPDF(2_000_000, 4, "1 0 << /Type /Catalog /Pages 2 0 R >>"),
			wantErr: ErrResourceLimitExceeded,
		},
		{
			// Each section declares 800,000 entries that take no stream data
			// (zero-width fields); together they exceed the document's budget.
			name: "XRef streams in a /Prev chain declare too many entries",
			pdf: xrefChainPDF(
				"/W [0 0 0] /Index [1000 800000]",
				"/W [0 0 0] /Index [801000 800000]",
				"/W [0 0 0] /Index [1601000 800000]",
			),
			wantErr: ErrResourceLimitExceeded,
		},
		{
			name: "object stream offsets decrease",
			pdf:  objectStreamPDF(2, 8, "1 5 9 0 null << /Type /Catalog /Pages 2 0 R >>"),
		},
		{
			// Each stream needs the next one to decode. The work grew with the
			// square of the chain length: 30,000 streams in 3.6 MB took 13 GiB.
			name:    "chain of object streams that need each other to decode",
			pdf:     objectStreamChainPDF(1_000),
			wantErr: ErrResourceLimitExceeded,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc, err := OpenFromBytes(tt.pdf)
			if err == nil {
				doc.Close()
				t.Fatal("OpenFromBytes succeeded, want error")
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Fatalf("OpenFromBytes error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}
