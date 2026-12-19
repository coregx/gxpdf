package extractor

import (
	"context"
	"strings"
	"testing"

	"github.com/coregx/gxpdf/internal/parser"
	"github.com/coregx/gxpdf/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestExtractForTablesRootOnly(t *testing.T) {
	reader := formPage(t, "q 1 0 0 1 20 30 cm 10 20 40 60 re S /X Do Q", map[string]string{
		"X": "BT /F1 12 Tf [(A) -120 (B)] TJ ET 1 1 30 40 re S",
	}, []string{"X"})
	wantText, err := NewTextExtractor(reader).ExtractFromPage(0)
	require.NoError(t, err)
	require.NotEmpty(t, wantText)
	wantGraphics, err := NewGraphicsParser(reader).ParseFromPage(0)
	require.NoError(t, err)
	require.Len(t, wantGraphics, 1)
	te := NewTextExtractor(reader)
	for _, include := range []bool{true, false, true} {
		text, graphics, textErr, graphicsErr := te.ExtractForTables(0, include)
		require.NoError(t, textErr)
		require.NoError(t, graphicsErr)
		require.Equal(t, wantText, text)
		if include {
			require.Equal(t, wantGraphics, graphics)
		} else {
			require.Nil(t, graphics)
		}
	}
	te.formOperatorLimit = 1
	text, graphics, textErr, graphicsErr := te.ExtractForTables(0, true)
	require.ErrorIs(t, textErr, ErrResourceLimitExceeded)
	require.NoError(t, graphicsErr)
	require.Nil(t, text)
	require.Nil(t, graphics)
}

func TestExtractForTablesPageIsolation(t *testing.T) {
	reader, err := parser.OpenPDFFromBytes(testutil.BuildPDF(
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R 4 0 R 5 0 R] /Count 3 >>",
		"<< /Type /Page /Parent 2 0 R /Contents [6 0 R 7 0 R] >>",
		"<< /Type /Page /Parent 2 0 R /Contents 8 0 R >>",
		"<< /Type /Page /Parent 2 0 R >>",
		testutil.Stream("", "10 20 40 60 re"), testutil.Stream("", "S"),
		testutil.Stream("", "q unknownOperator Q"),
	))
	require.NoError(t, err)
	defer func() { _ = reader.Close() }()
	te := NewTextExtractor(reader)
	_, graphics, textErr, graphicsErr := te.ExtractForTables(0, true)
	require.NoError(t, textErr)
	require.NoError(t, graphicsErr)
	require.Len(t, graphics, 1)
	_, wantErr := NewTextExtractor(reader).ExtractFromPage(1)
	require.Error(t, wantErr)
	text, graphics, textErr, graphicsErr := te.ExtractForTables(1, true)
	require.EqualError(t, textErr, wantErr.Error())
	require.NoError(t, graphicsErr)
	require.Nil(t, text)
	require.Nil(t, graphics)
	text, graphics, textErr, graphicsErr = te.ExtractForTables(2, true)
	require.NoError(t, textErr)
	require.NoError(t, graphicsErr)
	require.Empty(t, text)
	require.Empty(t, graphics)
}

func TestExtractForTablesGraphicsCancellation(t *testing.T) {
	reader := formPage(t, strings.Repeat("10 20 30 40 re S ", 100), nil, nil)
	// Cancel partway through graphics, after all text checks have completed.
	ctx := &countingCancelContext{cancelAt: 10000}
	te := NewTextExtractorWithContext(reader, ctx)
	_, err := te.ExtractFromPage(0)
	require.NoError(t, err)
	ctx.cancelAt = ctx.checks + 50
	ctx.checks = 0
	text, graphics, textErr, graphicsErr := te.ExtractForTables(0, true)
	require.NoError(t, textErr)
	require.ErrorIs(t, graphicsErr, context.Canceled)
	require.Nil(t, text)
	require.Nil(t, graphics)
}

func TestCanceledGraphicsPassWithoutOperators(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	gp := NewGraphicsParserWithContext(nil, ctx)
	cancel()
	graphics, err := gp.parseOperators(nil)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, graphics)
}
