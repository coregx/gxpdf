package extractor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/coregx/gxpdf/internal/parser"
	"github.com/coregx/gxpdf/logging"
)

// filterFlateDecode is the PDF filter name for zlib/deflate compression.
const filterFlateDecode = "FlateDecode"

// glyphMergeGapFactor is the maximum gap between two adjacent TextElements,
// expressed as a multiple of the font size, that is still treated as
// intra-word spacing rather than a word boundary.
//
// wkhtmltopdf and similar generators emit one Tj per glyph with explicit Td
// kerning moves. The per-glyph advance distances are typically in the range
// 0.3–0.9 × fontSize. We use 1.5 × fontSize as the merge threshold so that
// normal kerning and slight CID tracking are absorbed, while genuine inter-word
// gaps (which are usually ≥ 2 × fontSize for body text) remain as separate
// elements.
const glyphMergeGapFactor = 1.5

// wordSpaceGapFactor is the minimum gap between two adjacent TextElements,
// expressed as a multiple of the font size, above which a space character is
// inserted when assembling the final text string from a slice of TextElements.
//
// This constant is exported for use by the assembleText helper and is kept in
// sync with the merge threshold: a gap that was too large to merge is treated
// as a word boundary and receives a space.
const wordSpaceGapFactor = 1.0

// preciseGlyphGapFactor is used when the PDF provides authoritative font
// widths. Exact widths let us preserve real word gaps without the generous
// tolerance required by the legacy estimated-width path.
const preciseGlyphGapFactor = 0.2

// maxXObjectDepth limits Form XObject nesting.
//
// In practice, shipping-label PDFs produced by TCPDF use at most 2 levels of
// nesting. Cycles are handled separately (see TextExtractor.activeForms); the
// depth limit only bounds legitimate-looking but absurdly deep nesting.
const maxXObjectDepth = 8

// maxFormInvocationsPerPage bounds the total number of Form XObject
// invocations (Do operators, across all nesting levels) on one page.
//
// Cycle detection alone does not bound the work: an acyclic graph in which a
// Form invokes another Form ten times, which invokes a third ten times, and so
// on, expands to 10^8 invocations within maxXObjectDepth from a file of a few
// hundred bytes. Real documents stay several orders of magnitude below this
// limit even when every symbol on a map or drawing is a Form; repeated
// invocations are cheap because parsed Form content is cached per page.
const maxFormInvocationsPerPage = 100_000

// maxFormOperatorsPerPage bounds the operators run inside Form XObjects on one
// page, across all invocations. maxFormInvocationsPerPage bounds how often
// Forms run, not what a run costs: a Form of a few thousand operators,
// reached through a few nested Forms that each invoke the next ten times,
// runs its operators up to that many times from a file of a few kilobytes.
// Across the reference corpus (898 files, 4,666 pages) a page runs at most
// 105,680 operators in Forms.
const maxFormOperatorsPerPage = 10_000_000

// maxTextElementsPerPage bounds the text runs extracted from one page. The
// decode limit lets a content stream reach 64 MiB, room for over ten million
// text-showing operators, and every run is kept in memory with its geometry
// until the page is done. Across the reference corpus a page has at most
// 36,845 runs.
const maxTextElementsPerPage = 500_000

// ErrResourceLimitExceeded is returned when content exceeds a processing
// limit that protects against maliciously crafted or corrupted documents. It
// is parser.ErrResourceLimitExceeded, so parser and extractor limits share one
// sentinel.
var ErrResourceLimitExceeded = parser.ErrResourceLimitExceeded

// TextExtractor extracts text with positional information from PDF pages.
//
// The extractor processes PDF content streams and interprets text operators
// to extract text along with its X,Y coordinates. This is critical for
// table extraction, as we need to know where each piece of text is located.
//
// Text Extraction Process:
//  1. Get page's content stream(s)
//  2. Decode stream (handle FlateDecode, etc.)
//  3. Parse content operators
//  4. Track text state (font, position, matrix)
//  5. Extract text with coordinates when text showing operators are encountered
//  6. Decode glyph bytes to Unicode using font CMap/encoding
//  7. Recurse into Form XObjects (Do operator) for nested content
//
// Reference: PDF 1.7 specification, Sections 9.4 (Text Objects), 8.8.1 (Form XObjects).
type TextExtractor struct {
	reader         *parser.Reader
	ctx            context.Context
	textState      *TextState
	elements       []*TextElement
	fontDecoders   map[string]*FontDecoder // fontName -> FontDecoder
	fontMetrics    map[string]*fontMetrics // fontName -> glyph widths
	fontCache      map[*parser.Dictionary]loadedFont
	fontCacheLoads int
	pageResources  *parser.Dictionary // Current page resources
	ctm            Matrix             // Current transformation matrix

	graphicsStateStack []textExtractorGraphicsState

	// resourceStack holds the saved resource context across Form XObject calls.
	// Each Do operator pushes the current resources; on return they are restored.
	resourceStack []*parser.Dictionary

	// xobjectDepth is the current Form XObject recursion depth.
	// It is incremented on every Do call and decremented on return.
	xobjectDepth int

	// Per-page Form XObject state (reset by ExtractFromPage).
	//
	// activeForms holds the Forms currently executing (the Do call stack).
	// Re-entering one of them is a cycle: no conforming reader can render it,
	// so the nested invocation is skipped.
	activeForms map[*parser.Stream]struct{}
	// formOperators caches each Form's parsed content (nil if it could not
	// be decoded or parsed), so repeated invocations are not re-decoded.
	formOperators map[*parser.Stream][]*Operator
	// formInvocations counts Form invocations; see maxFormInvocationsPerPage.
	formInvocations int
	// formOperatorsRun counts operators run inside Forms; see
	// maxFormOperatorsPerPage.
	formOperatorsRun int
	// formOperatorLimit and textElementLimit replace maxFormOperatorsPerPage
	// and maxTextElementsPerPage when nonzero, so tests can reach them.
	formOperatorLimit int
	textElementLimit  int
	// cycleLogged ensures a cyclic Form graph is logged once per page.
	cycleLogged bool
	// limitErr is set when a processing limit is hit; processing of the page
	// stops and ExtractFromPage returns it.
	limitErr error
}

type textExtractorGraphicsState struct {
	ctm        Matrix
	fontName   string
	fontSize   float64
	charSpace  float64
	wordSpace  float64
	horizScale float64
	leading    float64
	rise       float64
}

type loadedFont struct {
	decoder *FontDecoder
	metrics *fontMetrics
}

func (te *TextExtractor) currentGraphicsState() textExtractorGraphicsState {
	return textExtractorGraphicsState{
		ctm:        te.ctm,
		fontName:   te.textState.FontName,
		fontSize:   te.textState.FontSize,
		charSpace:  te.textState.CharSpace,
		wordSpace:  te.textState.WordSpace,
		horizScale: te.textState.HorizScale,
		leading:    te.textState.Leading,
		rise:       te.textState.Rise,
	}
}

func (te *TextExtractor) restoreGraphicsState(state textExtractorGraphicsState) {
	te.ctm = state.ctm
	te.textState.FontName = state.fontName
	te.textState.FontSize = state.fontSize
	te.textState.CharSpace = state.charSpace
	te.textState.WordSpace = state.wordSpace
	te.textState.HorizScale = state.horizScale
	te.textState.Leading = state.leading
	te.textState.Rise = state.rise
}

// NewTextExtractor creates a new TextExtractor for the given PDF reader.
func NewTextExtractor(reader *parser.Reader) *TextExtractor {
	return NewTextExtractorWithContext(reader, context.Background())
}

// NewTextExtractorWithContext creates a TextExtractor whose stream decoding
// observes ctx.
func NewTextExtractorWithContext(reader *parser.Reader, ctx context.Context) *TextExtractor {
	return &TextExtractor{
		reader:        reader,
		ctx:           contextOrBackground(ctx),
		textState:     NewTextState(),
		elements:      []*TextElement{},
		fontDecoders:  make(map[string]*FontDecoder),
		fontMetrics:   make(map[string]*fontMetrics),
		fontCache:     make(map[*parser.Dictionary]loadedFont),
		ctm:           Identity(),
		activeForms:   make(map[*parser.Stream]struct{}),
		formOperators: make(map[*parser.Stream][]*Operator),
	}
}

// ExtractFromPage extracts all text elements from the specified page.
//
// Page numbers are 0-based (first page is 0).
//
// Returns a slice of TextElements with position information, or error if extraction fails.
func (te *TextExtractor) ExtractFromPage(pageNum int) ([]*TextElement, error) {
	return te.extractFromPage(pageNum, nil)
}

// ExtractForTables runs the text pass first and optionally replays its root
// operators for graphics. Separate errors preserve the callers' stage labels.
func (te *TextExtractor) ExtractForTables(pageNum int, includeGraphics bool) (text []*TextElement, graphics []*GraphicsElement, textErr, graphicsErr error) {
	if !includeGraphics {
		text, textErr = te.ExtractFromPage(pageNum)
		return text, nil, textErr, nil
	}

	// Both passes read the same page stream with the same decode limits. Keep
	// its operators local to this call. Both passes must treat operands as
	// read-only. Nested Forms belong to the text pass.
	var operators []*Operator
	text, textErr = te.extractFromPage(pageNum, &operators)
	if textErr != nil {
		return nil, nil, textErr, nil
	}
	gp := NewGraphicsParserWithContext(te.reader, te.ctx)
	graphics, graphicsErr = gp.parseOperators(operators)
	if graphicsErr != nil {
		return nil, nil, nil, graphicsErr
	}
	return text, graphics, nil, nil
}

func (te *TextExtractor) extractFromPage(pageNum int, root *[]*Operator) ([]*TextElement, error) {
	if err := contextOrBackground(te.ctx).Err(); err != nil {
		return nil, err
	}
	// Reset state
	te.elements = []*TextElement{}
	te.textState = NewTextState()
	te.fontDecoders = make(map[string]*FontDecoder)
	te.fontMetrics = make(map[string]*fontMetrics)
	te.fontCache = make(map[*parser.Dictionary]loadedFont)
	te.fontCacheLoads = 0
	te.ctm = Identity()
	te.graphicsStateStack = nil
	te.activeForms = make(map[*parser.Stream]struct{})
	te.formOperators = make(map[*parser.Stream][]*Operator)
	te.formInvocations = 0
	te.formOperatorsRun = 0
	te.cycleLogged = false
	te.limitErr = nil

	// Get page
	page, err := te.reader.GetPageWithContext(te.ctx, pageNum)
	if err != nil {
		return nil, fmt.Errorf("failed to get page %d: %w", pageNum, err)
	}

	// Store page resources for font loading
	te.pageResources = te.getPageResources(page)

	// Get content stream(s)
	contentData, err := te.getPageContent(page)
	if err != nil {
		return nil, fmt.Errorf("failed to get page content: %w", err)
	}

	// If no content, return empty list
	if len(contentData) == 0 {
		return []*TextElement{}, nil
	}

	// Parse content stream operators
	contentParser := NewContentParser(contentData)
	var queue textQueue
	var operators []*Operator
	if root == nil {
		operators, err = contentParser.parseOperators(&queue)
	} else {
		operators, err = contentParser.ParseOperators()
	}
	if err != nil {
		return nil, fmt.Errorf("failed to parse content stream: %w", err)
	}

	// Process operators to extract text
	te.processOperators(operators)
	if queue.first != nil && te.limitErr == nil {
		te.processQueue(queue.first)
	}
	if te.limitErr != nil {
		// Callers add the (1-based) page number to the message.
		return nil, te.limitErr
	}
	if err := contextOrBackground(te.ctx).Err(); err != nil {
		return nil, err
	}

	// Merge per-glyph TextElements that belong to the same word.
	//
	// Generators such as wkhtmltopdf emit one Tj operator per glyph with
	// explicit Td kerning moves between them. This produces one TextElement
	// per character, which causes callers that concatenate elements with
	// separating spaces to produce "D O M I C I L I O" instead of
	// "DOMICILIO". mergeAdjacentElements collapses runs of same-line,
	// positionally-adjacent elements into single word-level TextElements.
	te.elements = mergeAdjacentElements(te.elements)
	if root != nil {
		*root = operators
	}

	return te.elements, nil
}

// mergeAdjacentElements collapses per-glyph TextElements into word-level runs.
//
// PDF generators such as wkhtmltopdf (used by Andreani shipping labels) emit
// each glyph as a separate Tj operator preceded by a Td kern move:
//
//	325.9 -63 Td <0001> Tj
//	7.17  0   Td <0002> Tj   ← next glyph, ~7 pts to the right
//	7.58  0   Td <0003> Tj
//
// This creates one TextElement per character. When callers concatenate
// elements with a separating space they produce "D O M I C I L I O"
// instead of "DOMICILIO".
//
// Extracted elements are compared along their transformed baselines, so scale,
// rotation, reflection, and shear do not change line or gap classification.
// Manually constructed legacy elements without affine metadata retain the
// established horizontal axis-aligned behavior.
//
// Merged elements receive the concatenated text and the union of the painted
// page-space envelopes. Elements separated by a larger gap are kept distinct
// (word boundary) so that word-spacing logic in callers remains correct.
//
// This operation is idempotent: running it on already-merged output is a no-op.
func mergeAdjacentElements(elements []*TextElement) []*TextElement {
	if len(elements) == 0 {
		return elements
	}

	merged := make([]*TextElement, 0, len(elements))
	current := elements[0]
	// texts holds the texts of the run that current covers once it has more
	// than one element. They are joined once, when the run is committed:
	// joining at every merge copied the run so far each time, which is
	// quadratic in the length of the run, and one run may hold every glyph of
	// a page.
	var texts []string
	commit := func() {
		if len(texts) > 0 {
			current.Text = strings.Join(texts, "")
			texts = texts[:0]
		}
		merged = append(merged, current)
	}

	for _, next := range elements[1:] {
		// Determine whether 'next' should be merged into 'current'.
		if canMerge(current, next) {
			if len(texts) == 0 {
				texts = append(texts, current.Text)
				// Copy once on the first merge. Later glyphs extend the same run
				// without changing any input element or its baseline.
				run := *current
				if run.flow != nil {
					flow := *run.flow
					run.flow = &flow
				}
				current = &run
			}
			texts = append(texts, next.Text)
			extendTextRun(current, next)
		} else {
			// Word boundary — commit the current run and start a new one.
			commit()
			current = next
		}
	}

	// Commit the last run.
	commit()
	return merged
}

// canMerge reports whether two TextElements should be merged into one run.
func canMerge(a, b *TextElement) bool {
	// Same font is required — different fonts signal a formatting change.
	if a.FontName != b.FontName {
		return false
	}

	// Same approximate font size (allow 0.5 pt tolerance for rounding).
	const fontSizeTol = 0.5
	if a.FontSize-b.FontSize > fontSizeTol || b.FontSize-a.FontSize > fontSizeTol {
		return false
	}
	if sameLine, forward, gap, threshold, ok := affineTextRelation(a, b); ok {
		if !sameLine || !forward {
			return false
		}
		factor := glyphMergeGapFactor
		if a.preciseWidth && b.preciseWidth {
			factor = preciseGlyphGapFactor
		}
		return gap <= threshold*factor
	}

	// Same line: Y coordinates must be within half the font height.
	lineToleranceY := a.Height * 0.5
	if lineToleranceY < 1.0 {
		lineToleranceY = 1.0
	}
	dy := a.Y - b.Y
	if dy < 0 {
		dy = -dy
	}
	if dy > lineToleranceY {
		return false
	}

	// 'b' must start to the right of 'a' (left-to-right flow).
	if b.X < a.X {
		return false
	}

	// Gap between right edge of 'a' and left edge of 'b'.
	gap := b.X - (a.X + a.Width)

	// Negative gap means the elements overlap — that is normal for CID fonts
	// whose width estimate is a rough heuristic. Treat overlap as merge-eligible.
	if gap <= 0 {
		return true
	}

	// Positive gap: merge only if the gap is within the intra-word threshold.
	thresholdFactor := glyphMergeGapFactor
	if a.preciseWidth && b.preciseWidth {
		thresholdFactor = preciseGlyphGapFactor
	}
	threshold := a.FontSize * thresholdFactor
	return gap <= threshold
}

// extendTextRun updates only the private run and its private baseline.
// Compute both far edges before moving the origin.
func extendTextRun(a, b *TextElement) {
	minX := math.Min(a.Left(), b.Left())
	minY := math.Min(a.Bottom(), b.Bottom())
	maxX := math.Max(a.Right(), b.Right())
	maxY := math.Max(a.Top(), b.Top())
	a.X, a.Y, a.Width, a.Height = minX, minY, maxX-minX, maxY-minY
	a.preciseWidth = a.preciseWidth && b.preciseWidth
	if a.flow != nil && b.flow != nil {
		a.flow.endX, a.flow.endY = b.flow.endX, b.flow.endY
		a.flow.lineHeight = math.Max(a.flow.lineHeight, b.flow.lineHeight)
	} else {
		a.flow = nil
	}
}

// affineTextRelation compares two runs in transformed baseline space. The
// final bool is false for manually constructed legacy elements.
func affineTextRelation(a, b *TextElement) (sameLine, forward bool, gap, em float64, ok bool) {
	if a == nil || b == nil || a.flow == nil || b.flow == nil {
		return false, false, 0, 0, false
	}
	directionDot := a.flow.directionX*b.flow.directionX + a.flow.directionY*b.flow.directionY
	if directionDot < 0.995 {
		return false, false, 0, a.flow.emAdvance, true
	}
	deltaStartX := b.flow.originX - a.flow.originX
	deltaStartY := b.flow.originY - a.flow.originY
	alongStart := deltaStartX*a.flow.directionX + deltaStartY*a.flow.directionY
	crossStart := math.Abs(deltaStartX*(-a.flow.directionY) + deltaStartY*a.flow.directionX)
	lineTolerance := math.Max(a.flow.lineHeight, b.flow.lineHeight) * 0.5
	if lineTolerance < 0.25 {
		lineTolerance = 0.25
	}
	deltaEndX := b.flow.originX - a.flow.endX
	deltaEndY := b.flow.originY - a.flow.endY
	gap = deltaEndX*a.flow.directionX + deltaEndY*a.flow.directionY
	return crossStart <= lineTolerance, alongStart >= -lineTolerance, gap, a.flow.emAdvance, true
}

// AssembleText converts a slice of TextElements into a readable string.
//
// Extracted runs use transformed baseline geometry for line and word-gap
// decisions. Legacy elements without affine metadata retain the axis-aligned
// FontSize-based behavior.
//
// This function is used by the public API (document.go / page.go) and is
// exported so that table-extraction consumers can apply the same logic.
func AssembleText(elements []*TextElement) string {
	if len(elements) == 0 {
		return ""
	}

	var sb strings.Builder
	sb.Grow(len(elements) * 4) // rough pre-allocation
	var prev *TextElement
	prevText := ""

	for _, curr := range elements {
		if curr == nil || curr.Text == "" {
			continue
		}
		if prev == nil {
			sb.WriteString(curr.Text)
			prev, prevText = curr, curr.Text
			continue
		}

		separator := byte(0)
		if sameLine, forward, gap, threshold, ok := affineTextRelation(prev, curr); ok {
			if !sameLine || !forward {
				separator = '\n'
			} else {
				factor := wordSpaceGapFactor
				if prev.preciseWidth && curr.preciseWidth {
					factor = preciseGlyphGapFactor
				}
				if gap > threshold*factor {
					separator = ' '
				}
			}
			appendTextRun(&sb, separator, prevText, curr.Text)
			prev, prevText = curr, curr.Text
			continue
		}

		// Detect line break (different Y).
		lineToleranceY := prev.Height * 0.5
		if lineToleranceY < 1.0 {
			lineToleranceY = 1.0
		}
		dy := prev.Y - curr.Y
		if dy < 0 {
			dy = -dy
		}
		if dy > lineToleranceY {
			appendTextRun(&sb, '\n', prevText, curr.Text)
			prev, prevText = curr, curr.Text
			continue
		}

		// Same line: decide whether a space is needed.
		gap := curr.X - (prev.X + prev.Width)
		gapFactor := wordSpaceGapFactor
		if prev.preciseWidth && curr.preciseWidth {
			gapFactor = preciseGlyphGapFactor
		}
		if gap > prev.FontSize*gapFactor {
			separator = ' '
		}
		appendTextRun(&sb, separator, prevText, curr.Text)
		prev, prevText = curr, curr.Text
	}

	return sb.String()
}

// appendTextRun inserts a synthetic separator only when neither adjacent run
// already supplies boundary whitespace. PDF text strings may retain explicit
// spaces even when geometry also indicates a word or line gap.
func appendTextRun(sb *strings.Builder, separator byte, previous, current string) {
	if sb.Len() > 0 && separator != 0 {
		hasBoundary := hasTrailingWhitespace(previous) || hasLeadingWhitespace(current)
		if separator == '\n' {
			hasBoundary = hasTrailingLineBreak(previous) || hasLeadingLineBreak(current)
		}
		if !hasBoundary {
			sb.WriteByte(separator)
		}
	}
	sb.WriteString(current)
}

func hasLeadingLineBreak(text string) bool {
	for _, r := range text {
		if isLineBreakRune(r) {
			return true
		}
		if !unicode.IsSpace(r) {
			return false
		}
	}
	return false
}

func hasTrailingLineBreak(text string) bool {
	for len(text) > 0 {
		r, size := utf8.DecodeLastRuneInString(text)
		if isLineBreakRune(r) {
			return true
		}
		if !unicode.IsSpace(r) {
			return false
		}
		text = text[:len(text)-size]
	}
	return false
}

// isLineBreakRune reports the Unicode line-boundary controls recognized by
// AssembleText. In addition to CR/LF, Unicode defines NEL, line separator, and
// paragraph separator as explicit line breaks; a synthetic newline beside any
// of them would duplicate an existing boundary.
func isLineBreakRune(r rune) bool {
	switch r {
	case '\n', '\r', '\u0085', '\u2028', '\u2029':
		return true
	default:
		return false
	}
}

func hasLeadingWhitespace(text string) bool {
	for _, r := range text {
		return unicode.IsSpace(r)
	}
	return false
}

func hasTrailingWhitespace(text string) bool {
	if text == "" {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(text)
	return unicode.IsSpace(r)
}

// getPageContent returns the decoded content of page (see pageContent).
func (te *TextExtractor) getPageContent(page *parser.Dictionary) ([]byte, error) {
	return pageContent(te.ctx, te.reader, page)
}

// decodeStream delegates to the parser's canonical bounded filter pipeline.
func (te *TextExtractor) decodeStream(stream *parser.Stream) ([]byte, error) {
	return stream.DecodeWithContext(contextOrBackground(te.ctx), parser.DefaultStreamDecodeOptions())
}

// processOperator processes a single content stream operator.
//
// This is the heart of text extraction - it interprets text operators
// and updates text state or extracts text elements.
//
// Reference: PDF 1.7 specification, Section 9.4 (Text Objects).
//
//nolint:cyclop,funlen,gocognit,gocyclo // Text operator processing inherently requires many cases
func (te *TextExtractor) processOperator(op *Operator) {
	switch op.Name {
	// Graphics state operators (Section 8.4.2). Text coordinates are expressed
	// in the current user space, so page/Form transformations must be applied.
	case "q":
		te.graphicsStateStack = append(te.graphicsStateStack, te.currentGraphicsState())

	case "Q":
		if n := len(te.graphicsStateStack); n > 0 {
			saved := te.graphicsStateStack[n-1]
			te.graphicsStateStack = te.graphicsStateStack[:n-1]
			te.restoreGraphicsState(saved)
		}

	case "cm":
		if len(op.Operands) >= 6 {
			values := [6]*float64{}
			for i := range values {
				values[i] = getNumber(op.Operands[i])
			}
			if values[0] != nil && values[1] != nil && values[2] != nil &&
				values[3] != nil && values[4] != nil && values[5] != nil {
				operand := NewMatrix(*values[0], *values[1], *values[2], *values[3], *values[4], *values[5])
				// Text geometry maps glyph space outward through each enclosing
				// transform, so append this local operand to the accumulated CTM.
				combined := te.ctm.Multiply(operand)
				if operand.isFinite() && combined.isFinite() {
					te.ctm = combined
				}
			}
		}

	// Text object delimiters (Section 9.4.1)
	case "BT": // Begin text
		te.textState.Reset()

	case "ET": // End text
		// Text object complete - nothing to do

	// Text state operators (Section 9.3)
	case "Tc": // Set character spacing
		if len(op.Operands) >= 1 {
			if num := getNumber(op.Operands[0]); num != nil {
				te.textState.CharSpace = *num
			}
		}

	case "Tw": // Set word spacing
		if len(op.Operands) >= 1 {
			if num := getNumber(op.Operands[0]); num != nil {
				te.textState.WordSpace = *num
			}
		}

	case "Tz": // Set horizontal scaling
		if len(op.Operands) >= 1 {
			if num := getNumber(op.Operands[0]); num != nil {
				te.textState.HorizScale = *num
			}
		}

	case "TL": // Set text leading
		if len(op.Operands) >= 1 {
			if num := getNumber(op.Operands[0]); num != nil {
				te.textState.Leading = *num
			}
		}

	case "Tf": // Set font and size
		if len(op.Operands) >= 2 {
			if name, ok := op.Operands[0].(*parser.Name); ok {
				te.textState.FontName = name.Value()
				// Load font decoder for this font (lazy loading)
				te.loadFontDecoder(name.Value())
			}
			if num := getNumber(op.Operands[1]); num != nil {
				te.textState.FontSize = *num
			}
		}

	case "Tr": // Set text rendering mode
		// Not needed for text extraction (affects appearance only)

	case "Ts": // Set text rise
		if len(op.Operands) >= 1 {
			if num := getNumber(op.Operands[0]); num != nil {
				te.textState.Rise = *num
			}
		}

	// Text positioning operators (Section 9.4.2)
	case "Td": // Move text position
		if len(op.Operands) >= 2 {
			tx := getNumber(op.Operands[0])
			ty := getNumber(op.Operands[1])
			if tx != nil && ty != nil {
				te.textState.Translate(*tx, *ty)
			}
		}

	case "TD": // Move text position and set leading
		if len(op.Operands) >= 2 {
			tx := getNumber(op.Operands[0])
			ty := getNumber(op.Operands[1])
			if tx != nil && ty != nil {
				te.textState.TranslateSetLeading(*tx, *ty)
			}
		}

	case "Tm": // Set text matrix
		if len(op.Operands) >= 6 {
			a := getNumber(op.Operands[0])
			b := getNumber(op.Operands[1])
			c := getNumber(op.Operands[2])
			d := getNumber(op.Operands[3])
			e := getNumber(op.Operands[4])
			f := getNumber(op.Operands[5])
			if a != nil && b != nil && c != nil && d != nil && e != nil && f != nil {
				te.textState.SetTextMatrix(*a, *b, *c, *d, *e, *f)
			}
		}

	case "T*": // Move to start of next line
		te.textState.MoveToNextLine()

	// Text showing operators (Section 9.4.3)
	case "Tj": // Show text string
		if len(op.Operands) >= 1 {
			if str, ok := op.Operands[0].(*parser.String); ok {
				// Use Bytes() to get raw glyph bytes without UTF-8 conversion
				te.addTextBytes(str.Bytes())
			}
		}

	case "TJ": // Show text with individual glyph positioning
		if len(op.Operands) >= 1 {
			if arr, ok := op.Operands[0].(*parser.Array); ok {
				te.processTextArray(arr)
			}
		}

	case "'": // Move to next line and show text
		te.textState.MoveToNextLine()
		if len(op.Operands) >= 1 {
			if str, ok := op.Operands[0].(*parser.String); ok {
				te.addTextBytes(str.Bytes())
			}
		}

	case "\"": // Set word/char spacing, move to next line, show text
		if len(op.Operands) >= 3 {
			if aw := getNumber(op.Operands[0]); aw != nil {
				te.textState.WordSpace = *aw
			}
			if ac := getNumber(op.Operands[1]); ac != nil {
				te.textState.CharSpace = *ac
			}
			te.textState.MoveToNextLine()
			if str, ok := op.Operands[2].(*parser.String); ok {
				te.addTextBytes(str.Bytes())
			}
		}

	case "Do": // Invoke named XObject (Section 8.8)
		// Form XObjects may contain text. We recurse into them so that PDFs
		// that place all page content inside XObjects (e.g. TCPDF shipping
		// labels) are extracted correctly.
		if len(op.Operands) >= 1 {
			if name, ok := op.Operands[0].(*parser.Name); ok {
				te.processFormXObject(name.Value())
			}
		}
	}
}

// addTextBytes adds text from raw glyph bytes to the extracted elements.
//
// This creates a TextElement with the current position from the text matrix.
// The text is decoded from glyph bytes to Unicode using the current font's CMap/encoding.
func (te *TextExtractor) addTextBytes(glyphBytes []byte) {
	if len(glyphBytes) == 0 || te.limitErr != nil {
		return
	}
	if limit := limitOrDefault(te.textElementLimit, maxTextElementsPerPage); len(te.elements) >= limit {
		te.limitErr = fmt.Errorf("%w: more than %d text runs on the page", ErrResourceLimitExceeded, limit)
		return
	}

	// Decode glyph bytes to Unicode text
	decodedText := te.decodeTextBytes(glyphBytes)

	advance, width, precise := te.measureGlyphBytes(glyphBytes)
	x, y, width, height, effectiveFontSize, flow, finite := te.transformedTextGeometry(width)
	if !finite {
		return
	}
	if !allFiniteNumbers(x, y, width, height, effectiveFontSize, advance) {
		return
	}

	// Create text element with decoded text
	elem := NewTextElement(decodedText, x, y, width, height, te.textState.FontName, effectiveFontSize)
	elem.preciseWidth = precise
	elem.flow = flow
	te.elements = append(te.elements, elem)

	// Advance text position
	te.textState.AdvanceX(advance)
}

// transformedTextGeometry maps the four painted text-space corners through
// the text matrix and accumulated graphics CTM exactly once. It returns the
// public axis-aligned page-space envelope and private affine baseline geometry.
func (te *TextExtractor) transformedTextGeometry(width float64) (
	float64, float64, float64, float64, float64, *textFlowGeometry, bool,
) {
	coordinateMatrix := te.ctm.Multiply(te.textState.Tm)
	bottom := te.textState.Rise
	top := bottom + te.textState.FontSize
	points := [4][2]float64{{0, bottom}, {width, bottom}, {0, top}, {width, top}}

	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	for _, point := range points {
		x, y := coordinateMatrix.Transform(point[0], point[1])
		minX = math.Min(minX, x)
		minY = math.Min(minY, y)
		maxX = math.Max(maxX, x)
		maxY = math.Max(maxY, y)
	}

	baseX, baseY := coordinateMatrix.Transform(0, bottom)
	topX, topY := coordinateMatrix.Transform(0, top)
	effectiveFontSize := math.Hypot(topX-baseX, topY-baseY)
	endX, endY := coordinateMatrix.Transform(width, bottom)
	flowUnit := 1.0
	if te.textState.HorizScale < 0 {
		flowUnit = -1
	}
	unitX, unitY := coordinateMatrix.Transform(flowUnit, bottom)
	directionX, directionY := unitX-baseX, unitY-baseY
	baselineScale := math.Hypot(directionX, directionY)
	if baselineScale > 0 {
		directionX, directionY = directionX/baselineScale, directionY/baselineScale
	}
	lineHeight := math.Abs((topX-baseX)*(-directionY) + (topY-baseY)*directionX)
	emAdvance := math.Abs(te.textState.FontSize * baselineScale * te.textState.HorizScale / 100)

	resultWidth, resultHeight := maxX-minX, maxY-minY
	if baselineScale == 0 || !allFiniteNumbers(
		minX, minY, resultWidth, resultHeight, effectiveFontSize,
		baseX, baseY, endX, endY, directionX, directionY, lineHeight, emAdvance,
	) {
		return 0, 0, 0, 0, 0, nil, false
	}
	flow := &textFlowGeometry{
		originX: baseX, originY: baseY, endX: endX, endY: endY,
		directionX: directionX, directionY: directionY,
		emAdvance: emAdvance, lineHeight: lineHeight,
	}
	return minX, minY, resultWidth, resultHeight, effectiveFontSize, flow, true
}

// processTextArray processes a TJ array with positioning adjustments.
//
// The TJ operator takes an array that can contain:
//   - Strings: Text to show
//   - Numbers: Position adjustments (negative values move text forward)
//
// Example: [(Hello) -250 (World)] shows "Hello", moves forward 250 units, shows "World"
//
// Reference: PDF 1.7 specification, Section 9.4.3 (Text Showing Operators).
func (te *TextExtractor) processTextArray(arr *parser.Array) {
	for i := 0; i < arr.Len(); i++ {
		item := arr.Get(i)
		if item == nil {
			continue
		}

		switch obj := item.(type) {
		case *parser.String:
			// Text string - add it
			te.addTextBytes(obj.Bytes())

		case *parser.Integer, *parser.Real:
			// Position adjustment
			if num := getNumber(obj); num != nil {
				// Negative values move forward, positive values move backward
				// The unit is 1/1000 of a text space unit
				adjustment := -*num / 1000.0 * te.textState.FontSize * (te.textState.HorizScale / 100.0)
				te.textState.AdvanceX(adjustment)
			}
		}
	}
}

// processFormXObject processes a Form XObject referenced by a Do operator.
//
// TCPDF and similar PDF generators place all content (text, graphics) inside
// Form XObjects rather than directly in the page content stream. The Do operator
// invokes such objects by name. We recurse into them to extract their text.
//
// Execution model:
//  1. Look up the named XObject in the current resource context (pageResources).
//  2. Verify it is a Form XObject (/Subtype /Form).
//  3. Push the current resources onto the stack and replace them with the
//     XObject's own /Resources (if any), so font lookups use the correct context.
//  4. Parse and process the XObject's content stream operators.
//  5. Pop the saved resources to restore the caller's context.
//
// Bounds (the Form graph is untrusted input):
//   - cycles: a Form that is already executing is not re-entered;
//   - nesting: at most maxXObjectDepth levels;
//   - total work: at most maxFormInvocationsPerPage invocations and
//     maxFormOperatorsPerPage operators run in Forms per page, after which
//     te.limitErr is set and processing of the page stops.
//
// Reference: PDF 1.7 specification, Section 8.8.1 (Form XObjects).
//
//nolint:cyclop // XObject resolution requires several type-assertion branches
func (te *TextExtractor) processFormXObject(xobjName string) {
	if te.limitErr != nil || te.xobjectDepth >= maxXObjectDepth {
		return
	}

	// Resolve the XObject dictionary from the current resource context
	xobjectStream := te.resolveXObject(xobjName)
	if xobjectStream == nil {
		return
	}

	// Only handle Form XObjects (/Subtype /Form)
	subtypeObj := xobjectStream.Dictionary().Get("Subtype")
	if subtypeName, ok := subtypeObj.(*parser.Name); !ok || subtypeName.Value() != "Form" {
		return
	}

	// A Form that is already on the Do call stack would recurse into itself.
	if _, active := te.activeForms[xobjectStream]; active {
		if !te.cycleLogged {
			te.cycleLogged = true
			logging.Logger().Warn("cyclic Form XObject invocation skipped",
				slog.String("name", xobjName), slog.Int("depth", te.xobjectDepth))
		}
		return
	}

	te.formInvocations++
	if te.formInvocations > maxFormInvocationsPerPage {
		te.limitErr = fmt.Errorf("%w: more than %d Form XObject invocations",
			ErrResourceLimitExceeded, maxFormInvocationsPerPage)
		return
	}

	operators := te.formContent(xobjectStream)
	if len(operators) == 0 {
		return
	}

	te.activeForms[xobjectStream] = struct{}{}
	defer delete(te.activeForms, xobjectStream)

	formMatrix, validMatrix := te.getFormMatrix(xobjectStream)
	if !validMatrix {
		return
	}
	// The Form matrix maps Form space into its caller's current user space.
	combinedCTM := te.ctm.Multiply(formMatrix)
	if !combinedCTM.isFinite() {
		return
	}

	// Push current resources and switch to XObject's resources (if present)
	savedResources := te.pageResources
	savedGraphicsState := te.currentGraphicsState()
	savedFontDecoders := te.fontDecoders
	savedFontMetrics := te.fontMetrics
	// Form graphics state is isolated from its caller. Malformed content with
	// an unmatched Q must not pop a q that belongs to the page or parent Form.
	savedGraphicsStateStack := te.graphicsStateStack
	te.graphicsStateStack = nil
	te.resourceStack = append(te.resourceStack, savedResources)
	te.xobjectDepth++

	xobjResources := te.getXObjectResources(xobjectStream)
	if xobjResources != nil {
		te.pageResources = xobjResources
		// Resource names are local to their dictionary. A page and two Forms may
		// all define /F1 as different fonts, so decoder and metric caches must
		// follow the same scope as pageResources.
		te.fontDecoders = make(map[string]*FontDecoder)
		te.fontMetrics = make(map[string]*fontMetrics)
	}
	te.ctm = combinedCTM

	te.processOperators(operators)

	// Restore saved resources and depth counter
	te.xobjectDepth--
	te.restoreGraphicsState(savedGraphicsState)
	te.graphicsStateStack = savedGraphicsStateStack
	if xobjResources != nil {
		te.fontDecoders = savedFontDecoders
		te.fontMetrics = savedFontMetrics
	}
	if len(te.resourceStack) > 0 {
		te.pageResources = te.resourceStack[len(te.resourceStack)-1]
		te.resourceStack = te.resourceStack[:len(te.resourceStack)-1]
	} else {
		te.pageResources = savedResources
	}
}

// processOperators runs content operators until they are exhausted, a
// processing limit is hit, or the context is cancelled. Page and Form content
// both run through here. A limit error is never replaced: ExtractFromPage
// reports limitErr before checking the context.
func (te *TextExtractor) processOperators(operators []*Operator) {
	ctx := contextOrBackground(te.ctx)
	for _, op := range operators {
		if te.limitErr != nil || ctx.Err() != nil {
			return
		}
		if te.xobjectDepth > 0 {
			te.formOperatorsRun++
			if limit := limitOrDefault(te.formOperatorLimit, maxFormOperatorsPerPage); te.formOperatorsRun > limit {
				te.limitErr = fmt.Errorf("%w: more than %d operators run in Form XObjects",
					ErrResourceLimitExceeded, limit)
				return
			}
		}
		te.processOperator(op)
	}
}

// limitOrDefault returns limit, or def when limit is zero.
func limitOrDefault(limit, def int) int {
	if limit == 0 {
		return def
	}
	return limit
}

// formContent returns the parsed content of a Form XObject, decoding and
// parsing it only on first use within the page. A Form that cannot be decoded
// or parsed yields nil (and is not retried), except that a processing limit hit
// while decoding or parsing it is kept in limitErr, so the page fails instead
// of silently losing the Form's content. A decode limit can be
// ErrStreamDecodeLimit or a resource limit from resolving the stream's /Filter
// or /DecodeParms (for example the object stream decode depth).
func (te *TextExtractor) formContent(form *parser.Stream) []*Operator {
	if operators, cached := te.formOperators[form]; cached {
		return operators
	}
	var operators []*Operator
	data, err := te.decodeStream(form)
	if err != nil {
		if te.limitErr == nil && (errors.Is(err, parser.ErrStreamDecodeLimit) || errors.Is(err, ErrResourceLimitExceeded)) {
			if errors.Is(err, ErrResourceLimitExceeded) {
				te.limitErr = fmt.Errorf("Form XObject content: %w", err)
			} else {
				te.limitErr = fmt.Errorf("%w: Form XObject content: %w", ErrResourceLimitExceeded, err)
			}
		}
	} else if len(data) > 0 {
		parsed, err := NewContentParser(data).ParseOperators()
		switch {
		case err == nil:
			operators = parsed
		case errors.Is(err, ErrResourceLimitExceeded) && te.limitErr == nil:
			te.limitErr = err
		}
	}
	te.formOperators[form] = operators
	return operators
}

// getFormMatrix resolves a Form XObject's optional /Matrix entry.
func (te *TextExtractor) getFormMatrix(stream *parser.Stream) (Matrix, bool) {
	matrixObj := stream.Dictionary().Get("Matrix")
	if matrixObj == nil {
		return Identity(), true
	}
	if ref, ok := matrixObj.(*parser.IndirectReference); ok {
		resolved, err := te.reader.GetObjectWithContext(te.ctx, ref.Number)
		if err != nil {
			return Matrix{}, false
		}
		matrixObj = resolved
	}
	arr, ok := matrixObj.(*parser.Array)
	if !ok || arr.Len() != 6 {
		return Matrix{}, false
	}
	values := [6]float64{}
	for i := range values {
		num := getNumber(arr.Get(i))
		if num == nil {
			return Matrix{}, false
		}
		values[i] = *num
	}
	matrix := NewMatrix(values[0], values[1], values[2], values[3], values[4], values[5])
	return matrix, matrix.isFinite()
}

func allFiniteNumbers(values ...float64) bool {
	for _, value := range values {
		if !isFiniteNumber(value) {
			return false
		}
	}
	return true
}

// resolveXObject looks up a named XObject from the current pageResources and
// returns the resolved Stream, or nil if not found or not a stream.
func (te *TextExtractor) resolveXObject(name string) *parser.Stream {
	if te.pageResources == nil {
		return nil
	}

	xobjDictObj := te.pageResources.Get("XObject")
	if xobjDictObj == nil {
		return nil
	}

	// Resolve indirect reference
	if ref, ok := xobjDictObj.(*parser.IndirectReference); ok {
		resolved, err := te.reader.GetObjectWithContext(te.ctx, ref.Number)
		if err != nil {
			return nil
		}
		xobjDictObj = resolved
	}

	xobjDict, ok := xobjDictObj.(*parser.Dictionary)
	if !ok {
		return nil
	}

	// Look up the specific XObject by name
	xobj := xobjDict.Get(name)
	if xobj == nil {
		return nil
	}

	// Resolve indirect reference to the XObject itself
	if ref, ok := xobj.(*parser.IndirectReference); ok {
		resolved, err := te.reader.GetObjectWithContext(te.ctx, ref.Number)
		if err != nil {
			return nil
		}
		xobj = resolved
	}

	stream, _ := xobj.(*parser.Stream)
	return stream
}

// getXObjectResources extracts the /Resources dictionary from a Form XObject stream.
//
// Form XObjects may declare their own font and other resource dictionaries.
// When they do, those resources take precedence for the duration of the XObject.
// Returns nil when the XObject has no /Resources entry.
func (te *TextExtractor) getXObjectResources(stream *parser.Stream) *parser.Dictionary {
	resourcesObj := stream.Dictionary().Get("Resources")
	if resourcesObj == nil {
		return nil
	}

	if ref, ok := resourcesObj.(*parser.IndirectReference); ok {
		resolved, err := te.reader.GetObjectWithContext(te.ctx, ref.Number)
		if err != nil {
			return nil
		}
		resourcesObj = resolved
	}

	dict, _ := resourcesObj.(*parser.Dictionary)
	return dict
}

// getNumber extracts a numeric value from a PDF object.
//
// Returns nil if the object is not a number.
func getNumber(obj parser.PdfObject) *float64 {
	switch v := obj.(type) {
	case *parser.Integer:
		val := float64(v.Value())
		return &val
	case *parser.Real:
		val := v.Value()
		return &val
	default:
		return nil
	}
}

// getPageResources retrieves the Resources dictionary from a page.
//
// Resources can be inherited from parent nodes in the page tree,
// so we need to traverse up the tree if not found on the page itself.
//
// Reference: PDF 1.7 specification, Section 7.7.3.4 (Page Objects).
func (te *TextExtractor) getPageResources(page *parser.Dictionary) *parser.Dictionary {
	// Try to get Resources from page
	resourcesObj := page.Get("Resources")
	if resourcesObj != nil {
		// Resolve if it's an indirect reference
		if ref, ok := resourcesObj.(*parser.IndirectReference); ok {
			resolved, err := te.reader.GetObjectWithContext(te.ctx, ref.Number)
			if err == nil {
				if dict, ok := resolved.(*parser.Dictionary); ok {
					return dict
				}
			}
		}
		// Direct dictionary
		if dict, ok := resourcesObj.(*parser.Dictionary); ok {
			return dict
		}
	}

	// Resources not found or not a dictionary - return empty dictionary
	return parser.NewDictionary()
}

// loadFontDecoder loads the font decoder for the given font name.
//
// This method:
//  1. Looks up the font in the page's Resources/Font dictionary
//  2. Extracts the ToUnicode CMap stream (if present)
//  3. Parses the CMap to build a glyph-to-Unicode mapping table
//  4. Creates a FontDecoder for this font
//  5. Caches the decoder for reuse
//
// If the font cannot be loaded or has no ToUnicode CMap, we create
// a default decoder that will use fallback encoding (Latin-1).
func (te *TextExtractor) loadFontDecoder(fontName string) {
	if _, exists := te.fontDecoders[fontName]; exists {
		// fontDecoders contains bindings for the current Resources dictionary,
		// not a page-global name cache. Entering a Form with its own Resources
		// replaces this map and restores it on return, so an existing local name
		// already identifies the correct font for this scope. Cross-scope reuse
		// happens below through fontCache, keyed by resolved dictionary identity.
		return
	}

	fontDict := te.resolveFontDictionary(fontName)
	if fontDict == nil {
		te.fontDecoders[fontName] = NewFontDecoder(nil, "", false)
		return
	}
	if te.fontCache == nil {
		te.fontCache = make(map[*parser.Dictionary]loadedFont)
	}

	// Resource names such as /F1 are local aliases. Cache by the resolved font
	// dictionary identity so sibling Forms can use different /F1 fonts while
	// repeated Forms that share a font decode its CMap and widths only once.
	if cached, ok := te.fontCache[fontDict]; ok {
		te.fontDecoders[fontName] = cached.decoder
		te.fontMetrics[fontName] = cached.metrics
		return
	}

	loaded := loadedFont{
		decoder: te.buildFontDecoder(fontDict),
		metrics: te.loadFontMetrics(fontDict),
	}
	te.fontCache[fontDict] = loaded
	te.fontCacheLoads++
	te.fontDecoders[fontName] = loaded.decoder
	te.fontMetrics[fontName] = loaded.metrics
}

func (te *TextExtractor) resolveFontDictionary(fontName string) *parser.Dictionary {
	if te.pageResources == nil {
		return nil
	}
	fontsDict, _ := resolveObject(te.ctx, te.reader, te.pageResources.Get("Font")).(*parser.Dictionary)
	if fontsDict == nil {
		return nil
	}
	fontDict, _ := resolveObject(te.ctx, te.reader, fontsDict.Get(fontName)).(*parser.Dictionary)
	return fontDict
}

func (te *TextExtractor) buildFontDecoder(fontDict *parser.Dictionary) *FontDecoder {

	// Extract encoding name AND Differences array
	encodingName := ""
	var differences map[uint16]string

	if encodingObj := fontDict.Get("Encoding"); encodingObj != nil {
		// Case 1: Encoding is a simple name (e.g., /WinAnsiEncoding)
		if name, ok := encodingObj.(*parser.Name); ok {
			encodingName = name.Value()
		} else {
			// Case 2: Encoding is a dictionary (custom encoding with Differences)
			// Resolve if its an indirect reference
			if ref, ok := encodingObj.(*parser.IndirectReference); ok {
				resolved, err := te.reader.GetObjectWithContext(te.ctx, ref.Number)
				if err == nil {
					encodingObj = resolved
				}
			}

			// Now check if its a dictionary
			if encDict, ok := encodingObj.(*parser.Dictionary); ok {
				// Get BaseEncoding (if specified)
				if baseEnc := encDict.Get("BaseEncoding"); baseEnc != nil {
					if name, ok := baseEnc.(*parser.Name); ok {
						encodingName = name.Value()
					}
				}

				// Parse Differences array (custom glyph mappings)
				differences = te.parseDifferencesArray(encDict)
			}
		}
	}

	// Detect whether this is a composite (Type0) font. Composite fonts use
	// 2-byte character codes and must never be downgraded to 1-byte decoding.
	isType0 := false
	if subtypeObj := fontDict.Get("Subtype"); subtypeObj != nil {
		if subtypeName, ok := subtypeObj.(*parser.Name); ok {
			isType0 = subtypeName.Value() == type0FontSubtype
		}
	}

	// Identity-H/V and composite fonts always use 2-byte glyph codes.
	use2ByteGlyphs := strings.Contains(encodingName, "Identity") || isType0

	// Try to get ToUnicode CMap
	toUnicodeObj := fontDict.Get("ToUnicode")
	if toUnicodeObj == nil {
		// No ToUnicode CMap - check if we have Differences array
		if differences != nil && len(differences) > 0 {
			// Create decoder with custom encoding (Differences array).
			// use2ByteGlyphs is false for simple fonts with Differences.
			return NewFontDecoderWithCustomEncoding(differences, encodingName, false)
		} else {
			// Fallback: create decoder with encoding name only.
			// For Identity-H/V and Type0 fonts, honor 2-byte mode.
			decoder := NewFontDecoder(nil, encodingName, use2ByteGlyphs)
			if isType0 {
				decoder.isCompositeFont = true
			}
			return decoder
		}
	}

	// Resolve ToUnicode stream
	var toUnicodeStream *parser.Stream
	if ref, ok := toUnicodeObj.(*parser.IndirectReference); ok {
		resolved, err := te.reader.GetObjectWithContext(te.ctx, ref.Number)
		if err == nil {
			toUnicodeStream, _ = resolved.(*parser.Stream)
		}
	} else {
		toUnicodeStream, _ = toUnicodeObj.(*parser.Stream)
	}

	if toUnicodeStream == nil {
		// ToUnicode is not a stream - create decoder with encoding only
		decoder := NewFontDecoder(nil, encodingName, use2ByteGlyphs)
		if isType0 {
			decoder.isCompositeFont = true
		}
		return decoder
	}

	// Decode the CMap stream (handle compression)
	cmapData, err := te.decodeStream(toUnicodeStream)
	if err != nil {
		// Failed to decode stream - create decoder with encoding only
		decoder := NewFontDecoder(nil, encodingName, use2ByteGlyphs)
		if isType0 {
			decoder.isCompositeFont = true
		}
		return decoder
	}

	// Parse CMap
	cmap, err := ParseCMapStream(cmapData)
	if err != nil {
		// Failed to parse CMap - create decoder with encoding only
		decoder := NewFontDecoder(nil, encodingName, use2ByteGlyphs)
		if isType0 {
			decoder.isCompositeFont = true
		}
		return decoder
	}

	// When begincodespacerange declared 2-byte codes, honor that even if
	// no Identity encoding name was present (e.g. some CJK fonts).
	if cmap.CodeBytes == 2 {
		use2ByteGlyphs = true
	}

	// Create decoder with CMap
	decoder := NewFontDecoder(cmap, encodingName, use2ByteGlyphs)
	if isType0 {
		decoder.isCompositeFont = true
	}

	// Add Differences array if present (for fonts with custom encoding)
	if differences != nil && len(differences) > 0 {
		customEncoding := buildCustomEncoding(differences)
		decoder.customEncoding = customEncoding
	}

	return decoder
}

// decodeTextBytes decodes glyph bytes to Unicode text using the current font decoder.
//
// This method looks up the decoder for the current font and uses it to
// convert raw glyph bytes (from PDF text operators) to readable Unicode text.
//
// If no decoder is available for the current font, it treats the bytes as Latin-1.
func (te *TextExtractor) decodeTextBytes(glyphBytes []byte) string {
	// Get decoder for current font
	decoder, exists := te.fontDecoders[te.textState.FontName]
	if !exists {
		// No decoder - treat as Latin-1 (fallback)
		return string(glyphBytes)
	}

	// Decode using font decoder (no conversion needed - already []byte)
	return decoder.DecodeString(glyphBytes)
}

// parseDifferencesArray parses the /Differences array from an Encoding dictionary.
//
// The Differences array specifies custom glyph name mappings that override
// the base encoding. The format is (PDF 1.7 Section 9.6.6.1):
//
//	[code1 /name1 /name2 ... codeN /nameN ...]
//
// Example:
//
//	[1 /zero /one /two /three /four /five /six /seven /eight /nine]
//	→ Glyph 1='zero', 2='one', ..., 10='nine'
//
// This is used when a font has custom glyph IDs that don't match standard encodings.
// For example, a font might map digits to non-standard glyph IDs (like 0x01-0x0A
// instead of 0x30-0x39).
//
// Returns: map[glyphID]glyphName
func (te *TextExtractor) parseDifferencesArray(encodingDict *parser.Dictionary) map[uint16]string {
	logger := logging.Logger().With(slog.String("func", "parseDifferencesArray"))

	differences := make(map[uint16]string)

	diffsObj := encodingDict.Get("Differences")
	if diffsObj == nil {
		logger.Debug("No Differences found in encoding dictionary")
		return differences
	}
	logger.Debug("Differences object found", slog.Any("type", diffsObj))

	// Resolve if indirect reference
	if ref, ok := diffsObj.(*parser.IndirectReference); ok {
		resolved, err := te.reader.GetObjectWithContext(te.ctx, ref.Number)
		if err == nil {
			diffsObj = resolved
		} else {
			return differences
		}
	}

	diffsArr, ok := diffsObj.(*parser.Array)
	if !ok {
		return differences
	}

	// Parse array: alternating integers (starting codes) and names (glyph names)
	// Format: [code1 name1 name2 name3 code2 name4 name5 ...]
	var currentCode int
	for i := 0; i < diffsArr.Len(); i++ {
		elem := diffsArr.Get(i)
		if elem == nil {
			continue
		}

		// Check if element is an integer (new starting code)
		if intObj, ok := elem.(*parser.Integer); ok {
			currentCode = int(intObj.Value())
		} else if name, ok := elem.(*parser.Name); ok {
			// Element is a glyph name
			glyphName := name.Value()
			// Remove leading '/' if present (PDF names sometimes include it)
			if len(glyphName) > 0 && glyphName[0] == '/' {
				glyphName = glyphName[1:]
			}
			differences[uint16(currentCode)] = glyphName
			currentCode++
			if currentCode <= 11 { // Log first 10 mappings
				logger.Debug("Mapped glyph",
					slog.Int("code", currentCode-1),
					slog.String("name", glyphName),
				)
			}
		}
	}

	logger.Debug("Finished", slog.Int("total_mappings", len(differences)))
	return differences
}
