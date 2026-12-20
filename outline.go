package gxpdf

import (
	"context"
	"fmt"

	"github.com/coregx/gxpdf/internal/parser"
)

const (
	// maxOutlineItems bounds the number of outline items returned.
	maxOutlineItems = 100000
	// maxOutlineDepth bounds the nesting of outline children.
	maxOutlineDepth = 256
)

// OutlineItem is one entry of the document outline (bookmarks).
type OutlineItem struct {
	Title string // decoded /Title
	Page  int    // 1-based destination page; 0 if none or unresolved
	Level int    // 1 for top-level items, 2 for their children, ...
}

// Outline returns the document outline in depth-first document order.
//
// A document without /Outlines returns an empty slice and nil error. Malformed
// outline items are skipped; cycles and excessive depth are bounded.
func (d *Document) Outline() ([]OutlineItem, error) {
	if d == nil || d.reader == nil {
		return nil, fmt.Errorf("document is not open")
	}
	st, err := d.docStructure()
	if err != nil {
		return nil, err
	}
	sink := &issueSink{logWarnings: true}
	return d.outlineWithStructure(d.docContext(), st, sink)
}

type outlinePending struct {
	obj   parser.PdfObject
	level int
}

type outlineVisitState struct {
	refs  map[int]struct{}
	dicts map[*parser.Dictionary]struct{}
}

func (d *Document) outlineWithStructure(ctx context.Context, st *documentStructure, sink *issueSink) ([]OutlineItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := d.reader
	catalog, err := r.GetCatalog()
	if err != nil {
		return nil, fmt.Errorf("%w: catalog: %v", ErrCorrupted, err)
	}
	root := resolvePDFDict(r, catalog.Get("Outlines"))
	if root == nil {
		return nil, nil
	}
	first := root.Get("First")
	if first == nil || isPDFNull(r, first) {
		return nil, nil
	}

	stack := []outlinePending{{obj: first, level: 1}}
	visited := outlineVisitState{
		refs:  make(map[int]struct{}),
		dicts: make(map[*parser.Dictionary]struct{}),
	}
	var items []OutlineItem
	processed := 0
	for len(stack) > 0 {
		if processed%256 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if len(items) >= maxOutlineItems {
			sink.add(issueLimitExceeded, "outline", 0, 0, "outline exceeds item limit, remaining items ignored")
			break
		}
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		processed++

		dict, ok := resolveOutlineNode(r, cur.obj, &visited, sink)
		if !ok {
			continue
		}
		page := 0
		if pageIdx := st.dictInternalDestinationPage(r, dict); pageIdx >= 0 {
			page = pageIdx + 1
		}
		items = append(items, OutlineItem{
			Title: pdfTextString(r, dict.Get("Title")),
			Page:  page,
			Level: cur.level,
		})

		if next := dict.Get("Next"); next != nil && !isPDFNull(r, next) {
			stack = append(stack, outlinePending{obj: next, level: cur.level})
		}
		if cur.level < maxOutlineDepth {
			if child := dict.Get("First"); child != nil && !isPDFNull(r, child) {
				stack = append(stack, outlinePending{obj: child, level: cur.level + 1})
			}
		}
	}
	return items, nil
}

// resolveOutlineNode resolves one pending outline node to a dictionary,
// enforcing node uniqueness. Non-dictionary or unresolvable nodes are recorded
// in sink and skipped.
func resolveOutlineNode(
	r *parser.Reader,
	obj parser.PdfObject,
	visited *outlineVisitState,
	sink *issueSink,
) (*parser.Dictionary, bool) {
	switch v := obj.(type) {
	case *parser.IndirectReference:
		if v == nil || v.Number <= 0 {
			sink.add(issueSkippedEntry, "outline", 0, 0, "outline item has an invalid reference, skipped")
			return nil, false
		}
		if _, seen := visited.refs[v.Number]; seen {
			sink.add(issueCycleOrDuplicate, "outline", 0, v.Number, "outline item referenced more than once, skipped")
			return nil, false
		}
		visited.refs[v.Number] = struct{}{}
		resolved, err := r.GetObject(v.Number)
		if err != nil {
			sink.add(issueUnresolvedReference, "outline", 0, v.Number, "outline item could not be resolved, skipped")
			return nil, false
		}
		dict, ok := resolved.(*parser.Dictionary)
		if !ok || dict == nil {
			sink.add(issueSkippedEntry, "outline", 0, v.Number, "outline item is not a dictionary, skipped")
			return nil, false
		}
		return markOutlineDict(dict, visited, sink)
	case *parser.Dictionary:
		if v == nil {
			return nil, false
		}
		return markOutlineDict(v, visited, sink)
	default:
		sink.add(issueSkippedEntry, "outline", 0, 0, "outline item is not a dictionary, skipped")
		return nil, false
	}
}

func markOutlineDict(dict *parser.Dictionary, visited *outlineVisitState, sink *issueSink) (*parser.Dictionary, bool) {
	if _, seen := visited.dicts[dict]; seen {
		sink.add(issueCycleOrDuplicate, "outline", 0, 0, "outline item referenced more than once, skipped")
		return nil, false
	}
	visited.dicts[dict] = struct{}{}
	return dict, true
}
