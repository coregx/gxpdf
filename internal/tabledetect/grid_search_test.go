package tabledetect

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/coregx/gxpdf/internal/extractor"
)

// randomRulingLines returns horizontal and vertical lines on a coarse grid, so
// that lines repeat, overlap, end near each other and cross at points that
// round to one key. A few have NaN or infinite coordinates, and a few sit in
// the other orientation's list.
func randomRulingLines(rng *rand.Rand) (horizontal, vertical []*RulingLine) {
	coordinate := func() float64 {
		switch rng.IntN(60) {
		case 0:
			return math.NaN()
		case 1:
			return math.Inf(1 - 2*rng.IntN(2))
		}
		return float64(rng.IntN(40)) * 2.5
	}
	line := func(isHorizontal bool) *RulingLine {
		a, b, at := coordinate(), coordinate(), coordinate()
		if isHorizontal {
			return &RulingLine{Start: extractor.Point{X: a, Y: at}, End: extractor.Point{X: b, Y: at}, IsHorizontal: true}
		}
		return &RulingLine{Start: extractor.Point{X: at, Y: a}, End: extractor.Point{X: at, Y: b}}
	}
	for range rng.IntN(25) {
		horizontal = append(horizontal, line(rng.IntN(20) != 0))
	}
	for range rng.IntN(25) {
		vertical = append(vertical, line(rng.IntN(20) == 0))
	}
	return horizontal, vertical
}

// TestFindIntersections_MatchesPairwiseSearch compares FindIntersections with
// the search over every pair of lines that it replaced.
func TestFindIntersections_MatchesPairwiseSearch(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	found := 0
	for round := range 5000 {
		horizontal, vertical := randomRulingLines(rng)
		tolerance := []float64{2, 0.5, 0}[rng.IntN(3)]
		got, err := FindIntersections(horizontal, vertical, tolerance)
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		want := legacyFindIntersections(horizontal, vertical, tolerance)
		if !sameIntersections(got, want) {
			t.Fatalf("round %d: got %d intersections %v, want %d %v", round, len(got), got, len(want), want)
		}
		found += len(got)
	}
	if found < 50000 {
		t.Fatalf("only %d intersections in all rounds", found)
	}
}

// TestBuildGridFromIntersections_MatchesPairwiseSearch compares the grids
// built from random lines with the corner search over every intersection
// that the bounded search replaced.
func TestBuildGridFromIntersections_MatchesPairwiseSearch(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 8))
	grids := 0
	for round := range 5000 {
		horizontal, vertical := randomRulingLines(rng)
		gb := NewDefaultGridBuilder()
		got, gotErr := gb.BuildGridFromIntersections(horizontal, vertical)
		want, wantErr := legacyGridFromIntersections(gb, horizontal, vertical)
		if fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
			t.Fatalf("round %d: error %v, want %v", round, gotErr, wantErr)
		}
		if !sameGrid(got, want) {
			t.Fatalf("round %d: grid\n%v\nwant\n%v", round, got, want)
		}
		if got != nil {
			grids++
		}
	}
	if grids < 1000 {
		t.Fatalf("only %d grids in all rounds", grids)
	}
}

// rulingGrid returns n horizontal and n vertical lines crossing in an n x n
// grid with a pitch of 10.
func rulingGrid(n int) (horizontal, vertical []*RulingLine) {
	size := float64(n-1) * 10
	for i := range n {
		p := float64(i) * 10
		horizontal = append(horizontal, NewRulingLine(extractor.Point{X: 0, Y: p}, extractor.Point{X: size, Y: p}))
		vertical = append(vertical, NewRulingLine(extractor.Point{X: p, Y: 0}, extractor.Point{X: p, Y: size}))
	}
	return horizontal, vertical
}

// TestBuildGridFromIntersections_Limits covers grids at and past
// maxGridIntersections, and lines that cost comparisons without crossing.
func TestBuildGridFromIntersections_Limits(t *testing.T) {
	side := int(math.Sqrt(maxGridIntersections)) // 316 x 316 = 99,856 points

	t.Run("largest square grid within the limit", func(t *testing.T) {
		horizontal, vertical := rulingGrid(side)
		start := time.Now()
		grid, err := NewDefaultGridBuilder().BuildGridFromIntersections(horizontal, vertical)
		if err != nil {
			t.Fatal(err)
		}
		if grid.RowCount() != side-1 || grid.ColumnCount() != side-1 {
			t.Fatalf("grid %d x %d, want %d x %d", grid.RowCount(), grid.ColumnCount(), side-1, side-1)
		}
		if elapsed := time.Since(start); elapsed > time.Minute {
			t.Fatalf("building the grid took %v", elapsed) // a hang guard, not a benchmark
		}
	})

	t.Run("one line more crosses past the limit", func(t *testing.T) {
		horizontal, vertical := rulingGrid(side + 1)
		_, err := NewDefaultGridBuilder().BuildGridFromIntersections(horizontal, vertical)
		if !errors.Is(err, extractor.ErrResourceLimitExceeded) || !strings.Contains(err.Error(), "cross at more than") {
			t.Fatalf("error = %v, want the intersection limit", err)
		}
	})

	t.Run("lines in one Y span that never cross", func(t *testing.T) {
		// Every V-line spans the Y of every H-line, but the H-lines end
		// before the V-lines start: no crossings, n*n comparisons.
		const n = 8000
		var horizontal, vertical []*RulingLine
		for i := range n {
			y := float64(i) * 0.01
			horizontal = append(horizontal, NewRulingLine(extractor.Point{X: 0, Y: y}, extractor.Point{X: 10, Y: y}))
			x := 1000 + float64(i)*0.01
			vertical = append(vertical, NewRulingLine(extractor.Point{X: x, Y: -10}, extractor.Point{X: x, Y: 100}))
		}
		_, err := FindIntersections(horizontal, vertical, 2)
		if !errors.Is(err, extractor.ErrResourceLimitExceeded) || !strings.Contains(err.Error(), "comparisons") {
			t.Fatalf("error = %v, want the comparison limit", err)
		}
	})
}

// sameFloat reports whether a and b are equal, taking NaN as equal to NaN.
func sameFloat(a, b float64) bool {
	return a == b || (math.IsNaN(a) && math.IsNaN(b))
}

func sameIntersections(a, b []Intersection) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !sameFloat(a[i].X, b[i].X) || !sameFloat(a[i].Y, b[i].Y) ||
			a[i].HLine != b[i].HLine || a[i].VLine != b[i].VLine {
			return false
		}
	}
	return true
}

func sameFloats(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !sameFloat(a[i], b[i]) {
			return false
		}
	}
	return true
}

func sameGrid(a, b *Grid) bool {
	if a == nil || b == nil {
		return a == b
	}
	if !sameFloats(a.Rows, b.Rows) || !sameFloats(a.Columns, b.Columns) || len(a.Cells) != len(b.Cells) {
		return false
	}
	for r := range a.Cells {
		if len(a.Cells[r]) != len(b.Cells[r]) {
			return false
		}
		for c := range a.Cells[r] {
			x, y := a.Cells[r][c], b.Cells[r][c]
			if x == nil || y == nil {
				if x != y {
					return false
				}
				continue
			}
			if x.Row != y.Row || x.Column != y.Column ||
				!sameFloats([]float64{x.Bounds.X, x.Bounds.Y, x.Bounds.Width, x.Bounds.Height},
					[]float64{y.Bounds.X, y.Bounds.Y, y.Bounds.Width, y.Bounds.Height}) {
				return false
			}
		}
	}
	return true
}

// TestFirstWithin_MatchesLinearScan compares firstWithin with the scan of
// every value it replaced, over close values, NaN, infinities and
// tolerances of every sign.
func TestFirstWithin_MatchesLinearScan(t *testing.T) {
	rng := rand.New(rand.NewPCG(9, 10))
	value := func() float64 {
		switch rng.IntN(30) {
		case 0:
			return math.NaN()
		case 1:
			return math.Inf(1 - 2*rng.IntN(2))
		}
		return float64(rng.IntN(400))/10 - 5
	}
	for round := range 20000 {
		values := make([]float64, rng.IntN(20))
		for i := range values {
			values[i] = value()
		}
		sort.Float64s(values)
		v := value()
		tolerance := []float64{2, 0.5, 0.05, 0, -1}[rng.IntN(5)]
		want := -1
		for i, x := range values {
			if math.Abs(v-x) <= tolerance {
				want = i
				break
			}
		}
		if got := firstWithin(values, v, tolerance); got != want {
			t.Fatalf("round %d: firstWithin(%v, %v, %v) = %d, want %d", round, values, v, tolerance, got, want)
		}
	}
}

// coordinates returns n+1 coordinates with a pitch of 10.
func coordinates(n int) []float64 {
	values := make([]float64, n+1)
	for i := range values {
		values[i] = float64(i) * 10
	}
	return values
}

// TestGridCellLimit covers the cell limit of a Stream table and of the grid
// built from the coordinates of ruling lines, at the limit and one column
// past it.
func TestGridCellLimit(t *testing.T) {
	const rows = 500
	columns := maxGridCells / rows // rows x columns = maxGridCells

	t.Run("stream table", func(t *testing.T) {
		for _, tt := range []struct {
			columns int
			wantErr bool
		}{{columns, false}, {columns + 1, true}} {
			region := NewTableRegion(extractor.NewRectangle(0, 0, float64(tt.columns)*10, rows*10), MethodStream)
			region.Rows, region.Columns = coordinates(rows), coordinates(tt.columns)
			table, err := NewTableExtractor(nil).ExtractTable(region)
			if tt.wantErr {
				if !errors.Is(err, extractor.ErrResourceLimitExceeded) {
					t.Fatalf("%d x %d: error = %v, want ErrResourceLimitExceeded", rows, tt.columns, err)
				}
				continue
			}
			if err != nil {
				t.Fatalf("%d x %d: %v", rows, tt.columns, err)
			}
			if table.RowCount != rows || table.ColCount != tt.columns {
				t.Fatalf("table %d x %d, want %d x %d", table.RowCount, table.ColCount, rows, tt.columns)
			}
		}
	})

	t.Run("grid from line coordinates", func(t *testing.T) {
		for _, tt := range []struct {
			columns int
			wantErr bool
		}{{columns, false}, {columns + 1, true}} {
			var lines []*RulingLine
			for _, y := range coordinates(rows) {
				lines = append(lines, NewRulingLine(extractor.Point{X: 0, Y: y}, extractor.Point{X: 1, Y: y}))
			}
			for _, x := range coordinates(tt.columns) {
				lines = append(lines, NewRulingLine(extractor.Point{X: x, Y: 0}, extractor.Point{X: x, Y: 1}))
			}
			grid, err := NewDefaultGridBuilder().BuildGrid(lines)
			if tt.wantErr {
				if !errors.Is(err, extractor.ErrResourceLimitExceeded) {
					t.Fatalf("%d x %d: error = %v, want ErrResourceLimitExceeded", rows, tt.columns, err)
				}
				continue
			}
			if err != nil {
				t.Fatalf("%d x %d: %v", rows, tt.columns, err)
			}
			if grid.RowCount() != rows || grid.ColumnCount() != tt.columns {
				t.Fatalf("grid %d x %d, want %d x %d", grid.RowCount(), grid.ColumnCount(), rows, tt.columns)
			}
		}
	})
}
