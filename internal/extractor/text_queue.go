package extractor

import "github.com/coregx/gxpdf/internal/parser"

// Sparse streams can contain long strings or padding with very few instructions.
// Delay the first block until we have actually parsed this many operators.
const textQueueThreshold = 16

// A page can contain a syntax error after an operation that emits a warning.
// Defer execution until parsing succeeds. Record each operator's end offset
// into a shared operand list instead of allocating a slice per instruction.
type textQueue struct{ first, last *textBlock }

type textBlock struct {
	next *textBlock
	n    int
	ops  [32]struct {
		name string
		end  int
	}
	args    []parser.PdfObject
	storage [49]parser.PdfObject
}

func (q *textQueue) current() *textBlock {
	if q.last == nil || q.last.n == len(q.last.ops) || q.last.full() {
		b := new(textBlock)
		b.args = b.storage[:0]
		if q.last == nil {
			q.first = b
		} else {
			q.last.next = b
		}
		q.last = b
	}
	return q.last
}

func (q *textQueue) finish(name string) {
	b := q.current()
	op := &b.ops[b.n]
	op.name = name
	op.end = len(b.args)
	b.n++
}

func (te *TextExtractor) processQueue(b *textBlock) {
	ctx := contextOrBackground(te.ctx)
	for ; b != nil; b = b.next {
		start := 0
		for _, rec := range b.ops[:b.n] {
			if te.limitErr != nil || ctx.Err() != nil {
				return
			}
			op := Operator{Name: rec.name}
			if rec.end > start {
				op.Operands = b.args[start:rec.end:rec.end]
			}
			te.processOperator(&op)
			start = rec.end
		}
	}
}

// Start a fresh block between operators if a seven-operand instruction might
// overflow the inline storage. A single long operator can still grow.
func (b *textBlock) full() bool {
	return b.n > 0 && b.ops[b.n-1].end > len(b.storage)-7
}
