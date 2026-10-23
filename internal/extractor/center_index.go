package extractor

import (
	"cmp"
	"math"
	"slices"
	"sort"
)

// centerIndex finds the text elements whose center point lies in a
// rectangle, in O(log² n) plus the elements found.
//
// It is a merge-sort tree: the elements are ordered by center Y, and each
// level k cuts that order into blocks of 2^k positions, every block ordered by
// center X. The positions of a Y range split into at most two blocks per
// level, and in each block the X range is found by binary search. A table
// searches the page once or more per cell, and a page may have every element
// on one line or in one column, so a search by Y alone, or by X alone, reads
// most of the page each time.
type centerIndex struct {
	byY    []int     // element indexes ordered by center Y, NaN center Y left out
	ys, xs []float64 // the center Y and X of byY[i]
	levels [][]int32 // positions in byY; at level k every block of 2^k is ordered by xs, NaN first
	nan    []int     // elements whose center X or Y is NaN, in index order
}

func newCenterIndex(elements []*TextElement) *centerIndex {
	ix := &centerIndex{}
	for i, elem := range elements {
		x, y := elem.CenterX(), elem.CenterY()
		if math.IsNaN(x) || math.IsNaN(y) {
			ix.nan = append(ix.nan, i)
		}
		if !math.IsNaN(y) {
			ix.byY = append(ix.byY, i)
		}
	}
	slices.SortStableFunc(ix.byY, func(a, b int) int {
		return cmp.Compare(elements[a].CenterY(), elements[b].CenterY())
	})
	n := len(ix.byY)
	ix.ys = make([]float64, n)
	ix.xs = make([]float64, n)
	for pos, i := range ix.byY {
		ix.ys[pos] = elements[i].CenterY()
		ix.xs[pos] = elements[i].CenterX()
	}

	level := make([]int32, n)
	for pos := range level {
		level[pos] = int32(pos)
	}
	ix.levels = append(ix.levels, level)
	byX := func(a, b int32) int { return cmp.Compare(ix.xs[a], ix.xs[b]) }
	for size := 1; size < n; size *= 2 {
		next := make([]int32, 0, n)
		for start := 0; start < n; start += 2 * size {
			mid, end := min(start+size, n), min(start+2*size, n)
			next = mergeSorted(next, level[start:mid], level[mid:end], byX)
		}
		ix.levels = append(ix.levels, next)
		level = next
	}
	return ix
}

// mergeSorted appends the merge of the ordered slices a and b to dst.
func mergeSorted(dst, a, b []int32, compare func(a, b int32) int) []int32 {
	for len(a) > 0 && len(b) > 0 {
		if compare(b[0], a[0]) < 0 {
			dst, b = append(dst, b[0]), b[1:]
		} else {
			dst, a = append(dst, a[0]), a[1:]
		}
	}
	return append(append(dst, a...), b...)
}

// within returns the indexes of the elements whose center lies in
// [minX, maxX] x [minY, maxY], in ascending order. An element with a NaN
// center, or a NaN bound, matches nothing, as with Rectangle.Contains.
func (ix *centerIndex) within(minX, maxX, minY, maxY float64) []int {
	if math.IsNaN(minX) || math.IsNaN(maxX) || math.IsNaN(minY) || math.IsNaN(maxY) {
		return nil
	}
	a := sort.SearchFloat64s(ix.ys, minY)
	b := sort.Search(len(ix.ys), func(i int) bool { return ix.ys[i] > maxY })
	var found []int
	block := func(k, start int) {
		positions := ix.levels[k][start : start+1<<k]
		lo := sort.Search(len(positions), func(i int) bool { return ix.xs[positions[i]] >= minX })
		hi := sort.Search(len(positions), func(i int) bool { return ix.xs[positions[i]] > maxX })
		for _, pos := range positions[lo:max(lo, hi)] {
			found = append(found, ix.byY[pos])
		}
	}
	// Both ends are multiples of 2^k at level k: a block is taken from an end
	// whose bit k is set, which leaves it a multiple of 2^(k+1). When taking
	// the block at a makes the ends meet, b is a multiple of 2^(k+1) too.
	for k := 0; a < b; k++ {
		if a>>k&1 == 1 {
			block(k, a)
			a += 1 << k
		}
		if b>>k&1 == 1 {
			b -= 1 << k
			block(k, b)
		}
	}
	slices.Sort(found)
	return found
}
