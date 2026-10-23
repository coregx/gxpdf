package tabledetect

import (
	"math"
	"math/rand/v2"
	"testing"

	"github.com/coregx/gxpdf/internal/extractor"
)

// legacyFilterMultiLineCellBoundaries is filterMultiLineCellBoundaries as it
// was before rows found their elements through an index by center Y.
func legacyFilterMultiLineCellBoundaries(wa *DefaultWhitespaceAnalyzer, elements []*extractor.TextElement, rowBoundaries []float64) []float64 {
	if len(rowBoundaries) < 3 { // Need at least 3 boundaries to define 2 rows
		return rowBoundaries
	}

	avgFontSize := wa.calculateAverageFontSize(elements)
	maxMultiLineGap := avgFontSize * 1.5 // 15pt for 10pt font

	// Group elements by rows
	type rowInfo struct {
		boundary  float64
		elements  []*extractor.TextElement
		hasDate   bool
		hasAmount bool // Has monetary amount (e.g., "1 650,00" or "-350.50")
		minX      float64
		avgY      float64
		elemCount int // Number of text elements in this row
	}

	var rows []rowInfo
	for i := 0; i < len(rowBoundaries)-1; i++ {
		bottom := rowBoundaries[i]
		top := rowBoundaries[i+1]

		// Find elements in this row
		var rowElems []*extractor.TextElement
		for _, elem := range elements {
			elemCenter := elem.CenterY()
			if elemCenter >= bottom && elemCenter < top {
				rowElems = append(rowElems, elem)
			}
		}

		if len(rowElems) == 0 {
			continue
		}

		// Calculate row statistics
		info := rowInfo{
			boundary:  bottom,
			elements:  rowElems,
			hasDate:   wa.hasDateColumn(rowElems),
			hasAmount: wa.hasAmountColumn(rowElems),
			minX:      wa.findMinX(rowElems),
			elemCount: len(rowElems),
		}

		// Calculate average Y
		totalY := 0.0
		for _, elem := range rowElems {
			totalY += elem.Y
		}
		info.avgY = totalY / float64(len(rowElems))

		rows = append(rows, info)
	}
	// Add top boundary
	rows = append(rows, rowInfo{boundary: rowBoundaries[len(rowBoundaries)-1]})

	// Filter boundaries: keep if NOT a multi-line continuation
	var filtered []float64
	filtered = append(filtered, rows[0].boundary) // Always keep first boundary

	for i := 1; i < len(rows)-1; i++ {
		current := rows[i]
		previous := rows[i-1]

		// Calculate gap between rows
		gap := current.avgY - previous.avgY

		// Detect multi-line continuation - UNIVERSAL RULE:
		//
		// A row is a continuation of the previous row if:
		// 1. Small gap (< 1.5x fontSize) - rows are close together
		// 2. Current row has NO AMOUNT - not a transaction row
		// 3. Current row starts at similar or indented X - not a new column
		//
		// EXAMPLES:
		//
		// Alfa-Bank: Continuation row has NO date and NO amount
		//   Row 1: "31.03.24 Перевод C163103240088312 через СБП -350,00 1 234,56"
		//   Row 2: "на +79139919790. Без НДС." (no date, no amount)
		//
		// Sberbank: Continuation row HAS date but NO amount
		//   Row 1: "16.09.2025 13:58 089743 Прочие расходы -1 650,00 84 095,86"
		//   Row 2: "16.09.2025 WILDBERRIES SBERPAY MOSCOW RUS. Операция" (date, description, NO amount)
		//
		// KEY INSIGHT: Amount column is the BEST discriminator!
		// - Transaction row ALWAYS has amount (debit/credit)
		// - Continuation row NEVER has amount (just description)

		isMultiLineContinuation := gap < maxMultiLineGap &&
			!current.hasAmount && // NO AMOUNT = continuation row
			current.minX >= previous.minX-10 // Allow 10pt tolerance

		if !isMultiLineContinuation {
			// Keep this boundary (start of new transaction)
			filtered = append(filtered, current.boundary)
		}
		// else: SKIP this boundary (it's a multi-line continuation)
	}

	// Always keep last boundary
	filtered = append(filtered, rows[len(rows)-1].boundary)

	return filtered
}

// TestFilterMultiLineCellBoundaries_MatchesFullScan compares the row filter
// with the version that read every element for every row, over random
// elements and boundaries with NaN and infinite values.
func TestFilterMultiLineCellBoundaries_MatchesFullScan(t *testing.T) {
	rng := rand.New(rand.NewPCG(13, 14))
	value := func() float64 {
		switch rng.IntN(40) {
		case 0:
			return math.NaN()
		case 1:
			return math.Inf(1 - 2*rng.IntN(2))
		}
		return float64(rng.IntN(240)) / 2
	}
	texts := []string{"31.03.24", "-350,00", "1 650,00", "Перевод", "на +7913", "abc", "12.50"}
	wa := NewDefaultWhitespaceAnalyzer()
	kept := 0
	for round := range 5000 {
		elements := make([]*extractor.TextElement, rng.IntN(40))
		for i := range elements {
			elements[i] = extractor.NewTextElement(texts[rng.IntN(len(texts))], value(), value(),
				float64(rng.IntN(30)), float64(4+rng.IntN(8)), "F1", float64(8+rng.IntN(5)))
		}
		boundaries := make([]float64, rng.IntN(12))
		for i := range boundaries {
			boundaries[i] = value()
		}
		if rng.IntN(2) == 0 {
			boundaries = wa.uniqueAndSort(boundaries, wa.alignmentTolerance)
		}
		got := wa.filterMultiLineCellBoundaries(elements, boundaries)
		want := legacyFilterMultiLineCellBoundaries(wa, elements, boundaries)
		if !sameFloats(got, want) {
			t.Fatalf("round %d: boundaries %v -> %v, want %v", round, boundaries, got, want)
		}
		kept += len(got)
	}
	if kept < 10000 {
		t.Fatalf("only %d boundaries kept in all rounds", kept)
	}
}
