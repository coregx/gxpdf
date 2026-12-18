package extractor

import (
	"bytes"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/coregx/gxpdf/internal/parser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContentParserNumericOperands(t *testing.T) {
	t.Run("integer", func(t *testing.T) {
		for _, tc := range []struct {
			input string
			want  int64
		}{
			{"+012", 12},
			{"-0", 0},
			{"9223372036854775807", math.MaxInt64},
			{"-9223372036854775808", math.MinInt64},
		} {
			operators, err := NewContentParser([]byte(tc.input + " w")).ParseOperators()
			require.NoError(t, err, tc.input)
			require.Len(t, operators, 1)
			require.Len(t, operators[0].Operands, 1)
			got, ok := operators[0].Operands[0].(*parser.Integer)
			require.True(t, ok, tc.input)
			assert.Equal(t, tc.want, got.Value(), tc.input)
		}
	})
	t.Run("real", func(t *testing.T) {
		for _, tc := range []struct {
			input string
			want  float64
		}{
			{"+.5", 0.5},
			{"-.5", -0.5},
			{"12.", 12},
			{"-0.0", math.Copysign(0, -1)},
			{"1.00000000000000011102230246251565404236316680908203125", 1},
			{"1.00000000000000011102230246251565404236316680908203126", math.Nextafter(1, 2)},
			{strconv.FormatFloat(math.SmallestNonzeroFloat64, 'f', -1, 64), math.SmallestNonzeroFloat64},
			{"-." + strings.Repeat("0", 325) + "1", math.Copysign(0, -1)},
		} {
			operators, err := NewContentParser([]byte(tc.input + " w")).ParseOperators()
			require.NoError(t, err, tc.input)
			require.Len(t, operators, 1)
			require.Len(t, operators[0].Operands, 1)
			got, ok := operators[0].Operands[0].(*parser.Real)
			require.True(t, ok, tc.input)
			assert.Equal(t, math.Float64bits(tc.want), math.Float64bits(got.Value()), tc.input)
		}
	})
	t.Run("invalid or out of range", func(t *testing.T) {
		for _, tc := range []struct {
			input string
			kind  string
		}{
			{"9223372036854775808", "integer"},
			{"-9223372036854775809", "integer"},
			{".", "real"},
			{"+.", "real"},
			{"-.", "real"},
			{strings.Repeat("9", 310) + ".", "real"},
		} {
			_, err := NewContentParser([]byte(tc.input + " w")).ParseOperators()
			assert.EqualError(t, err, "failed to parse operand: invalid "+tc.kind+": "+tc.input)
		}
	})
	t.Run("text array", func(t *testing.T) {
		operators, err := NewContentParser([]byte("[(A) -120 (B) +.5] TJ")).ParseOperators()
		require.NoError(t, err)
		require.Len(t, operators, 1)
		require.Len(t, operators[0].Operands, 1)
		assert.Equal(t, "TJ", operators[0].Name)
		operands, ok := operators[0].Operands[0].(*parser.Array)
		require.True(t, ok)
		require.Equal(t, 4, operands.Len())
		integer, ok := operands.Get(1).(*parser.Integer)
		require.True(t, ok)
		assert.Equal(t, int64(-120), integer.Value())
		real, ok := operands.Get(3).(*parser.Real)
		require.True(t, ok)
		assert.Equal(t, 0.5, real.Value())
	})
}

func BenchmarkContentParserNumericOperands(b *testing.B) {
	unit := []byte("BT /F1 12 Tf 1 0 0 1 72.125 684.5 Tm [(Quarterly) -120 (results) 5] TJ ET\n" +
		"q .8 0 0 .8 0.5 34 cm 10 20 300 2 re f Q\n")
	content := bytes.Repeat(unit, 100)
	b.SetBytes(int64(len(content)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := NewContentParser(content).ParseOperators(); err != nil {
			b.Fatal(err)
		}
	}
}
