package extractor

import (
	"math"
	"math/rand/v2"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// pairwiseMergedRuns is mergeAdjacentElements as it was before runs joined
// their text once: every merge built a new run with the text so far plus the
// next element's.
func pairwiseMergedRuns(elements []*TextElement) []*TextElement {
	if len(elements) == 0 {
		return elements
	}
	var merged []*TextElement
	current := elements[0]
	for _, next := range elements[1:] {
		if canMerge(current, next) {
			run := mergedTextRun(current, next)
			run.Text = current.Text + next.Text
			current = run
			continue
		}
		merged = append(merged, current)
		current = next
	}
	return append(merged, current)
}

// randomTextElements returns elements as the extractor produces them, before
// they are merged: runs of glyphs moved, raised, spaced, and switched between
// a font with exact widths and one without, under a random page transform.
// Every fourth sequence is legacy elements without flow geometry instead.
func randomTextElements(rng *rand.Rand) []*TextElement {
	texts := []string{"A", "B", "AB", " ", "A "}
	if rng.IntN(4) == 0 {
		elements := make([]*TextElement, rng.IntN(40))
		x := 0.0
		for i := range elements {
			width := float64(1 + rng.IntN(10))
			elements[i] = NewTextElement(texts[rng.IntN(len(texts))], x, float64(rng.IntN(3)*12),
				width, 12, []string{"/F1", "/F2"}[rng.IntN(2)], float64(12+rng.IntN(2)))
			x += width + float64(rng.IntN(30)-10)
		}
		return elements
	}

	matrices := []Matrix{
		Identity(),
		NewMatrix(2, 0, 0, 3, 10, 20),
		Rotation(math.Pi / 2).Multiply(Translation(10, 20)),
		NewMatrix(1, 0.8, -0.45, 1, 10, 20),
	}
	extractor := newAffineTextExtractor(matrices[rng.IntN(len(matrices))])
	for range rng.IntN(60) {
		switch rng.IntN(8) {
		case 0:
			extractor.textState.Translate(float64(rng.IntN(40)-10), float64(rng.IntN(3)*-12))
		case 1:
			extractor.textState.Rise = float64(rng.IntN(2) * 20)
		case 2:
			extractor.textState.CharSpace = float64(rng.IntN(3) * 3)
		case 3:
			extractor.textState.SetFont([]string{"F1", "F2"}[rng.IntN(2)], float64(10+rng.IntN(2)*2))
		default:
			extractor.addTextBytes([]byte(texts[rng.IntN(len(texts))]))
		}
	}
	return extractor.elements
}

func TestMergeAdjacentElements_MatchesPairwiseMerge(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	merges := 0
	for round := range 2000 {
		elements := randomTextElements(rng)
		inputTexts := make([]string, len(elements))
		for i, element := range elements {
			inputTexts[i] = element.Text
		}

		want := pairwiseMergedRuns(elements)
		got := mergeAdjacentElements(elements)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("round %d: merged runs differ from the pairwise merge\n got: %v\nwant: %v", round, got, want)
		}
		for i, element := range elements {
			if element.Text != inputTexts[i] {
				t.Fatalf("round %d: input element %d changed from %q to %q", round, i, inputTexts[i], element.Text)
			}
		}
		merges += len(elements) - len(got)
	}
	// The comparison means little unless many elements were merged.
	if merges < 10000 {
		t.Fatalf("only %d merges in all rounds", merges)
	}
}

// TestMergeAdjacentElements_LongRunIsLinear merges a run of glyphs painted at
// one position. Joining the text at every merge allocated the run so far each
// time: about 200 MB for these 20,000 one-byte glyphs.
func TestMergeAdjacentElements_LongRunIsLinear(t *testing.T) {
	const glyphs = 20_000
	elements := make([]*TextElement, glyphs)
	for i := range elements {
		elements[i] = NewTextElement("A", 10, 100, 7, 12, "/F1", 12)
	}

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	merged := mergeAdjacentElements(elements)
	runtime.ReadMemStats(&after)

	if len(merged) != 1 || merged[0].Text != strings.Repeat("A", glyphs) {
		t.Fatalf("merged into %d runs, want one run of %d glyphs", len(merged), glyphs)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > glyphs*1024 {
		t.Fatalf("merging %d glyphs allocated %d bytes, want at most %d", glyphs, allocated, glyphs*1024)
	}
}

// TestMergeAdjacentElements_RunsAfterABoundary checks that the text of one run
// does not carry into the next: runs of one, two and three elements in turn,
// each split from the next by a word gap.
func TestMergeAdjacentElements_RunsAfterABoundary(t *testing.T) {
	glyph := func(text string, x float64) *TextElement {
		return NewTextElement(text, x, 100, 8, 12, "/F1", 12)
	}
	elements := []*TextElement{
		glyph("A", 0), glyph("B", 8), glyph("C", 16),
		glyph("D", 60),
		glyph("E", 120), glyph("F", 128),
		glyph("G", 200),
	}
	var got []string
	for _, run := range mergeAdjacentElements(elements) {
		got = append(got, run.Text)
	}
	want := []string{"ABC", "D", "EF", "G"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("runs = %q, want %q", got, want)
	}
}
