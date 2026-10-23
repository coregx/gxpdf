package tabledetect

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/coregx/gxpdf/internal/extractor"
)

// bubbleSortLines is sortLines as it was: a bubble sort that swaps only
// lines strictly out of order.
func bubbleSortLines(lines []*RulingLine, isHorizontal bool) {
	n := len(lines)
	for i := 0; i < n-1; i++ {
		for j := 0; j < n-i-1; j++ {
			var swap bool
			if isHorizontal {
				swap = lines[j].Start.X > lines[j+1].Start.X
			} else {
				swap = lines[j].Start.Y > lines[j+1].Start.Y
			}
			if swap {
				lines[j], lines[j+1] = lines[j+1], lines[j]
			}
		}
	}
}

// TestSortLines_MatchesBubbleSort compares sortLines with the bubble sort it
// replaced over random lines with repeated and infinite positions; NaN
// positions, which the bubble sort left in no defined place, are left out.
func TestSortLines_MatchesBubbleSort(t *testing.T) {
	rng := rand.New(rand.NewPCG(15, 16))
	d := NewDefaultRulingLineDetector()
	for round := range 3000 {
		isHorizontal := rng.IntN(2) == 0
		lines := make([]*RulingLine, rng.IntN(30))
		for i := range lines {
			p := float64(rng.IntN(10))
			if rng.IntN(20) == 0 {
				p = math.Inf(1 - 2*rng.IntN(2))
			}
			lines[i] = &RulingLine{Start: extractor.Point{X: p, Y: p}, IsHorizontal: isHorizontal}
		}
		want := slices.Clone(lines)
		bubbleSortLines(want, isHorizontal)
		d.sortLines(lines, isHorizontal)
		if !slices.Equal(lines, want) {
			t.Fatalf("round %d: order differs from the bubble sort", round)
		}
	}
}

// TestSortLines_NaNAndLargeGroups sorts NaN positions first and a group of
// 100,000 dashes in well under the 63 s the bubble sort took.
func TestSortLines_NaNAndLargeGroups(t *testing.T) {
	d := NewDefaultRulingLineDetector()
	nan := &RulingLine{Start: extractor.Point{X: math.NaN()}, IsHorizontal: true}
	one := &RulingLine{Start: extractor.Point{X: 1}, IsHorizontal: true}
	lines := []*RulingLine{one, nan}
	d.sortLines(lines, true)
	if lines[0] != nan || lines[1] != one {
		t.Fatalf("NaN position not first")
	}

	dashes := make([]*RulingLine, 100_000)
	for i := range dashes {
		x := float64(len(dashes)-i) * 15
		dashes[i] = NewRulingLine(extractor.Point{X: x, Y: 0}, extractor.Point{X: x + 12, Y: 0})
	}
	start := time.Now()
	d.sortLines(dashes, true)
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("sorting %d dashes took %v", len(dashes), elapsed) // a hang guard, not a benchmark
	}
	if !slices.IsSortedFunc(dashes, func(a, b *RulingLine) int { return int(a.Start.X - b.Start.X) }) {
		t.Fatal("dashes not sorted by X")
	}
}
