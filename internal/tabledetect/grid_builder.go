// Package detector implements table detection algorithms.
package tabledetect

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"sort"

	"github.com/coregx/gxpdf/internal/extractor"
)

// Bounds on lattice detection. Ruling lines come from untrusted content: n
// horizontal and n vertical lines may cross n*n times, and a grid has a cell
// for every row and column pair.
const (
	// maxGridIntersections bounds the points where the ruling lines of a page
	// cross. Across the reference corpus (898 files, 4,666 pages) a page has
	// at most 1,687.
	maxGridIntersections = 100_000

	// maxGridCells bounds the rows times columns of a grid or a table. Across
	// the reference corpus a table has at most 5,612 cells.
	maxGridCells = 250_000

	// maxGridSearchSteps bounds the comparisons made to find the
	// intersections, and separately the cells, of a page's ruling lines.
	// Lines that overlap in one coordinate without crossing, or cross without
	// closing cells, cost comparisons without adding intersections or cells.
	maxGridSearchSteps = 50_000_000
)

// gridCellsError reports a grid of rows x columns cells past maxGridCells.
func gridCellsError(rows, columns int) error {
	return fmt.Errorf("%w: a table grid of %d x %d cells exceeds %d cells",
		extractor.ErrResourceLimitExceeded, rows, columns, maxGridCells)
}

// tooManyGridCells reports whether rows x columns exceeds maxGridCells,
// without overflowing.
func tooManyGridCells(rows, columns int) bool {
	return rows > 0 && columns > maxGridCells/rows
}

// Cell represents a single cell in a table grid.
//
// A cell is defined by its position in the grid (row, column)
// and its bounding rectangle.
type Cell struct {
	Row    int                 // Row index (0-based)
	Column int                 // Column index (0-based)
	Bounds extractor.Rectangle // Bounding rectangle
}

// NewCell creates a new Cell.
func NewCell(row, col int, bounds extractor.Rectangle) *Cell {
	return &Cell{
		Row:    row,
		Column: col,
		Bounds: bounds,
	}
}

// String returns a string representation of the cell.
func (c *Cell) String() string {
	return fmt.Sprintf("Cell{row=%d, col=%d, bounds=%s}", c.Row, c.Column, c.Bounds.String())
}

// Grid represents a table grid structure.
//
// A grid is composed of rows and columns defined by ruling lines,
// and cells at each intersection.
//
// This is used for lattice mode table extraction.
//
// Inspired by tabula-java's grid-based extraction.
type Grid struct {
	Rows    []float64 // Y coordinates of horizontal lines (sorted top to bottom)
	Columns []float64 // X coordinates of vertical lines (sorted left to right)
	Cells   [][]*Cell // 2D array of cells [row][column]
}

// NewGrid creates a new Grid.
func NewGrid(rows, columns []float64) *Grid {
	// Sort rows ascending by Y coordinate (bottom to top in PDF space).
	// The final reading-order reversal (top-to-bottom) happens in
	// TableExtractor.ExtractTable when building the output rows.
	sortedRows := make([]float64, len(rows))
	copy(sortedRows, rows)
	sort.Float64s(sortedRows)

	// Sort columns (left to right means ascending X)
	sortedColumns := make([]float64, len(columns))
	copy(sortedColumns, columns)
	sort.Float64s(sortedColumns)

	return &Grid{
		Rows:    sortedRows,
		Columns: sortedColumns,
		Cells:   nil, // Created separately
	}
}

// RowCount returns the number of rows in the grid.
func (g *Grid) RowCount() int {
	if len(g.Rows) <= 1 {
		return 0
	}
	return len(g.Rows) - 1
}

// ColumnCount returns the number of columns in the grid.
func (g *Grid) ColumnCount() int {
	if len(g.Columns) <= 1 {
		return 0
	}
	return len(g.Columns) - 1
}

// GetCell returns the cell at the specified row and column.
func (g *Grid) GetCell(row, col int) *Cell {
	if row < 0 || row >= len(g.Cells) {
		return nil
	}
	if col < 0 || col >= len(g.Cells[row]) {
		return nil
	}
	return g.Cells[row][col]
}

// Bounds returns the bounding rectangle of the entire grid.
func (g *Grid) Bounds() extractor.Rectangle {
	if len(g.Rows) < 2 || len(g.Columns) < 2 {
		return extractor.NewRectangle(0, 0, 0, 0)
	}

	minX := g.Columns[0]
	maxX := g.Columns[len(g.Columns)-1]
	minY := g.Rows[0]
	maxY := g.Rows[len(g.Rows)-1]

	return extractor.NewRectangle(minX, minY, maxX-minX, maxY-minY)
}

// String returns a string representation of the grid.
func (g *Grid) String() string {
	return fmt.Sprintf("Grid{rows=%d, cols=%d, bounds=%s}",
		g.RowCount(), g.ColumnCount(), g.Bounds().String())
}

// DefaultGridBuilder builds a grid structure from ruling lines.
//
// This is the default implementation of the GridBuilder interface.
// The grid is used for lattice mode table extraction, where tables
// have visible borders and grid lines.
//
// Algorithm inspired by tabula-java's SpreadsheetExtractionAlgorithm.
// Reference: tabula-java/technology/tabula/extractors/SpreadsheetExtractionAlgorithm.java
type DefaultGridBuilder struct {
	tolerance float64 // Tolerance for snapping points to grid
}

// NewDefaultGridBuilder creates a new DefaultGridBuilder with default settings.
func NewDefaultGridBuilder() *DefaultGridBuilder {
	return &DefaultGridBuilder{
		tolerance: 2.0, // 2 points tolerance
	}
}

// NewGridBuilder creates a new DefaultGridBuilder with default settings.
// Deprecated: Use NewDefaultGridBuilder instead. Kept for backward compatibility.
func NewGridBuilder() *DefaultGridBuilder {
	return NewDefaultGridBuilder()
}

// WithTolerance sets the tolerance for snapping points.
func (gb *DefaultGridBuilder) WithTolerance(tol float64) *DefaultGridBuilder {
	gb.tolerance = tol
	return gb
}

// BuildGrid creates a grid from ruling lines.
//
// The grid is defined by the intersections of horizontal and vertical lines.
func (gb *DefaultGridBuilder) BuildGrid(lines []*RulingLine) (*Grid, error) {
	if len(lines) == 0 {
		return nil, fmt.Errorf("no ruling lines provided")
	}

	// Separate horizontal and vertical lines
	var horizontal, vertical []*RulingLine
	for _, line := range lines {
		if line.IsHorizontal {
			horizontal = append(horizontal, line)
		} else {
			vertical = append(vertical, line)
		}
	}

	// Need at least 2 horizontal and 2 vertical lines to form a grid
	if len(horizontal) < 2 || len(vertical) < 2 {
		return nil, fmt.Errorf("insufficient lines: need at least 2 horizontal and 2 vertical (got %d H, %d V)",
			len(horizontal), len(vertical))
	}

	// Extract unique Y coordinates from horizontal lines
	rows := gb.extractYCoordinates(horizontal)

	// Extract unique X coordinates from vertical lines
	columns := gb.extractXCoordinates(vertical)

	// Create grid
	grid := NewGrid(rows, columns)
	if tooManyGridCells(grid.RowCount(), grid.ColumnCount()) {
		return nil, gridCellsError(grid.RowCount(), grid.ColumnCount())
	}

	// Create cells
	grid.Cells = gb.createCells(grid.Rows, grid.Columns)

	return grid, nil
}

// extractYCoordinates extracts unique Y coordinates from horizontal lines.
func (gb *DefaultGridBuilder) extractYCoordinates(horizontal []*RulingLine) []float64 {
	var yCoords []float64
	seen := make(map[int]bool)

	for _, line := range horizontal {
		y := line.Start.Y
		// Snap to grid
		key := int(math.Round(y / gb.tolerance))

		if !seen[key] {
			seen[key] = true
			yCoords = append(yCoords, y)
		}
	}

	return yCoords
}

// extractXCoordinates extracts unique X coordinates from vertical lines.
func (gb *DefaultGridBuilder) extractXCoordinates(vertical []*RulingLine) []float64 {
	var xCoords []float64
	seen := make(map[int]bool)

	for _, line := range vertical {
		x := line.Start.X
		// Snap to grid
		key := int(math.Round(x / gb.tolerance))

		if !seen[key] {
			seen[key] = true
			xCoords = append(xCoords, x)
		}
	}

	return xCoords
}

// createCells creates a 2D array of cells from row and column coordinates.
//
// Each cell is defined by the space between adjacent rows and columns.
func (gb *DefaultGridBuilder) createCells(rows, columns []float64) [][]*Cell {
	if len(rows) < 2 || len(columns) < 2 {
		return nil
	}

	rowCount := len(rows) - 1
	colCount := len(columns) - 1

	cells := make([][]*Cell, rowCount)

	for r := 0; r < rowCount; r++ {
		cells[r] = make([]*Cell, colCount)

		for c := 0; c < colCount; c++ {
			// Cell bounds
			x := columns[c]
			y := rows[r]
			width := columns[c+1] - x
			height := rows[r+1] - y

			bounds := extractor.NewRectangle(x, y, width, height)
			cells[r][c] = NewCell(r, c, bounds)
		}
	}

	return cells
}

// FindCellsFromIntersections builds cells from intersection points.
//
// This is an alternative approach that finds cells by looking at
// intersection points rather than extracting coordinates first.
//
// Inspired by tabula-java's SpreadsheetExtractionAlgorithm.findCells().
func (gb *DefaultGridBuilder) FindCellsFromIntersections(
	horizontal, vertical []*RulingLine,
) ([]*Cell, error) {
	if len(horizontal) < 2 || len(vertical) < 2 {
		return nil, fmt.Errorf("insufficient lines for cells")
	}

	var cells []*Cell

	// For each pair of adjacent horizontal lines
	for i := 0; i < len(horizontal)-1; i++ {
		topLine := horizontal[i]
		bottomLine := horizontal[i+1]

		// For each pair of adjacent vertical lines
		for j := 0; j < len(vertical)-1; j++ {
			leftLine := vertical[j]
			rightLine := vertical[j+1]

			// Find intersection points
			topLeft := topLine.Intersects(leftLine)
			topRight := topLine.Intersects(rightLine)
			bottomLeft := bottomLine.Intersects(leftLine)
			bottomRight := bottomLine.Intersects(rightLine)

			// If all four corners exist, we have a cell
			if topLeft != nil && topRight != nil && bottomLeft != nil && bottomRight != nil {
				// Calculate cell bounds
				x := math.Min(topLeft.X, bottomLeft.X)
				y := math.Min(topLeft.Y, topRight.Y)
				width := math.Max(topRight.X, bottomRight.X) - x
				height := math.Max(bottomLeft.Y, bottomRight.Y) - y

				// Create cell
				bounds := extractor.NewRectangle(x, y, width, height)
				cell := NewCell(i, j, bounds)
				cells = append(cells, cell)
			}
		}
	}

	return cells, nil
}

// BuildGridFromCells creates a grid structure from detected cells.
//
// This is useful when cells are found through intersection detection.
func (gb *DefaultGridBuilder) BuildGridFromCells(cells []*Cell) (*Grid, error) {
	if len(cells) == 0 {
		return nil, fmt.Errorf("no cells provided")
	}

	// Extract unique Y coordinates (row boundaries)
	ySet := make(map[int]float64)
	for _, cell := range cells {
		key1 := int(math.Round(cell.Bounds.Y / gb.tolerance))
		key2 := int(math.Round(cell.Bounds.Top() / gb.tolerance))
		ySet[key1] = cell.Bounds.Y
		ySet[key2] = cell.Bounds.Top()
	}

	rows := make([]float64, 0, len(ySet))
	for _, y := range ySet {
		rows = append(rows, y)
	}

	// Extract unique X coordinates (column boundaries)
	xSet := make(map[int]float64)
	for _, cell := range cells {
		key1 := int(math.Round(cell.Bounds.X / gb.tolerance))
		key2 := int(math.Round(cell.Bounds.Right() / gb.tolerance))
		xSet[key1] = cell.Bounds.X
		xSet[key2] = cell.Bounds.Right()
	}

	columns := make([]float64, 0, len(xSet))
	for _, x := range xSet {
		columns = append(columns, x)
	}

	// Create grid
	grid := NewGrid(rows, columns)

	// Map cells to grid
	grid.Cells = gb.mapCellsToGrid(cells, grid.Rows, grid.Columns)

	return grid, nil
}

// mapCellsToGrid maps detected cells to a grid structure.
func (gb *DefaultGridBuilder) mapCellsToGrid(cells []*Cell, rows, columns []float64) [][]*Cell {
	if len(rows) < 2 || len(columns) < 2 {
		return nil
	}

	rowCount := len(rows) - 1
	colCount := len(columns) - 1

	// Initialize grid
	grid := make([][]*Cell, rowCount)
	for r := 0; r < rowCount; r++ {
		grid[r] = make([]*Cell, colCount)
	}

	// Place each cell in the grid
	for _, cell := range cells {
		// Find row index
		rowIdx := gb.findRowIndex(cell.Bounds.Y, rows)
		if rowIdx < 0 || rowIdx >= rowCount {
			continue
		}

		// Find column index
		colIdx := gb.findColumnIndex(cell.Bounds.X, columns)
		if colIdx < 0 || colIdx >= colCount {
			continue
		}

		// Update cell indices
		cell.Row = rowIdx
		cell.Column = colIdx

		// Place in grid
		grid[rowIdx][colIdx] = cell
	}

	return grid
}

// findRowIndex finds the row index for a given Y coordinate.
func (gb *DefaultGridBuilder) findRowIndex(y float64, rows []float64) int {
	for i := 0; i < len(rows)-1; i++ {
		if math.Abs(y-rows[i]) <= gb.tolerance {
			return i
		}
	}
	return -1
}

// findColumnIndex finds the column index for a given X coordinate.
func (gb *DefaultGridBuilder) findColumnIndex(x float64, columns []float64) int {
	for i := 0; i < len(columns)-1; i++ {
		if math.Abs(x-columns[i]) <= gb.tolerance {
			return i
		}
	}
	return -1
}

// Intersection represents a point where a horizontal and a vertical ruling
// line cross. Each intersection is keyed by its (X, Y) position and records
// which H-line and V-line produced it.
//
// This mirrors tabula-java's Ruling.findIntersections() return type, which
// maps Point2D → Ruling[2] where [0] is the H-line and [1] is the V-line.
type Intersection struct {
	X     float64
	Y     float64
	HLine *RulingLine // horizontal ruling line passing through this point
	VLine *RulingLine // vertical ruling line passing through this point
}

// intersectionKey is a discretised (X, Y) pair used as a map key.
// Coordinates are rounded to the nearest tolerance unit so that floating-point
// jitter does not create spurious distinct points.
type intersectionKey struct {
	xi, yi int
}

// FindIntersections finds all points where a horizontal and a vertical ruling
// line cross, within the given tolerance.
//
// A crossing exists at (vLine.X, hLine.Y) when:
//   - hLine.StartX ≤ vLine.X ≤ hLine.EndX  (H-line spans the V-line's X)
//   - vLine.StartY ≤ hLine.Y ≤ vLine.EndY  (V-line spans the H-line's Y)
//
// Both inequalities are checked with ±tolerance to handle floating-point jitter.
//
// Several crossings that round to one (X, Y) key yield one intersection: the
// crossing of the first H-line in hLines with the first V-line in vLines
// among them. Intersections are returned in the order of their H-line, then
// their V-line.
//
// Each V-line is compared only with the H-lines in its Y span, found in the
// H-lines sorted by Y. More than maxGridIntersections intersections, or more
// than maxGridSearchSteps comparisons, fail with ErrResourceLimitExceeded:
// n H-lines and n V-lines may cross n*n times.
//
// The function is a package-level helper (not a method) so it can be used
// independently of DefaultGridBuilder — for example, in unit tests.
func FindIntersections(hLines, vLines []*RulingLine, tolerance float64) ([]Intersection, error) {
	if tolerance <= 0 {
		tolerance = 2.0
	}
	invTol := 1.0 / tolerance

	// H-lines by Y. A NaN Y has no place in the order and passes the Y test
	// below, so those H-lines are compared with every V-line.
	type hEntry struct {
		index int
		y     float64
	}
	var byY []hEntry
	var nanY []int
	for i, h := range hLines {
		switch {
		case !h.IsHorizontal:
		case math.IsNaN(h.Start.Y):
			nanY = append(nanY, i)
		default:
			byY = append(byY, hEntry{index: i, y: h.Start.Y})
		}
	}
	slices.SortFunc(byY, func(a, b hEntry) int { return cmp.Compare(a.y, b.y) })
	ys := make([]float64, len(byY))
	for i, e := range byY {
		ys[i] = e.y
	}

	type crossing struct{ h, v int }
	first := make(map[intersectionKey]crossing)
	steps := 0
	var candidates []int
	for vi, v := range vLines {
		if v.IsHorizontal {
			continue
		}
		vX := v.Start.X
		vMinY := math.Min(v.Start.Y, v.End.Y)
		vMaxY := math.Max(v.Start.Y, v.End.Y)

		// The H-lines that can pass the Y test below.
		candidates = candidates[:0]
		low, high := vMinY-tolerance, vMaxY+tolerance
		if math.IsNaN(low) || math.IsNaN(high) {
			for _, e := range byY {
				candidates = append(candidates, e.index)
			}
		} else {
			lo := sort.SearchFloat64s(ys, low)
			hi := sort.Search(len(ys), func(i int) bool { return ys[i] > high })
			for _, e := range byY[lo:max(lo, hi)] {
				candidates = append(candidates, e.index)
			}
		}
		candidates = append(candidates, nanY...)

		for _, hi := range candidates {
			if steps++; steps > maxGridSearchSteps {
				return nil, fmt.Errorf("%w: finding ruling line intersections takes more than %d comparisons",
					extractor.ErrResourceLimitExceeded, maxGridSearchSteps)
			}
			h := hLines[hi]
			hY := h.Start.Y
			// H-line must span the V-line's X position.
			if vX < math.Min(h.Start.X, h.End.X)-tolerance || vX > math.Max(h.Start.X, h.End.X)+tolerance {
				continue
			}
			// V-line must span the H-line's Y position.
			if hY < vMinY-tolerance || hY > vMaxY+tolerance {
				continue
			}

			key := intersectionKey{int(math.Round(vX * invTol)), int(math.Round(hY * invTol))}
			if c, ok := first[key]; ok {
				if hi < c.h || (hi == c.h && vi < c.v) {
					first[key] = crossing{hi, vi}
				}
				continue
			}
			if len(first) == maxGridIntersections {
				return nil, fmt.Errorf("%w: ruling lines cross at more than %d points",
					extractor.ErrResourceLimitExceeded, maxGridIntersections)
			}
			first[key] = crossing{hi, vi}
		}
	}

	if len(first) == 0 {
		return nil, nil
	}
	crossings := make([]crossing, 0, len(first))
	for _, c := range first {
		crossings = append(crossings, c)
	}
	slices.SortFunc(crossings, func(a, b crossing) int {
		return cmp.Or(cmp.Compare(a.h, b.h), cmp.Compare(a.v, b.v))
	})
	result := make([]Intersection, len(crossings))
	for i, c := range crossings {
		h, v := hLines[c.h], vLines[c.v]
		result[i] = Intersection{X: v.Start.X, Y: h.Start.Y, HLine: h, VLine: v}
	}
	return result, nil
}

// BuildGridFromIntersections builds a Grid using the tabula-java
// SpreadsheetExtractionAlgorithm.findCells() approach.
//
// Algorithm:
//
//  1. Compute all H×V intersection points and record which H-line and V-line
//     produced each point.
//
//  2. Sort intersection points top-to-bottom, then left-to-right (by Y
//     descending, then X ascending in PDF coordinates where Y increases up).
//
//  3. For each candidate top-left corner P:
//     - Collect xPoints: intersections with same X as P, below P (smaller Y)
//     that share the same V-line as P → these are the left edge of candidate cells
//     - Collect yPoints: intersections with same Y as P, to the right of P
//     that share the same H-line as P → these are the top edge of candidate cells
//     - For each (xPoint, yPoint) pair, check if bottomRight = (yPoint.X, xPoint.Y)
//     exists in the map AND shares the correct H-line (xPoint's H-line) and
//     V-line (yPoint's V-line) → valid cell found
//
//  4. Build a Grid from the collected cells.
//
// This correctly handles non-uniform grids where different columns have
// different row boundaries (e.g., TIME column with one tall cell vs. COURSE
// TITLE column with many short cells). Multi-line text content stays within
// a single cell because cell height matches the actual visual cell height.
//
// Reference: tabula-java SpreadsheetExtractionAlgorithm.findCells().
func (gb *DefaultGridBuilder) BuildGridFromIntersections(
	horizontal, vertical []*RulingLine,
) (*Grid, error) {
	if len(horizontal) < 2 || len(vertical) < 2 {
		return nil, fmt.Errorf("insufficient lines for intersection-based grid: need at least 2 H and 2 V (got %d H, %d V)",
			len(horizontal), len(vertical))
	}

	// Step 1: find all intersection points.
	intersections, err := FindIntersections(horizontal, vertical, gb.tolerance)
	if err != nil {
		return nil, err
	}
	if len(intersections) < 4 {
		return nil, fmt.Errorf("insufficient intersections for grid: need at least 4 (got %d)", len(intersections))
	}

	// Step 2: sort intersections top-to-bottom then left-to-right.
	// In PDF coordinates Y increases upward, so "top" = highest Y value.
	sort.Slice(intersections, func(i, j int) bool {
		dy := intersections[j].Y - intersections[i].Y // descending Y (higher Y first)
		if math.Abs(dy) > gb.tolerance {
			return dy > 0
		}
		return intersections[i].X < intersections[j].X // ascending X
	})

	// Step 3: index the intersections of each line and the pairs of lines that
	// cross.
	//
	// Every intersection has its own (X, Y) key, its X is its V-line's and its
	// Y its H-line's. So the intersections of one V-line differ in Y, those of
	// one H-line differ in X, and the bottom-right corner of a candidate cell
	// exists exactly when the bottom H-line and the right V-line cross. The
	// corner candidates of a point are read from its own lines, nearest first,
	// in the order the search over every intersection sorted them into.
	byV := make(map[*RulingLine]*lineIntersections)
	byH := make(map[*RulingLine]*lineIntersections)
	type linePair struct{ h, v *RulingLine }
	crosses := make(map[linePair]bool, len(intersections))
	for i := range intersections {
		p := &intersections[i]
		if byV[p.VLine] == nil {
			byV[p.VLine] = &lineIntersections{}
		}
		byV[p.VLine].add(p, p.Y)
		if byH[p.HLine] == nil {
			byH[p.HLine] = &lineIntersections{}
		}
		byH[p.HLine].add(p, p.X)
		crosses[linePair{p.HLine, p.VLine}] = true
	}
	for _, line := range byV {
		line.sort()
	}
	for _, line := range byH {
		line.sort()
	}

	// Step 4: find cells using the tabula-java corner-verification algorithm.
	// Lines that cross many others without closing cells make a point try
	// many corner pairs, so the pairs are counted.
	var cells []*Cell
	steps := 0
	for i := range intersections {
		topLeft := &intersections[i]

		// xPoints: same X as topLeft, below topLeft (smaller Y in PDF coords),
		// sharing the same V-line, nearest first. Every point of the V-line
		// has topLeft's X, so the X test of the search over every
		// intersection holds for all of them or none: none when X is
		// infinite or NaN, or the tolerance negative or NaN.
		var xPoints []*Intersection
		if math.Abs(topLeft.X-topLeft.X) <= gb.tolerance {
			xPoints = byV[topLeft.VLine].below(topLeft.Y - gb.tolerance)
		}
		// yPoints: same Y as topLeft, to the right of topLeft, sharing the
		// same H-line, nearest first. Every point of the H-line has topLeft's
		// Y; the Y test works as the X test above.
		var yPoints []*Intersection
		if math.Abs(topLeft.Y-topLeft.Y) <= gb.tolerance {
			yPoints = byH[topLeft.HLine].above(topLeft.X + gb.tolerance)
		}

		if len(yPoints) == 0 {
			continue
		}
	outer:
		for k := len(xPoints) - 1; k >= 0; k-- {
			// xPoint is a candidate bottom-left (same V-line as topLeft, below).
			xPoint := xPoints[k]
			for _, yPoint := range yPoints {
				// yPoint is a candidate top-right (same H-line as topLeft, right of it).
				if steps++; steps > maxGridSearchSteps {
					return nil, fmt.Errorf("%w: finding table cells takes more than %d comparisons",
						extractor.ErrResourceLimitExceeded, maxGridSearchSteps)
				}

				// The bottom-right corner must exist at (yPoint.X, xPoint.Y),
				// where xPoint's H-line (the bottom edge) crosses yPoint's
				// V-line (the right edge).
				if !crosses[linePair{xPoint.HLine, yPoint.VLine}] {
					continue
				}

				// Valid cell found.
				x := topLeft.X
				y := xPoint.Y // bottom edge Y (smaller in PDF coords)
				w := yPoint.X - x
				h := topLeft.Y - y // positive: topLeft.Y > xPoint.Y

				bounds := extractor.NewRectangle(x, y, w, h)
				cells = append(cells, &Cell{Bounds: bounds})
				break outer
			}
		}
	}

	if len(cells) == 0 {
		return nil, fmt.Errorf("no cells found from intersections")
	}

	// Step 5: assign row/column indices and build Grid.
	return gb.buildGridFromRawCells(cells)
}

// buildGridFromRawCells assigns row and column indices to unindexed cells
// and builds a Grid. Cells must already have their Bounds set.
//
// Unique Y coordinates (bottom and top of each cell) become grid.Rows.
// Unique X coordinates (left and right of each cell) become grid.Columns.
// Row and column indices are assigned by sorted position.
func (gb *DefaultGridBuilder) buildGridFromRawCells(cells []*Cell) (*Grid, error) {
	invTol := 1.0 / gb.tolerance

	// Collect unique Y values (bottom and top edges).
	ySet := make(map[int]float64)
	for _, c := range cells {
		k1 := int(math.Round(c.Bounds.Y * invTol))
		k2 := int(math.Round(c.Bounds.Top() * invTol))
		ySet[k1] = c.Bounds.Y
		ySet[k2] = c.Bounds.Top()
	}

	// Collect unique X values (left and right edges).
	xSet := make(map[int]float64)
	for _, c := range cells {
		k1 := int(math.Round(c.Bounds.X * invTol))
		k2 := int(math.Round(c.Bounds.Right() * invTol))
		xSet[k1] = c.Bounds.X
		xSet[k2] = c.Bounds.Right()
	}

	rows := make([]float64, 0, len(ySet))
	for _, y := range ySet {
		rows = append(rows, y)
	}
	sort.Float64s(rows) // ascending Y (bottom to top in PDF coords)

	columns := make([]float64, 0, len(xSet))
	for _, x := range xSet {
		columns = append(columns, x)
	}
	sort.Float64s(columns) // ascending X (left to right)

	grid := &Grid{
		Rows:    rows,
		Columns: columns,
	}

	rowCount := grid.RowCount()
	colCount := grid.ColumnCount()
	if tooManyGridCells(rowCount, colCount) {
		return nil, gridCellsError(rowCount, colCount)
	}

	// Build the 2D cell array. Not all (row, col) positions are guaranteed to
	// have cells (non-uniform grids), so initialize with nils and fill only
	// where a physical cell was found.
	gridCells := make([][]*Cell, rowCount)
	for r := 0; r < rowCount; r++ {
		gridCells[r] = make([]*Cell, colCount)
	}

	for _, cell := range cells {
		// Find row index: which gap [rows[r], rows[r+1]] does this cell's Y occupy?
		rowIdx := firstWithin(rows[:rowCount], cell.Bounds.Y, gb.tolerance)

		// Find column index: which gap [columns[c], columns[c+1]] does this cell's X occupy?
		colIdx := firstWithin(columns[:colCount], cell.Bounds.X, gb.tolerance)

		if rowIdx < 0 || rowIdx >= rowCount || colIdx < 0 || colIdx >= colCount {
			continue
		}

		cell.Row = rowIdx
		cell.Column = colIdx
		gridCells[rowIdx][colIdx] = cell
	}

	grid.Cells = gridCells
	return grid, nil
}

// firstWithin returns the index of the first value within tolerance of v, or
// -1. values is sorted as sort.Float64s sorts, NaN first.
//
// It reads only the values near v: no value below v-2*tolerance or above
// v+2*tolerance is within tolerance of it, so the scan starts at the first
// value not below the one bound and stops past the other.
func firstWithin(values []float64, v, tolerance float64) int {
	if math.IsNaN(v) {
		return -1 // no difference with NaN is within tolerance
	}
	for i := sort.SearchFloat64s(values, v-2*tolerance); i < len(values); i++ {
		if math.Abs(v-values[i]) <= tolerance {
			return i
		}
		if values[i] > v+2*tolerance {
			break
		}
	}
	return -1
}

// lineIntersections are the intersections on one ruling line, ordered by
// their coordinate along it (Y on a vertical line, X on a horizontal one) as
// cmp.Compare orders them, NaN first. The coordinates differ from each other,
// NaN included: intersections that round to one key were merged.
type lineIntersections struct {
	points []*Intersection
	at     []float64
	nan    int // the points whose coordinate is NaN, at the front
}

func (l *lineIntersections) add(p *Intersection, at float64) {
	l.points = append(l.points, p)
	l.at = append(l.at, at)
}

func (l *lineIntersections) sort() {
	order := make([]int, len(l.points))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int { return cmp.Compare(l.at[a], l.at[b]) })
	points := make([]*Intersection, len(order))
	at := make([]float64, len(order))
	for i, j := range order {
		points[i], at[i] = l.points[j], l.at[j]
		if math.IsNaN(at[i]) {
			l.nan++
		}
	}
	l.points, l.at = points, at
}

// below returns the points whose coordinate is below limit, in ascending
// order.
func (l *lineIntersections) below(limit float64) []*Intersection {
	if math.IsNaN(limit) {
		return nil
	}
	end := sort.Search(len(l.at), func(i int) bool { return l.at[i] >= limit })
	return l.points[l.nan:max(l.nan, end)]
}

// above returns the points whose coordinate is above limit, in ascending
// order.
func (l *lineIntersections) above(limit float64) []*Intersection {
	start := sort.Search(len(l.at), func(i int) bool { return l.at[i] > limit })
	return l.points[start:]
}
