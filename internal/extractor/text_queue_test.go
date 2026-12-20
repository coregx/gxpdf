package extractor

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestTextQueueMatchesParser(t *testing.T) {
	for _, n := range []int{0, 1, 31, 32, 33, 42, 43, 48, 49, 4097} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			data := []byte(strings.Repeat("q ", n+textQueueThreshold) + strings.Repeat("1 ", n) + "cm Q Q (ok) Tj [ (x) -22 (y) ] TJ << /K 4 >> BDC 2 3")
			want, err := NewContentParser(data).ParseOperators()
			if err != nil {
				t.Fatal(err)
			}
			var q textQueue
			prefix, err := NewContentParser(data).parseOperators(&q)
			if err != nil {
				t.Fatal(err)
			}
			if len(prefix) != textQueueThreshold || !reflect.DeepEqual(prefix, want[:len(prefix)]) {
				t.Fatal("incorrect operator prefix")
			}
			i := len(prefix)
			for b := q.first; b != nil; b = b.next {
				start := 0
				for _, op := range b.ops[:b.n] {
					if i >= len(want) || op.name != want[i].Name {
						t.Fatalf("operator %d changed", i)
					}
					if op.end-start != len(want[i].Operands) || (op.end > start && !reflect.DeepEqual(b.args[start:op.end], want[i].Operands)) {
						t.Fatalf("operands changed for %d", i)
					}
					start = op.end
					i++
				}
			}
			if i != len(want) {
				t.Fatalf("got %d operators, want %d", i, len(want))
			}
		})
	}
}

func TestTextQueuePage(t *testing.T) {
	for _, n := range []int{15, 16, 17, 8192} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			program := "BT /F1 12 Tf 10 20 Td (abc) Tj ET /X Do /X Do"
			reader := formPage(t, strings.Repeat("ET ", n-7)+program, map[string]string{"X": "BT /F1 12 Tf 10 100 Td (form) Tj ET"}, []string{"X"})
			got, err := NewTextExtractor(reader).ExtractFromPage(0)
			if err != nil {
				t.Fatal(err)
			}
			want, _, te, ge := NewTextExtractor(reader).ExtractForTables(0, true)
			if te != nil || ge != nil || len(got) == 0 || !reflect.DeepEqual(got, want) {
				t.Fatalf("text differs from replay path: %v, %v", te, ge)
			}
		})
	}
}

func TestTextQueueLateError(t *testing.T) {
	program := "/X Do " + strings.Repeat("q Q ", 1024) + "/X Do ("
	reader := formPage(t, program, map[string]string{"X": "/X Do"}, []string{"X"})
	te := NewTextExtractor(reader)
	got, err := te.ExtractFromPage(0)
	if err == nil || got != nil || te.cycleLogged || te.formInvocations != 0 {
		t.Fatalf("invalid program executed a prefix: %v", err)
	}
}

func TestTextQueueEarlyStop(t *testing.T) {
	program := strings.Repeat("BT /F1 12 Tf (x) Tj ET ", 256)
	reader := formPage(t, program, nil, nil)
	for _, limit := range []int{1, 4} {
		te := NewTextExtractor(reader)
		te.textElementLimit = limit
		if got, err := te.ExtractFromPage(0); got != nil || !errors.Is(err, ErrResourceLimitExceeded) {
			t.Fatalf("limit: %v", err)
		}
	}
	ctx := &countingCancelContext{cancelAt: 100}
	if got, err := NewTextExtractorWithContext(reader, ctx).ExtractFromPage(0); got != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
}

func TestTextQueueBlockBoundary(t *testing.T) {
	for _, n := range []int{6, 7} {
		for _, extra := range []int{0, 1} {
			data := strings.Repeat("Q ", textQueueThreshold) + strings.Repeat("1 2 3 4 5 6 7 scn ", 6) + strings.Repeat("1 scn ", extra) + strings.Repeat("2 ", n) + "scn"
			var q textQueue
			if _, err := NewContentParser([]byte(data)).parseOperators(&q); err != nil {
				t.Fatal(err)
			}
			if (q.first == q.last) != (extra == 0) || len(q.first.args) != 42+extra+(1-extra)*n || cap(q.first.args) != len(q.first.storage) {
				t.Fatalf("unexpected block layout after %d + %d operands", 42+extra, n)
			}
			if extra == 1 && len(q.last.args) != n {
				t.Fatal("split operand list")
			}
		}
	}
}

func TestTextQueueGrowthAfterPreviousOperators(t *testing.T) {
	// Seven matrices fill 42 of 49 slots. The eighth color operand must
	// grow the current block before the next operator starts a new one.
	data := []byte(strings.Repeat("q ", textQueueThreshold) +
		strings.Repeat("1 0 0 1 2 3 cm ", 7) + "4 5 6 7 8 9 10 11 scn Q")
	want, err := NewContentParser(data).ParseOperators()
	if err != nil {
		t.Fatal(err)
	}
	var q textQueue
	if _, err := NewContentParser(data).parseOperators(&q); err != nil {
		t.Fatal(err)
	}
	b := q.first
	if b == nil || b.n != 8 || b.ops[6].end != 42 || b.ops[7].end != 50 || len(b.args) != 50 {
		t.Fatal("expected the color operands to grow the first block from 42 to 50 operands")
	}
	start := 0
	for i, op := range b.ops[:b.n] {
		expected := want[textQueueThreshold+i]
		if op.name != expected.Name || !reflect.DeepEqual(b.args[start:op.end], expected.Operands) {
			t.Fatalf("operator %d changed during growth", i)
		}
		start = op.end
	}
	if b.next == nil || b.next != q.last || b.next.n != 1 || b.next.ops[0].name != "Q" || b.next.ops[0].end != 0 {
		t.Fatal("expected Q to start a new block without operands")
	}
}
