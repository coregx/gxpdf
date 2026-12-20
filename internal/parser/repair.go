package parser

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strconv"

	"github.com/coregx/gxpdf/logging"
)

const (
	// maxRepairScanBytes bounds the tail of the file scanned for candidate
	// cross-reference sections during opt-in repair.
	maxRepairScanBytes = 4 << 20
	// maxRepairCandidates bounds the number of candidate offsets tried.
	maxRepairCandidates = 64
	// maxRepairHeaderBacktrack bounds how far before a /XRef marker the
	// enclosing "N G obj" header is searched for.
	maxRepairHeaderBacktrack = 4096
)

type repairCandidate struct {
	offset        int64 // offset relative to the %PDF- header
	fromStartXRef bool  // referenced by a startxref marker in the scan tail
}

// repairXRef attempts to relocate the cross-reference section after the normal
// startxref/xref path failed. It scans a bounded tail of the file for startxref
// offsets, classic xref tables and xref-stream objects, validates each
// candidate with a strict, recovery-free parser, and adopts the newest
// structurally valid section. It never reconstructs objects from raw object
// headers.
func (r *Reader) repairXRef(password string) error {
	candidates := r.findRepairCandidates()
	if len(candidates) == 0 {
		return fmt.Errorf("no cross-reference candidates found")
	}
	for _, cand := range candidates {
		trial, ok := r.tryRepairCandidate(password, cand.offset)
		if !ok {
			continue
		}
		r.xrefTable = trial.xrefTable
		r.trailer = trial.trailer
		r.catalog = nil
		r.pages = nil
		r.pagesRootRef = 0
		r.objectCache = make(map[int]PdfObject)
		r.objStmCache = make(map[int]map[int]PdfObject)
		r.objStmFailures = nil
		r.decryptor = nil
		r.encryptObjNum = 0
		r.repaired = true
		r.startXRef = cand.offset
		logging.Logger().Warn("repaired PDF: adopted cross-reference section",
			slog.Int64("offset", cand.offset),
			slog.String("file", r.filename))
		return nil
	}
	return fmt.Errorf("no structurally valid cross-reference section found (%d candidates tried)", len(candidates))
}

// tryRepairCandidate validates one candidate offset on a fresh strict reader.
// The candidate is valid only when the xref chain parses, the document opens
// its catalog and page tree without lenient object recovery, and at least one
// page is reachable.
func (r *Reader) tryRepairCandidate(password string, offset int64) (*Reader, bool) {
	if offset < 0 || offset+r.headerOffset >= r.fileSize {
		return nil, false
	}
	trial := &Reader{
		src:          r.src,
		fileSize:     r.fileSize,
		filename:     r.filename,
		version:      r.version,
		headerOffset: r.headerOffset,
		objectCache:  make(map[int]PdfObject),
		objStmCache:  make(map[int]map[int]PdfObject),
		strict:       true,
	}
	if err := trial.parseXRefAndTrailer(offset); err != nil {
		return nil, false
	}
	if trial.trailer == nil {
		return nil, false
	}
	if err := trial.initDecryption(password); err != nil {
		return nil, false
	}
	if err := trial.loadCatalog(); err != nil {
		return nil, false
	}
	if _, err := trial.GetPageCount(); err != nil {
		return nil, false
	}
	return trial, true
}

// findRepairCandidates scans a bounded tail of the file (newest bytes first)
// for startxref offsets, classic xref table headers and xref-stream objects.
// Candidates referenced by a startxref marker are tried before raw scan
// matches; within each class newer offsets are tried first.
func (r *Reader) findRepairCandidates() []repairCandidate {
	buf, base, err := r.readRepairTail()
	if err != nil {
		return nil
	}
	fromMarkers := make(map[int64]struct{})
	raw := make(map[int64]struct{})

	add := func(offset int64, set map[int64]struct{}) {
		if offset < 0 || len(set) >= maxRepairCandidates {
			return
		}
		abs := offset + r.headerOffset
		if abs < 0 || abs >= r.fileSize {
			return
		}
		set[offset] = struct{}{}
	}

	scanBackward := func(needle []byte, visit func(idx int)) {
		end := len(buf)
		for visited := 0; visited < maxRepairCandidates*2 && end > 0; visited++ {
			idx := bytes.LastIndex(buf[:end], needle)
			if idx < 0 {
				return
			}
			visit(idx)
			end = idx
		}
	}

	// 1. startxref markers: parse the numeric offset that follows.
	scanBackward([]byte("startxref"), func(idx int) {
		after := idx + len("startxref")
		if offset, ok := parseRepairOffset(buf[after:]); ok {
			add(offset, fromMarkers)
		}
	})

	// 2. Classic xref tables: the xref keyword at a token boundary.
	scanBackward([]byte("xref"), func(idx int) {
		if idx > 0 && !isPDFWhitespace(buf[idx-1]) {
			return
		}
		if idx == 0 && base > 0 {
			return
		}
		after := idx + len("xref")
		if after < len(buf) && !isPDFWhitespace(buf[after]) {
			return
		}
		add(base+int64(idx)-r.headerOffset, raw)
	})

	// 3. Xref stream objects: encode /XRef in their dictionary; walk back to
	// the enclosing "N G obj" header and try that offset.
	scanBackward([]byte("/XRef"), func(idx int) {
		if headerStart, ok := findObjectHeaderStart(buf, idx); ok {
			add(base+int64(headerStart)-r.headerOffset, raw)
		}
	})

	candidates := make([]repairCandidate, 0, len(fromMarkers)+len(raw))
	for off := range fromMarkers {
		candidates = append(candidates, repairCandidate{offset: off, fromStartXRef: true})
	}
	for off := range raw {
		if _, dup := fromMarkers[off]; dup {
			continue
		}
		candidates = append(candidates, repairCandidate{offset: off})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].fromStartXRef != candidates[j].fromStartXRef {
			return candidates[i].fromStartXRef
		}
		return candidates[i].offset > candidates[j].offset
	})
	if len(candidates) > maxRepairCandidates {
		candidates = candidates[:maxRepairCandidates]
	}
	return candidates
}

func (r *Reader) readRepairTail() ([]byte, int64, error) {
	if r.src == nil || r.fileSize <= 0 {
		return nil, 0, fmt.Errorf("no PDF data")
	}
	start := r.fileSize - maxRepairScanBytes
	if start < 0 {
		start = 0
	}
	size := int(r.fileSize - start)
	if _, err := r.src.Seek(start, io.SeekStart); err != nil {
		return nil, 0, fmt.Errorf("seek repair tail: %w", err)
	}
	buf := make([]byte, size)
	n, err := io.ReadFull(r.src, buf)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return nil, 0, fmt.Errorf("read repair tail: %w", err)
	}
	return buf[:n], start, nil
}

// parseRepairOffset parses the decimal offset following a startxref keyword.
func parseRepairOffset(b []byte) (int64, bool) {
	i := 0
	for i < len(b) && isPDFWhitespace(b[i]) {
		i++
	}
	start := i
	for i < len(b) && b[i] >= '0' && b[i] <= '9' {
		i++
	}
	if i == start {
		return 0, false
	}
	if i < len(b) && !isPDFWhitespace(b[i]) && b[i] != '%' {
		return 0, false
	}
	value, err := strconv.ParseInt(string(b[start:i]), 10, 64)
	if err != nil {
		return 0, false
	}
	return value, true
}

// findObjectHeaderStart walks back from before to the start of the nearest
// "N G obj" header and returns its index in buf.
func findObjectHeaderStart(buf []byte, before int) (int, bool) {
	limit := before - maxRepairHeaderBacktrack
	if limit < 0 {
		limit = 0
	}
	end := before
	for {
		idx := bytes.LastIndex(buf[limit:end], []byte("obj"))
		if idx < 0 {
			return 0, false
		}
		idx += limit
		if start, ok := parseObjectHeaderBefore(buf, idx); ok {
			return start, true
		}
		end = idx
	}
}

// parseObjectHeaderBefore parses "N G obj" ending at objIdx (the index of the
// 'o' in "obj") and returns the index of the first digit of N.
func parseObjectHeaderBefore(buf []byte, objIdx int) (int, bool) {
	after := objIdx + 3
	if after < len(buf) && !isPDFWhitespace(buf[after]) && !isPDFDelimiter(buf[after]) {
		return 0, false
	}
	if objIdx == 0 || !isPDFWhitespace(buf[objIdx-1]) {
		return 0, false
	}
	j := objIdx
	for j > 0 && isPDFWhitespace(buf[j-1]) {
		j--
	}
	genEnd := j
	for j > 0 && buf[j-1] >= '0' && buf[j-1] <= '9' {
		j--
	}
	if j == genEnd || j == 0 || !isPDFWhitespace(buf[j-1]) {
		return 0, false
	}
	for j > 0 && isPDFWhitespace(buf[j-1]) {
		j--
	}
	numEnd := j
	for j > 0 && buf[j-1] >= '0' && buf[j-1] <= '9' {
		j--
	}
	if j == numEnd {
		return 0, false
	}
	if objIdx-j > 64 {
		return 0, false
	}
	if j > 0 && !isPDFWhitespace(buf[j-1]) {
		return 0, false
	}
	return j, true
}

func isPDFDelimiter(b byte) bool {
	switch b {
	case '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	default:
		return false
	}
}
