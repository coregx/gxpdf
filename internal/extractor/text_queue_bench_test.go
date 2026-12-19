package extractor

import (
	"strings"
	"testing"
)

func BenchmarkTextPageOperators(b *testing.B) {
	for _, tc := range []struct{ name, program string }{
		{"Short", "BT /F1 12 Tf (abc) Tj ET"},
		{"Boundary", strings.Repeat("q Q ", 8) + "ET"},
		{"NoOperands24", strings.Repeat("q Q ", 12)},
		{"NoOperands32", strings.Repeat("q Q ", 16)},
		{"Text", "BT /F1 12 Tf " + strings.Repeat("1 0 Td (ABC) Tj ", 512) + "ET"},
		{"Matrices", strings.Repeat("1 0 0 1 0 0 cm ", 1024)},
		{"SevenOperands", strings.Repeat("1 2 3 4 5 6 7 scn ", 1024)},
		{"TenOperands", strings.Repeat(strings.Repeat("1 ", 10)+"scn ", 1024)},
		{"FiftyOperands", strings.Repeat(strings.Repeat("1 ", 50)+"scn ", 1024)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			r := formPage(b, tc.program, nil, nil)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := NewTextExtractor(r).ExtractFromPage(0); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
