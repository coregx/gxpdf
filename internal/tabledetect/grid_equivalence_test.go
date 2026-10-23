package tabledetect

// The grid builders as they were before the lattice search was bounded, kept
// to check that the bounded search finds the same intersections and cells.

import (
	"fmt"
	"math"
	"sort"

	"github.com/coregx/gxpdf/internal/extractor"
)

func legacyFindIntersections(hLines, vLines []*RulingLine, tolerance float64) []Intersection {
	if tolerance <= 0 {
		tolerance = 2.0
	}

	invTol := 1.0 / tolerance
	seen := make(map[intersectionKey]bool)
	var result []Intersection

	for _, h := range hLines {
		if !h.IsHorizontal {
			continue
		}
		hY := h.Start.Y
		hMinX := math.Min(h.Start.X, h.End.X)
		hMaxX := math.Max(h.Start.X, h.End.X)

		for _, v := range vLines {
			if v.IsHorizontal {
				continue
			}
			vX := v.Start.X
			vMinY := math.Min(v.Start.Y, v.End.Y)
			vMaxY := math.Max(v.Start.Y, v.End.Y)

			// H-line must span the V-line's X position.
			if vX < hMinX-tolerance || vX > hMaxX+tolerance {
				continue
			}
			// V-line must span the H-line's Y position.
			if hY < vMinY-tolerance || hY > vMaxY+tolerance {
				continue
			}

			xi := int(math.Round(vX * invTol))
			yi := int(math.Round(hY * invTol))
			key := intersectionKey{xi, yi}
			if seen[key] {
				continue
			}
			seen[key] = true
			result = append(result, Intersection{X: vX, Y: hY, HLine: h, VLine: v})
		}
	}

	return result
}
func legacyIntersectionMap(intersections []Intersection, tolerance float64) map[intersectionKey]*Intersection {
	invTol := 1.0 / tolerance
	m := make(map[intersectionKey]*Intersection, len(intersections))
	for i := range intersections {
		ip := &intersections[i]
		key := intersectionKey{
			xi: int(math.Round(ip.X * invTol)),
			yi: int(math.Round(ip.Y * invTol)),
		}
		m[key] = ip
	}
	return m
}
func legacyLookupIntersection(m map[intersectionKey]*Intersection, x, y, tolerance float64) *Intersection {
	invTol := 1.0 / tolerance
	key := intersectionKey{
		xi: int(math.Round(x * invTol)),
		yi: int(math.Round(y * invTol)),
	}
	return m[key]
}
func legacyGridFromIntersections(gb *DefaultGridBuilder,
	horizontal, vertical []*RulingLine,
) (*Grid, error) {
	if len(horizontal) < 2 || len(vertical) < 2 {
		return nil, fmt.Errorf("insufficient lines for intersection-based grid: need at least 2 H and 2 V (got %d H, %d V)",
			len(horizontal), len(vertical))
	}

	// Step 1: find all intersection points.
	intersections := legacyFindIntersections(horizontal, vertical, gb.tolerance)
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

	// Step 3: build intersection map for O(1) corner lookups.
	imap := legacyIntersectionMap(intersections, gb.tolerance)

	// Step 4: find cells using the tabula-java corner-verification algorithm.
	var cells []*Cell

	for i := range intersections {
		topLeft := &intersections[i]

		// Collect xPoints: same X as topLeft, below topLeft (smaller Y in PDF coords),
		// sharing the same V-line.
		var xPoints []*Intersection
		for j := range intersections {
			p := &intersections[j]
			if math.Abs(p.X-topLeft.X) <= gb.tolerance &&
				p.Y < topLeft.Y-gb.tolerance &&
				p.VLine == topLeft.VLine {
				xPoints = append(xPoints, p)
			}
		}

		// Collect yPoints: same Y as topLeft, to the right of topLeft,
		// sharing the same H-line.
		var yPoints []*Intersection
		for j := range intersections {
			p := &intersections[j]
			if math.Abs(p.Y-topLeft.Y) <= gb.tolerance &&
				p.X > topLeft.X+gb.tolerance &&
				p.HLine == topLeft.HLine {
				yPoints = append(yPoints, p)
			}
		}

		// Sort xPoints ascending by Y (closest first = smallest valid cell).
		sort.Slice(xPoints, func(a, b int) bool {
			return xPoints[a].Y > xPoints[b].Y // descending Y → closest to topLeft first
		})
		// Sort yPoints ascending by X (closest first).
		sort.Slice(yPoints, func(a, b int) bool {
			return yPoints[a].X < yPoints[b].X
		})

	outer:
		for _, xPoint := range xPoints {
			// xPoint is a candidate bottom-left (same V-line as topLeft, below).
			for _, yPoint := range yPoints {
				// yPoint is a candidate top-right (same H-line as topLeft, right of it).

				// The bottom-right corner must exist at (yPoint.X, xPoint.Y).
				btmRight := legacyLookupIntersection(imap, yPoint.X, xPoint.Y, gb.tolerance)
				if btmRight == nil {
					continue
				}

				// bottom-right must share:
				//   H-line with xPoint (= the horizontal line at the bottom of the cell)
				//   V-line with yPoint (= the vertical line on the right edge)
				if btmRight.HLine != xPoint.HLine || btmRight.VLine != yPoint.VLine {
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
	return legacyGridFromRawCells(gb, cells)
}
func legacyGridFromRawCells(gb *DefaultGridBuilder, cells []*Cell) (*Grid, error) {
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

	// Build the 2D cell array. Not all (row, col) positions are guaranteed to
	// have cells (non-uniform grids), so initialize with nils and fill only
	// where a physical cell was found.
	gridCells := make([][]*Cell, rowCount)
	for r := 0; r < rowCount; r++ {
		gridCells[r] = make([]*Cell, colCount)
	}

	for _, cell := range cells {
		// Find row index: which gap [rows[r], rows[r+1]] does this cell's Y occupy?
		rowIdx := -1
		for r := 0; r < rowCount; r++ {
			if math.Abs(cell.Bounds.Y-rows[r]) <= gb.tolerance {
				rowIdx = r
				break
			}
		}

		// Find column index: which gap [columns[c], columns[c+1]] does this cell's X occupy?
		colIdx := -1
		for c := 0; c < colCount; c++ {
			if math.Abs(cell.Bounds.X-columns[c]) <= gb.tolerance {
				colIdx = c
				break
			}
		}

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
