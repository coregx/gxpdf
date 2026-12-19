package extractor

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/coregx/gxpdf/internal/parser"
	"github.com/coregx/gxpdf/internal/testutil"
)

// formPage builds a one-page PDF whose page content is pageContent and whose
// resources (shared by the page and every Form) define /F1 and the given Forms.
// forms maps a resource name (e.g. "X1") to its content stream.
func formPage(t testing.TB, pageContent string, forms map[string]string, order []string) *parser.Reader {
	t.Helper()
	// Objects: 1 catalog, 2 pages, 3 page, 4 font, 5 page content, 6.. forms.
	var xobjects strings.Builder
	for i, name := range order {
		fmt.Fprintf(&xobjects, "/%s %d 0 R ", name, 6+i)
	}
	resources := fmt.Sprintf("<< /Font << /F1 4 0 R >> /XObject << %s>> >>", xobjects.String())
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources " + resources + " /Contents 5 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		testutil.Stream("", pageContent),
	}
	for _, name := range order {
		objects = append(objects, testutil.Stream("/Type /XObject /Subtype /Form /BBox [0 0 612 792] /Resources "+resources, forms[name]))
	}
	r, err := parser.OpenPDFFromBytes(testutil.BuildPDF(objects...))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

// extractionWait bounds how long a test waits for extraction before calling it
// a hang. It is a hang guard, not a performance assertion: the work these tests
// do is deterministic (maxFormInvocationsPerPage bounds it), while shared CI
// runners differ in speed by an order of magnitude - the invocation budget test
// takes about a second under -race on a workstation and took more than ten
// seconds on a loaded macOS runner, which is how a 10 s leash became a flake.
// go test's own timeout is ten minutes; this one only has to be faster.
const extractionWait = 2 * time.Minute

func extractWithin(t *testing.T, r *parser.Reader) ([]*TextElement, error) {
	t.Helper()
	return extractorWithin(t, NewTextExtractor(r))
}

// extractorWithin runs extractor on page 0 and fails the test if it does not
// finish within extractionWait. Tests use it to inspect the extractor afterwards.
func extractorWithin(t *testing.T, extractor *TextExtractor) ([]*TextElement, error) {
	t.Helper()
	type result struct {
		elements []*TextElement
		err      error
	}
	done := make(chan result, 1)
	start := time.Now()
	go func() {
		elements, err := extractor.ExtractFromPage(0)
		done <- result{elements, err}
	}()
	select {
	case res := <-done:
		return res.elements, res.err
	case <-time.After(extractionWait):
		t.Fatalf("extraction still running after %v - that is a hang, not slowness", time.Since(start))
		return nil, nil
	}
}

func joinedText(elements []*TextElement) string {
	var sb strings.Builder
	for _, e := range elements {
		sb.WriteString(e.Text)
	}
	return sb.String()
}

// TestFormXObject_CyclesAreNotReentered covers Form graphs that re-enter a Form
// already executing. With a depth limit alone, a 1 KB file whose Form invokes
// itself six times expands to 6^8 ≈ 1.7 million invocations.
func TestFormXObject_CyclesAreNotReentered(t *testing.T) {
	tests := []struct {
		name  string
		forms map[string]string
		order []string
		want  string
	}{
		{
			name:  "self-invocation with fan-out",
			forms: map[string]string{"X": "BT /F1 12 Tf 72 700 Td (A) Tj ET" + strings.Repeat(" /X Do", 10)},
			order: []string{"X"},
			want:  "A",
		},
		{
			name: "two Forms invoking each other",
			forms: map[string]string{
				"X": "BT /F1 12 Tf 72 700 Td (A) Tj ET /Y Do /Y Do",
				"Y": "BT /F1 12 Tf 72 680 Td (B) Tj ET /X Do /X Do",
			},
			order: []string{"X", "Y"},
			want:  "ABB",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := formPage(t, "/X Do", tt.forms, tt.order)
			elements, err := extractWithin(t, r)
			if err != nil {
				t.Fatalf("ExtractFromPage: %v", err)
			}
			if got := joinedText(elements); got != tt.want {
				t.Errorf("text = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestFormXObject_InvocationBudget covers an acyclic Form graph that expands
// exponentially: each of eight levels invokes the next one ten times.
func TestFormXObject_InvocationBudget(t *testing.T) {
	const levels = maxXObjectDepth
	forms := make(map[string]string, levels)
	order := make([]string, 0, levels)
	for i := 1; i <= levels; i++ {
		name := fmt.Sprintf("X%d", i)
		content := "BT /F1 12 Tf 72 700 Td (A) Tj ET"
		if i < levels {
			content += strings.Repeat(fmt.Sprintf(" /X%d Do", i+1), 10)
		}
		forms[name] = content
		order = append(order, name)
	}
	r := formPage(t, "/X1 Do", forms, order)

	_, err := extractWithin(t, r)
	if !errors.Is(err, ErrResourceLimitExceeded) {
		t.Fatalf("ExtractFromPage error = %v, want ErrResourceLimitExceeded", err)
	}
}

// TestFormXObject_RepeatedInvocationsUseCachedContent verifies that a Form
// invoked several times produces its content each time (the parsed-content
// cache must not change results).
func TestFormXObject_RepeatedInvocationsUseCachedContent(t *testing.T) {
	r := formPage(t, "/X Do /X Do /X Do",
		map[string]string{"X": "BT /F1 12 Tf 72 700 Td (A) Tj ET"}, []string{"X"})
	extractor := NewTextExtractor(r)
	elements, err := extractorWithin(t, extractor)
	if err != nil {
		t.Fatalf("ExtractFromPage: %v", err)
	}
	if got := strings.Count(joinedText(elements), "A"); got != 3 {
		t.Errorf("Form content emitted %d times, want 3", got)
	}
	if extractor.fontCacheLoads != 1 {
		t.Errorf("font loads = %d, want 1 for the shared resolved font", extractor.fontCacheLoads)
	}
	if len(extractor.fontCache) != 1 {
		t.Errorf("font cache entries = %d, want 1", len(extractor.fontCache))
	}
}

// TestFormXObject_OperatorBudget covers the operators run inside Forms. The
// Form below runs five operators (BT, Tf, Td, Tj, ET), so the page runs
// fifteen; the page's own operators do not count.
func TestFormXObject_OperatorBudget(t *testing.T) {
	forms := map[string]string{"X": "BT /F1 12 Tf 72 700 Td (A) Tj ET"}
	tests := []struct {
		name    string
		page    string
		limit   int
		want    string
		wantErr bool
	}{
		{name: "default limit", page: "/X Do /X Do /X Do", want: "AAA"},
		{name: "operators fill the limit", page: "/X Do /X Do /X Do", limit: 15, want: "AAA"},
		{name: "one operator over the limit", page: "/X Do /X Do /X Do", limit: 14, wantErr: true},
		{
			name:  "page operators do not count",
			page:  strings.Repeat("q Q ", 10) + "/X Do",
			limit: 5,
			want:  "A",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			extractor := NewTextExtractor(formPage(t, tt.page, forms, []string{"X"}))
			extractor.formOperatorLimit = tt.limit
			// The count is per page: a second extraction starts from zero.
			for range 2 {
				elements, err := extractorWithin(t, extractor)
				if tt.wantErr {
					if !errors.Is(err, ErrResourceLimitExceeded) {
						t.Fatalf("ExtractFromPage error = %v, want ErrResourceLimitExceeded", err)
					}
					continue
				}
				if err != nil {
					t.Fatalf("ExtractFromPage: %v", err)
				}
				if got := joinedText(elements); got != tt.want {
					t.Fatalf("text = %q, want %q", got, tt.want)
				}
			}
		})
	}
}

// TestTextElementBudget covers the text runs of a page, from its own content
// and from its Forms.
func TestTextElementBudget(t *testing.T) {
	forms := map[string]string{"X": "BT /F1 12 Tf 72 700 Td (A) Tj ET"}
	threeRuns := "BT /F1 12 Tf 72 700 Td (A) Tj 72 0 Td (B) Tj 72 0 Td (C) Tj ET"
	tests := []struct {
		name    string
		page    string
		limit   int
		want    string
		wantErr bool
	}{
		{name: "default limit", page: threeRuns, want: "ABC"},
		{name: "runs fill the limit", page: threeRuns, limit: 3, want: "ABC"},
		{name: "one run over the limit", page: threeRuns, limit: 2, wantErr: true},
		{name: "Form runs fill the limit", page: "/X Do /X Do", limit: 2, want: "AA"},
		{name: "Form runs one over the limit", page: "/X Do /X Do", limit: 1, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			extractor := NewTextExtractor(formPage(t, tt.page, forms, []string{"X"}))
			extractor.textElementLimit = tt.limit
			for range 2 {
				elements, err := extractorWithin(t, extractor)
				if tt.wantErr {
					if !errors.Is(err, ErrResourceLimitExceeded) {
						t.Fatalf("ExtractFromPage error = %v, want ErrResourceLimitExceeded", err)
					}
					continue
				}
				if err != nil {
					t.Fatalf("ExtractFromPage: %v", err)
				}
				var texts []string
				for _, element := range elements {
					texts = append(texts, element.Text)
				}
				if got := strings.Join(texts, ""); got != tt.want {
					t.Fatalf("text = %q, want %q", got, tt.want)
				}
			}
		})
	}
}
