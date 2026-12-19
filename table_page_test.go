package gxpdf

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/coregx/gxpdf/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestTablePageOrderAndErrors(t *testing.T) {
	pageStream := func(label string) string {
		return testutil.Stream("", "BT /F1 12 Tf 72 700 Td ("+label+") Tj 100 0 Td (Sales) Tj -100 -20 Td (Total) Tj 100 0 Td (12000) Tj ET")
	}
	doc, err := OpenFromBytes(testutil.BuildPDF(
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R 4 0 R 5 0 R] /Count 3 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 9 0 R >> >> /Contents 6 0 R >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 7 0 R >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 9 0 R >> >> /Contents 8 0 R >>",
		pageStream("First"),
		testutil.Stream("", "BT /F1 12 Tf (broken"),
		pageStream("Third"),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	))
	require.NoError(t, err)
	defer func() { require.NoError(t, doc.Close()) }()
	for _, method := range []ExtractionMethod{MethodAuto, MethodLattice, MethodHybrid, MethodStream} {
		t.Run(method.String(), func(t *testing.T) {
			opts := DefaultExtractionOptions().WithMethod(method)
			const cause = "failed to parse content stream: unterminated string at 1:13"
			partial, err := doc.ExtractTablesWithOptions(opts.WithPages(0, 1))
			require.EqualError(t, err, "gxpdf: failed to extract text from page 1: "+cause)
			require.Nil(t, partial)
			bad, err := doc.Page(1).ExtractTablesWithOptions(opts)
			require.EqualError(t, err, cause)
			require.Nil(t, bad)
			pages := []int{2, 0, 2}
			want := []string{"Third", "First", "Third"}
			tables, err := doc.ExtractTablesWithOptions(opts.WithPages(pages...))
			require.NoError(t, err)
			require.Len(t, tables, len(pages))
			for i, page := range pages {
				single, err := doc.Page(page).ExtractTablesWithOptions(opts)
				require.NoError(t, err)
				require.Len(t, single, 1)
				require.Equal(t, page, tables[i].PageNumber())
				require.Equal(t, single[0].Rows(), tables[i].Rows())
				rows := tables[i].Rows()
				require.NotEmpty(t, rows)
				require.NotEmpty(t, rows[0])
				require.Equal(t, want[i], rows[0][0])
			}
		})
	}
}

type tableCancelContext struct {
	context.Context
	cancel   context.CancelFunc
	cancelAt int64
	checks   atomic.Int64
}

func (c *tableCancelContext) Err() error {
	if c.checks.Add(1) == c.cancelAt {
		c.cancel()
	}
	return c.Context.Err()
}

func TestTableGraphicsError(t *testing.T) {
	data := testutil.BuildTransformedTextLatticePDF()
	for _, api := range []string{"Document", "Page"} {
		t.Run(api, func(t *testing.T) {
			run := func(method ExtractionMethod, cancelAt int64) (int64, []*Table, error) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				probe := &tableCancelContext{Context: ctx, cancel: cancel, cancelAt: cancelAt}
				doc, err := OpenFromBytesWithContext(probe, data)
				require.NoError(t, err)
				defer func() { require.NoError(t, doc.Close()) }()
				extract := doc.ExtractTablesWithOptions
				if api == "Page" {
					extract = doc.Page(0).ExtractTablesWithOptions
				}
				tables, err := extract(DefaultExtractionOptions().WithMethod(method).WithPages(0))
				return probe.checks.Load(), tables, err
			}

			// Stream performs the same text pass. Cancel at the first additional
			// check in the graphics pass, independent of the parser's check count.
			checks, _, err := run(MethodStream, 0)
			require.NoError(t, err)
			_, tables, err := run(MethodLattice, checks+1)
			require.ErrorIs(t, err, context.Canceled)
			require.EqualError(t, err, "gxpdf: failed to extract graphics from page 0: context canceled")
			require.Nil(t, tables)
		})
	}
}

// BenchmarkTablePageParsing exercises the same public API in all three modes.
// Stream is the control because it skips graphics extraction.
func BenchmarkTablePageParsing(b *testing.B) {
	data := testutil.BuildTransformedTextLatticePDF()
	for _, method := range []ExtractionMethod{MethodAuto, MethodLattice, MethodStream} {
		b.Run(method.String(), func(b *testing.B) {
			doc, err := OpenFromBytes(data)
			if err != nil {
				b.Fatal(err)
			}
			defer func() {
				if err := doc.Close(); err != nil {
					b.Fatal(err)
				}
			}()
			opts := DefaultExtractionOptions().WithMethod(method)
			b.ReportAllocs()
			for b.Loop() {
				tables, err := doc.ExtractTablesWithOptions(opts)
				if err != nil {
					b.Fatal(err)
				}
				if len(tables) == 0 {
					b.Fatal("expected a table")
				}
			}
		})
	}
}
