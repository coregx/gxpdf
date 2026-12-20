package parser

import (
	"fmt"
	"log/slog"

	"github.com/coregx/gxpdf/logging"
)

// maxPageTreeDepth bounds the nesting of /Pages nodes.
//
// ISO 32000-1 §7.7.3 sets no limit, but conforming writers produce shallow,
// balanced trees (a few levels even for very large documents). A hostile or
// corrupted file can chain nodes arbitrarily deep; anything below this depth
// is skipped instead of being followed.
const maxPageTreeDepth = 256

// pageIndex is the flattened, document-ordered list of page (leaf) dictionaries.
//
// It is built once per Reader from the page tree and is the single source of
// truth for page lookup and page count. The tree is untrusted input, so the
// walk is iterative (no recursion) and tolerates:
//   - cycles and repeated nodes (a node reachable twice is visited once),
//   - excessive depth (see maxPageTreeDepth),
//   - unresolvable or malformed kids.
//
// Offending nodes are skipped and logged; the remaining pages stay usable.
// The declared /Count is not trusted: a page count must not be inflated by a
// single integer in the file.
type pageIndex struct {
	pages []*Dictionary
	// objNums holds the indirect object number of each page (0 for a direct
	// page dictionary). Parallel to pages; used to resolve destinations that
	// name a page by reference.
	objNums []int
	// issues records every structural anomaly encountered while walking the
	// page tree (skipped or duplicate nodes, depth limit, /Count mismatch).
	// Tolerant readers log and continue; document validation reports them.
	issues []PageTreeIssue
}

// PageTreeIssueKind classifies a structural page tree anomaly.
type PageTreeIssueKind string

// Page tree issue kinds.
const (
	PageTreeIssueCountMismatch   PageTreeIssueKind = "count-mismatch"
	PageTreeIssueDuplicateNode   PageTreeIssueKind = "duplicate-node"
	PageTreeIssueUnresolvableKid PageTreeIssueKind = "unresolvable-kid"
	PageTreeIssueMissingKids     PageTreeIssueKind = "missing-kids"
	PageTreeIssueDepthLimit      PageTreeIssueKind = "depth-limit"
	PageTreeIssueUnexpectedType  PageTreeIssueKind = "unexpected-type"
)

// PageTreeIssue is one structural anomaly found while walking the page tree.
type PageTreeIssue struct {
	Kind      PageTreeIssueKind
	ObjectNum int // object number of the offending node (0 for direct nodes)
	Message   string
}

// pageTreeWalker carries the state of one page tree traversal.
type pageTreeWalker struct {
	r *Reader

	// Node identity: indirect nodes by object number, direct (inline) nodes by
	// pointer. A node seen twice is either a cycle or a duplicate kid; both are
	// skipped so the walk is bounded by the number of distinct nodes.
	visitedRefs  map[int]struct{}
	visitedDicts map[*Dictionary]struct{}

	pages   []*Dictionary
	objNums []int
	issues  []PageTreeIssue
}

// pageTreeFrame is one /Pages node whose /Kids are being visited.
type pageTreeFrame struct {
	kids  *Array
	next  int
	depth int
}

// buildPageIndex walks the page tree rooted at r.pages in document order.
func (r *Reader) buildPageIndex() *pageIndex {
	w := &pageTreeWalker{
		r:            r,
		visitedRefs:  make(map[int]struct{}),
		visitedDicts: make(map[*Dictionary]struct{}),
	}
	if r.pagesRootRef > 0 {
		w.visitedRefs[r.pagesRootRef] = struct{}{}
	}
	w.visitedDicts[r.pages] = struct{}{}

	var stack []pageTreeFrame
	if kids := w.kidsOf(r.pages, r.pagesRootRef); kids != nil {
		stack = append(stack, pageTreeFrame{kids: kids, depth: 1})
	}

	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		if top.next >= top.kids.Len() {
			stack = stack[:len(stack)-1]
			continue
		}
		kidObj := top.kids.Get(top.next)
		top.next++
		depth := top.depth

		node, objNum, ok := w.resolveKid(kidObj)
		if !ok {
			continue
		}

		switch classifyPageTreeNode(node) {
		case pageTreeLeaf:
			w.pages = append(w.pages, node)
			w.objNums = append(w.objNums, objNum)
		case pageTreeIntermediate:
			if depth >= maxPageTreeDepth {
				w.warn(PageTreeIssueDepthLimit, "page tree too deep, subtree skipped", objNum, slog.Int("depth", depth))
				continue
			}
			if kids := w.kidsOf(node, objNum); kids != nil {
				stack = append(stack, pageTreeFrame{kids: kids, depth: depth + 1})
			}
		default:
			w.warn(PageTreeIssueUnexpectedType, "page tree node has unexpected /Type, skipped", objNum)
		}
	}

	return &pageIndex{pages: w.pages, objNums: w.objNums, issues: w.issues}
}

// PageTreeIssues returns the structural issues recorded while walking the
// page tree (skipped/duplicate/depth-limited nodes, /Count mismatch).
//
// The page tree is walked once per Reader; later calls return the same issues.
// It returns an error when the reader has no loaded page tree.
func (r *Reader) PageTreeIssues() ([]PageTreeIssue, error) {
	idx, err := r.pageIndexOrBuild()
	if err != nil {
		return nil, err
	}
	out := make([]PageTreeIssue, len(idx.issues))
	copy(out, idx.issues)
	return out, nil
}

// PageObjectNumber returns the indirect object number of the page at the
// 0-based index. It returns 0 for a page stored directly in the page tree,
// and an error when the index is out of range.
func (r *Reader) PageObjectNumber(pageNum int) (int, error) {
	idx, err := r.pageIndexOrBuild()
	if err != nil {
		return 0, err
	}
	if pageNum < 0 || pageNum >= len(idx.objNums) {
		return 0, fmt.Errorf("page index %d out of range (0-%d)", pageNum, len(idx.objNums)-1)
	}
	return idx.objNums[pageNum], nil
}

// resolveKid resolves one /Kids entry and enforces node uniqueness.
// It returns the node, its object number (0 for direct nodes) and whether the
// node should be visited.
func (w *pageTreeWalker) resolveKid(kidObj PdfObject) (*Dictionary, int, bool) {
	objNum := 0
	if ref, ok := kidObj.(*IndirectReference); ok {
		objNum = ref.Number
		if _, seen := w.visitedRefs[objNum]; seen {
			w.warn(PageTreeIssueDuplicateNode, "page tree node referenced more than once (cycle or duplicate), skipped", objNum)
			return nil, objNum, false
		}
		w.visitedRefs[objNum] = struct{}{}
	}

	node, err := w.r.resolveDictionary(kidObj)
	if err != nil {
		w.warn(PageTreeIssueUnresolvableKid, "page tree kid could not be resolved, skipped", objNum, slog.String("error", err.Error()))
		return nil, objNum, false
	}
	if _, seen := w.visitedDicts[node]; seen {
		w.warn(PageTreeIssueDuplicateNode, "page tree node referenced more than once (cycle or duplicate), skipped", objNum)
		return nil, objNum, false
	}
	w.visitedDicts[node] = struct{}{}
	return node, objNum, true
}

// kidsOf resolves the /Kids array of an intermediate node.
func (w *pageTreeWalker) kidsOf(node *Dictionary, objNum int) *Array {
	kidsObj := node.Get("Kids")
	if kidsObj == nil {
		w.warn(PageTreeIssueMissingKids, "pages node missing /Kids, skipped", objNum)
		return nil
	}
	kids, err := w.r.resolveArray(kidsObj)
	if err != nil {
		w.warn(PageTreeIssueUnresolvableKid, "pages node /Kids could not be resolved, skipped", objNum, slog.String("error", err.Error()))
		return nil
	}
	return kids
}

func (w *pageTreeWalker) warn(kind PageTreeIssueKind, msg string, objNum int, attrs ...any) {
	w.issues = append(w.issues, PageTreeIssue{Kind: kind, ObjectNum: objNum, Message: msg})
	args := append([]any{slog.Int("object", objNum), slog.String("file", w.r.filename)}, attrs...)
	logging.Logger().Warn(msg, args...)
}

// pageTreeNodeKind classifies a page tree node.
type pageTreeNodeKind int

const (
	pageTreeInvalid pageTreeNodeKind = iota
	pageTreeLeaf
	pageTreeIntermediate
)

// classifyPageTreeNode decides whether a node is a page or a /Pages node.
//
// /Type is required by the specification but is missing in some real-world
// files; in that case the presence of /Kids decides. A node with an explicit
// but foreign /Type (e.g. /Font) is invalid.
func classifyPageTreeNode(node *Dictionary) pageTreeNodeKind {
	if typeName := node.GetName("Type"); typeName != nil {
		switch typeName.Value() {
		case nodeTypePage:
			return pageTreeLeaf
		case nodeTypePages:
			return pageTreeIntermediate
		default:
			return pageTreeInvalid
		}
	}
	if node.Get("Kids") != nil {
		return pageTreeIntermediate
	}
	return pageTreeLeaf
}

// pageIndexOrBuild returns the page index, building it on first use.
// Safe for concurrent use.
func (r *Reader) pageIndexOrBuild() (*pageIndex, error) {
	if r.pages == nil {
		return nil, fmt.Errorf("pages not loaded (call Open first)")
	}
	r.pageIndexOnce.Do(func() {
		r.pageIdx = r.buildPageIndex()
		declared := r.pages.GetInteger("Count")
		if countObj := r.pages.Get("Count"); countObj != nil {
			if ref, ok := countObj.(*IndirectReference); ok {
				if resolved, err := r.GetObject(ref.Number); err == nil {
					if integer, ok := resolved.(*Integer); ok {
						declared = integer.Value()
					}
				}
			}
		}
		if declared != int64(len(r.pageIdx.pages)) {
			const msg = "page tree /Count does not match the number of pages found"
			r.pageIdx.issues = append(r.pageIdx.issues, PageTreeIssue{
				Kind:      PageTreeIssueCountMismatch,
				ObjectNum: r.pagesRootRef,
				Message:   msg,
			})
			logging.Logger().Warn(msg,
				slog.Int64("declared", declared),
				slog.Int("found", len(r.pageIdx.pages)),
				slog.String("file", r.filename))
		}
	})
	return r.pageIdx, nil
}
