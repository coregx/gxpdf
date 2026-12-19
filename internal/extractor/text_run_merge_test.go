package extractor

import (
	"math"
	"math/rand/v2"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// Original pairwise geometry calculation for the differential test.
func mergedTextRun(a, b *TextElement) *TextElement {
	minX := math.Min(a.Left(), b.Left())
	minY := math.Min(a.Bottom(), b.Bottom())
	maxX := math.Max(a.Right(), b.Right())
	maxY := math.Max(a.Top(), b.Top())
	merged := &TextElement{
		X: minX, Y: minY, Width: maxX - minX, Height: maxY - minY,
		FontName: a.FontName, FontSize: a.FontSize,
		preciseWidth: a.preciseWidth && b.preciseWidth,
	}
	if a.flow != nil && b.flow != nil {
		flow := *a.flow
		flow.endX, flow.endY = b.flow.endX, b.flow.endY
		flow.lineHeight = math.Max(a.flow.lineHeight, b.flow.lineHeight)
		merged.flow = &flow
	}
	return merged
}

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
// fonts under a random page transform, with precision varying within a font.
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
	// A font can have exact widths for some glyphs and estimates for others.
	for _, e := range extractor.elements {
		e.preciseWidth = rng.IntN(2) == 0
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

// Two runs share the same input pointers. Extending either must not change
// the other run or the original glyph geometry.
func TestMergeAdjacentElements_SharedGlyphs(t *testing.T) {
	glyphs := func() []*TextElement {
		var elements []*TextElement
		for i, text := range []string{"Å", "\u00a0", "金"} {
			x := float64(i * 8)
			e := NewTextElement(text, x, 100, 8, 12, "/F1", 12)
			e.flow = &textFlowGeometry{originX: x, originY: 100, endX: x + 8, endY: 100, directionX: 1, emAdvance: 12, lineHeight: 12 + float64(i)}
			elements = append(elements, e)
		}
		return elements
	}
	in := glyphs()
	boundary := NewTextElement("!", 100, 200, 8, 12, "/F2", 12)
	inputs := []*TextElement{in[0], in[1], in[2], boundary, in[0], in[1], in[2]}
	got := mergeAdjacentElements(inputs)
	if len(got) != 3 || got[0].Text != "Å\u00a0金" || got[1] != boundary || !reflect.DeepEqual(got[0], got[2]) {
		t.Fatalf("unexpected merged elements: %v", got)
	}
	if got[0].Width != 24 || got[0].flow == nil || got[0].flow.endX != 24 || got[0].flow.lineHeight != 14 {
		t.Fatal("merged geometry did not include the final glyph")
	}
	got[0].flow.endX = 0
	got[0].Width = 0
	if got[2].flow.endX != 24 || got[2].Width != 24 || !reflect.DeepEqual(in, glyphs()) {
		t.Fatal("merged geometry aliases another run or an input glyph")
	}
	// A legacy glyph removes baseline metadata only from the new run.
	in[2].flow = nil
	mixed := mergeAdjacentElements(in)
	if len(mixed) != 1 || mixed[0].flow != nil || in[0].flow == nil {
		t.Fatal("incorrect mixed legacy and transformed geometry")
	}
}

func BenchmarkMergeAdjacentGlyphs(b *testing.B) {
	elements := make([]*TextElement, 1000)
	for i := range elements {
		x := float64(i * 8)
		e := NewTextElement("A", x, 100, 8, 12, "/F1", 12)
		e.flow = &textFlowGeometry{originX: x, endX: x + 8, directionX: 1, emAdvance: 12, lineHeight: 12}
		elements[i] = e
	}
	b.ReportAllocs()
	for b.Loop() {
		if got := mergeAdjacentElements(elements); len(got) != 1 || len(got[0].Text) != len(elements) {
			b.Fatal("incomplete merge")
		}
	}
}
