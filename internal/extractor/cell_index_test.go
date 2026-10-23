package extractor

import (
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

// linearElementsInBounds is FindElementsInBounds as it was before the center-Y
// index: every search reads every element.
func linearElementsInBounds(ce *CellExtractor, bounds Rectangle) []*TextElement {
	var result []*TextElement
	expanded := NewRectangle(bounds.X-CellBoundsPadding, bounds.Y-CellBoundsPadding,
		bounds.Width+2*CellBoundsPadding, bounds.Height+2*CellBoundsPadding)
	for _, elem := range ce.textElements {
		if !ce.assigned[elem] && expanded.Contains(elem.CenterX(), elem.CenterY()) {
			result = append(result, elem)
		}
	}
	if len(ce.gridRows) > 0 && len(result) > 0 &&
		strings.HasSuffix(strings.TrimSpace(ce.buildTextFromFoundElements(result)), ",") {
		foundSet := make(map[*TextElement]bool, len(result))
		for _, e := range result {
			foundSet[e] = true
		}
		gridBandMin, gridBandMax := ce.findGridBand(bounds.Y, bounds.Y+bounds.Height)
		var added []*TextElement
		for _, elem := range ce.textElements {
			if ce.assigned[elem] || foundSet[elem] ||
				elem.CenterY() < gridBandMin || elem.CenterY() > gridBandMax ||
				elem.CenterX() < bounds.X-1 || elem.CenterX() > bounds.X+bounds.Width+1 {
				continue
			}
			if ce.isVisualContinuation(elem, result) {
				added = append(added, elem)
			}
		}
		result = append(result, added...)
	}
	return result
}

func randomCellElements(rng *rand.Rand) []*TextElement {
	texts := []string{"A", "B,", "C D", "X Y Z", "1,2,"}
	coordinate := func() float64 {
		switch rng.IntN(40) {
		case 0:
			return math.NaN()
		case 1:
			return math.Inf(1 - 2*rng.IntN(2))
		}
		return float64(rng.IntN(200)) / 2
	}
	elements := make([]*TextElement, rng.IntN(60))
	for i := range elements {
		elements[i] = &TextElement{
			Text: texts[rng.IntN(len(texts))],
			X:    coordinate(), Y: coordinate(),
			Width: float64(rng.IntN(20)), Height: float64(rng.IntN(12)),
			FontName: "F1", FontSize: float64(8 + rng.IntN(3)),
		}
		if rng.IntN(40) == 0 {
			elements[i].Height = math.NaN()
		}
	}
	return elements
}

// TestCellExtractor_IndexMatchesLinearScan runs random searches over random
// elements, some with NaN or infinite coordinates, with and without grid rows
// and with elements assigned between searches: the indexed searches return
// what reading every element returned, in the same order.
func TestCellExtractor_IndexMatchesLinearScan(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	found := 0
	for round := range 3000 {
		ce := NewCellExtractor(randomCellElements(rng))
		if rng.IntN(2) == 0 {
			rows := []float64{0}
			for y := 0.0; y < 100; {
				y += float64(5 + rng.IntN(20))
				rows = append(rows, y)
			}
			ce.WithGridRows(rows)
		}
		for search := range 20 {
			bounds := NewRectangle(float64(rng.IntN(100)), float64(rng.IntN(100)),
				float64(rng.IntN(50)-5), float64(rng.IntN(50)-5))
			if rng.IntN(30) == 0 {
				bounds.Height = math.NaN()
			}
			want := linearElementsInBounds(ce, bounds)
			got := ce.FindElementsInBounds(bounds)
			if !slices.Equal(got, want) {
				t.Fatalf("round %d search %d bounds %v: got %d elements %v, want %d %v",
					round, search, bounds, len(got), got, len(want), want)
			}
			found += len(got)
			if rng.IntN(3) == 0 {
				ce.MarkAssigned(got)
			}
		}
	}
	if found < 10000 {
		t.Fatalf("searches found only %d elements in all rounds", found)
	}
}

// TestCellExtractor_SearchesScaleWithTheCell searches every cell of a
// 400 x 100 grid holding one element each. Reading every element per search
// took 52 s on a workstation; with the index the test takes half a second.
// The limit is a hang guard with a wide margin, not a benchmark.
func TestCellExtractor_SearchesScaleWithTheCell(t *testing.T) {
	const rows, cols = 400, 100
	elements := make([]*TextElement, 0, rows*cols)
	for r := range rows {
		for c := range cols {
			elements = append(elements, NewTextElement("w", float64(c*40), float64(r*10), 10, 6, "F1", 6))
		}
	}
	ce := NewCellExtractor(elements)
	start := time.Now()
	for r := range rows {
		for c := range cols {
			if got := ce.ExtractCellContent(NewRectangle(float64(c*40), float64(r*10), 40, 10)); got != "w" {
				t.Fatalf("cell (%d, %d) = %q, want %q", r, c, got, "w")
			}
		}
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("%d cell searches took %v", rows*cols, elapsed)
	}
}
