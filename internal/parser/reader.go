// Package parser implements PDF document reading and parsing.
package parser

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/coregx/gxpdf/internal/security"
	"github.com/coregx/gxpdf/logging"
)

// Page tree node type constants.
const (
	nodeTypePage  = "Page"
	nodeTypePages = "Pages"
)

// maxXRefChainDepth is the maximum number of /Prev links to follow
// in the cross-reference chain. This prevents infinite loops in
// malformed PDFs with deep or circular /Prev chains.
const maxXRefChainDepth = 100

// Reader reads and parses PDF documents, providing access to document structure.
//
// The Reader ties together all parser components (Lexer, Parser, XRef) to read
// actual PDF files according to PDF 1.7 specification.
//
// PDF File Structure (Section 7.5):
//   - Header: %PDF-X.Y
//   - Body: Indirect objects
//   - Cross-reference table: Object locations
//   - Trailer: Document metadata
//   - startxref: XRef table offset
//   - %%EOF: End of file marker
//
// Thread Safety:
// Reader is thread-safe for concurrent reads using sync.RWMutex for cache
// and sync.Mutex for file access.
// Multiple goroutines can safely call GetObject() simultaneously.
//
// Reference: PDF 1.7 specification, Section 7.5 (File Structure).
type Reader struct {
	// src is the underlying byte source. For file-based readers this wraps *os.File;
	// for in-memory readers (OpenFromBytes) this is *bytes.Reader.
	src io.ReadSeeker
	// closer holds the closer for file-based readers; nil for in-memory readers.
	closer io.Closer
	// fileSize is the total byte length of the PDF data, cached at open time.
	fileSize int64

	filename  string
	version   string
	xrefTable *XRefTable
	trailer   *Dictionary
	catalog   *Dictionary
	pages     *Dictionary

	// pagesRootRef is the object number of the page tree root (0 if direct).
	pagesRootRef int
	// pageIdx is the flattened page tree, built lazily once (see page_tree.go).
	pageIndexOnce sync.Once
	pageIdx       *pageIndex

	// headerOffset is the number of bytes before the %PDF- marker.
	// Some PDFs have leading whitespace that shifts all internal byte offsets.
	// This offset must be added to all file positions read from the PDF.
	headerOffset int64

	// Object cache for resolved indirect references
	// Key: object number, Value: resolved object
	objectCache map[int]PdfObject
	mu          sync.RWMutex

	// Object Stream cache for compressed objects (PDF 1.5+)
	// Key: ObjStm object number, Value: map of contained objects
	objStmCache map[int]map[int]PdfObject

	// objStmFailures records the object streams that could not be loaded
	// (key: ObjStm object number), so that each object they hold does not
	// load them again. Guarded by mu; created on first use.
	objStmFailures map[int]objectStreamFailure

	// File access mutex (for seek and read operations)
	fileMu sync.Mutex

	// decryptor handles per-object decryption for encrypted PDFs.
	// nil for unencrypted PDFs.
	decryptor security.Decryptor

	// encryptObjNum is the object number of the /Encrypt dictionary itself.
	// This object must NOT be decrypted.
	encryptObjNum int

	// strict disables lenient object recovery (off-by-one and nearby-scan).
	// Used while validating repair candidates and for incremental writing.
	strict bool

	// repaired records that opening adopted a relocated cross-reference
	// section because the normal startxref/xref path failed.
	repaired bool

	// recovered records that lenient object recovery was used during reading.
	recovered atomic.Bool

	// startXRef is the byte offset of the newest cross-reference section,
	// relative to the %PDF- header.
	startXRef int64
}

// OpenOptions configures how a PDF is opened.
type OpenOptions struct {
	// Repair enables bounded cross-reference section relocation when the
	// normal startxref/xref path fails (strict opening is the default).
	// Relocation adopts the newest structurally valid classic xref table or
	// xref stream found by scanning a bounded tail of the file; it never
	// reconstructs objects by scanning raw object headers.
	Repair bool

	// Strict disables lenient object recovery (off-by-one and nearby-scan
	// recovery of objects whose parsed number differs from the xref entry).
	// Used by consumers that must not serialize recovered objects.
	Strict bool
}

// Repaired reports whether opening adopted a relocated cross-reference section.
func (r *Reader) Repaired() bool {
	return r.repaired
}

// Recovered reports whether lenient object recovery was used while reading.
func (r *Reader) Recovered() bool {
	return r.recovered.Load()
}

// HeaderOffset returns the number of bytes before the %PDF- header.
func (r *Reader) HeaderOffset() int64 {
	return r.headerOffset
}

// StartXRef returns the byte offset of the newest cross-reference section,
// relative to the %PDF- header.
func (r *Reader) StartXRef() int64 {
	return r.startXRef
}

// FileSize returns the total byte length of the PDF source.
func (r *Reader) FileSize() int64 {
	return r.fileSize
}

// NewReader creates a new PDF document reader.
//
// The filename is stored but the file is not opened until Open() is called.
// This allows for resource management and lazy loading.
func NewReader(filename string) *Reader {
	return &Reader{
		filename:    filename,
		objectCache: make(map[int]PdfObject),
		objStmCache: make(map[int]map[int]PdfObject),
	}
}

// NewReaderFromBytes creates a new PDF reader backed by an in-memory byte slice.
//
// The reader operates entirely in memory — no file I/O is performed.
// Call Open or openWithPassword to parse the document structure.
func NewReaderFromBytes(data []byte) *Reader {
	return &Reader{
		src:         bytes.NewReader(data),
		fileSize:    int64(len(data)),
		objectCache: make(map[int]PdfObject),
		objStmCache: make(map[int]map[int]PdfObject),
	}
}

// Open opens the PDF file and parses its structure.
//
// For encrypted PDFs with an empty user password (the most common case for
// "permissions-only" encryption), Open will transparently decrypt the document.
// For PDFs requiring a non-empty password, use OpenWithPassword.
//
// Steps performed:
//  1. Open file
//  2. Read and validate PDF header
//  3. Find startxref offset
//  4. Parse cross-reference table and trailer
//  5. Initialize decryption (if encrypted)
//  6. Load document catalog
//  7. Load page tree root
//
// Returns error if file cannot be opened or is not a valid PDF.
//
// Reference: PDF 1.7 specification, Section 7.5 (File Structure).
func (r *Reader) Open() error {
	return r.openWithPassword("")
}

// openWithPassword opens the PDF and initializes decryption with the given password.
// For file-based readers (src == nil) this opens the file and caches its size.
// For in-memory readers (src already set) this skips file I/O.
func (r *Reader) openWithPassword(password string) error {
	return r.openWithPasswordOptions(password, OpenOptions{})
}

func (r *Reader) openWithPasswordOptions(password string, opts OpenOptions) error {
	r.strict = opts.Strict
	if r.src == nil {
		// File-based path: open the OS file and record its size.
		file, err := os.Open(r.filename)
		if err != nil {
			return fmt.Errorf("failed to open file: %w", err)
		}
		fi, err := file.Stat()
		if err != nil {
			_ = file.Close()
			return fmt.Errorf("failed to stat file: %w", err)
		}
		r.src = file
		r.closer = file
		r.fileSize = fi.Size()
	}

	// Read and validate header, get offset of leading whitespace
	version, headerOffset, err := r.readHeader()
	if err != nil {
		_ = r.Close()
		return fmt.Errorf("failed to read PDF header: %w", err)
	}
	r.version = version
	r.headerOffset = headerOffset

	// Locate startxref and parse the cross-reference chain. Repair is opt-in.
	startxrefOffset, findErr := r.findStartXRef()
	if findErr != nil {
		findErr = fmt.Errorf("failed to find startxref: %w", findErr)
	} else if xrefErr := r.parseXRefAndTrailer(startxrefOffset); xrefErr != nil {
		findErr = fmt.Errorf("failed to parse xref table: %w", xrefErr)
	} else {
		r.startXRef = startxrefOffset
	}
	if findErr != nil {
		if !opts.Repair {
			_ = r.Close()
			return findErr
		}
		if repairErr := r.repairXRef(password); repairErr != nil {
			_ = r.Close()
			return fmt.Errorf("%w; repair failed: %w", findErr, repairErr)
		}
	}

	// Initialize decryption if the PDF is encrypted
	if err := r.initDecryption(password); err != nil {
		_ = r.Close()
		return fmt.Errorf("encrypted PDF: %w", err)
	}

	// Load catalog
	if err := r.loadCatalog(); err != nil {
		_ = r.Close()
		return fmt.Errorf("failed to load catalog: %w", err)
	}

	return nil
}

// Close closes the PDF file and releases resources.
// For in-memory readers (created via NewReaderFromBytes), Close is a safe no-op.
func (r *Reader) Close() error {
	if r.closer != nil {
		err := r.closer.Close()
		r.closer = nil
		r.src = nil
		return err
	}
	return nil
}

// adjustOffset adds the header offset to a file position read from the PDF.
// PDF internal offsets assume %PDF- is at byte 0, but some files have leading
// whitespace that shifts all content. This method corrects for that shift.
func (r *Reader) adjustOffset(offset int64) int64 {
	return offset + r.headerOffset
}

// maxHeaderSearchSize is the maximum number of bytes to search for the PDF header.
// PDF 1.7 Appendix H.3 specifies that Acrobat viewers require the header to appear
// somewhere within the first 1024 bytes of the file.
const maxHeaderSearchSize = 1024

// readHeader reads and validates the PDF header.
//
// Expected format: %PDF-X.Y (e.g., %PDF-1.7)
//
// The header must appear within the first 1024 bytes of the file, after any
// leading whitespace or UTF-8 BOM. Some PDF generators produce files with
// leading whitespace (tabs, spaces, newlines) or a UTF-8 BOM before the header.
// We allow these prefixes and then verify the file contains %PDF-.
//
// Some PDFs may have binary data after the header to prevent
// misinterpretation as text files.
//
// Returns the PDF version string (e.g., "1.7") and the byte offset of the
// %PDF- marker. The offset is used to adjust all internal file positions,
// since PDF byte offsets are calculated from the %PDF- marker, not from
// the actual start of the file.
//
// Reference: PDF 1.7 specification, Section 7.5.1 (File Header) and Appendix H.3.
func (r *Reader) readHeader() (version string, headerOffset int64, err error) {
	// Seek to start of file
	if _, err := r.src.Seek(0, io.SeekStart); err != nil {
		return "", 0, fmt.Errorf("failed to seek to start: %w", err)
	}

	// Read first 1024 bytes (PDF spec Appendix H.3)
	buf := make([]byte, maxHeaderSearchSize)
	n, err := r.src.Read(buf)
	if err != nil && err != io.EOF {
		return "", 0, fmt.Errorf("failed to read header: %w", err)
	}
	if n == 0 {
		return "", 0, fmt.Errorf("empty file")
	}
	buf = buf[:n]

	// Find %PDF- marker and calculate offset
	const pdfMarker = "%PDF-"
	content := string(buf)
	idx := strings.Index(content, pdfMarker)
	if idx < 0 {
		// Show first 20 bytes for debugging
		preview := content
		if len(preview) > 20 {
			preview = preview[:20]
		}
		return "", 0, fmt.Errorf("invalid PDF header: %q (expected %%PDF-X.Y)", preview)
	}

	// Verify only whitespace (and optional UTF-8 BOM) before the marker
	prefix := content[:idx]
	// Strip UTF-8 BOM if present
	prefix = strings.TrimPrefix(prefix, "\xef\xbb\xbf")
	if strings.TrimLeft(prefix, " \t\r\n") != "" {
		preview := content
		if len(preview) > 20 {
			preview = preview[:20]
		}
		return "", 0, fmt.Errorf("invalid PDF header: %q (expected %%PDF-X.Y)", preview)
	}

	headerOffset = int64(idx)

	// Extract header line (up to first newline)
	header := content[idx:]
	if newlineIdx := strings.IndexAny(header, "\r\n"); newlineIdx > 0 {
		header = header[:newlineIdx]
	}

	// Trim any trailing whitespace from header
	header = strings.TrimSpace(header)

	// Extract version (e.g., "1.7" from "%PDF-1.7")
	version = strings.TrimPrefix(header, pdfMarker)
	if len(version) < 3 {
		return "", 0, fmt.Errorf("invalid PDF version in header: %q", header)
	}

	return version, headerOffset, nil
}

// findStartXRef finds the byte offset of the cross-reference table.
//
// The startxref keyword and offset are located near the end of the file:
//
//	startxref
//	byte_offset
//	%%EOF
//
// According to the PDF spec, this should be within the last 1024 bytes.
// However, some PDFs have trailing garbage (e.g., HTML appended after %%EOF),
// so we use a progressive search strategy:
//  1. First try last 2KB (fast path for normal PDFs)
//  2. If not found, try last 64KB
//  3. If not found, try last 1MB
//  4. If still not found, search the entire file
//
// Returns the byte offset of the xref table.
//
// Reference: PDF 1.7 specification, Section 7.5.5 (File Trailer).
func (r *Reader) findStartXRef() (int64, error) {
	size := r.fileSize
	if size == 0 {
		return 0, fmt.Errorf("file is empty")
	}

	// Progressive search sizes: 2KB, 64KB, 1MB, then entire file
	searchSizes := []int64{2048, 65536, 1048576, size}

	for _, searchSize := range searchSizes {
		if searchSize > size {
			searchSize = size
		}

		offset, found, err := r.searchForStartXRef(size, searchSize)
		if err != nil {
			return 0, err
		}
		if found {
			return offset, nil
		}

		// If we've already searched the whole file, stop
		if searchSize >= size {
			break
		}
	}

	return 0, fmt.Errorf("startxref keyword not found in file")
}

// searchForStartXRef searches for startxref in the last searchSize bytes.
// Returns (offset, found, error).
func (r *Reader) searchForStartXRef(fileSize, searchSize int64) (int64, bool, error) {
	// Seek to search region
	seekPos := fileSize - searchSize
	if seekPos < 0 {
		seekPos = 0
		searchSize = fileSize
	}

	if _, err := r.src.Seek(seekPos, io.SeekStart); err != nil {
		return 0, false, fmt.Errorf("failed to seek to search region: %w", err)
	}

	// Read search region
	buf := make([]byte, searchSize)
	n, err := io.ReadFull(r.src, buf)
	if err != nil && err != io.ErrUnexpectedEOF {
		return 0, false, fmt.Errorf("failed to read search region: %w", err)
	}
	buf = buf[:n]

	// Find last occurrence of "startxref"
	content := string(buf)
	idx := strings.LastIndex(content, "startxref")
	if idx == -1 {
		return 0, false, nil // Not found in this region
	}

	// Parse the offset after "startxref"
	// Format: startxref\n123\n%%EOF (or with \r line endings)
	afterKeyword := content[idx+9:] // Skip "startxref"

	// Normalize line endings: replace \r\n and \r with \n
	afterKeyword = strings.ReplaceAll(afterKeyword, "\r\n", "\n")
	afterKeyword = strings.ReplaceAll(afterKeyword, "\r", "\n")

	// Find the number (skip whitespace)
	lines := strings.Split(afterKeyword, "\n")
	if len(lines) < 2 {
		return 0, false, fmt.Errorf("invalid startxref format: expected offset after keyword")
	}

	// The offset should be in the next non-empty line
	offsetStr := ""
	for _, line := range lines[1:] {
		line = strings.TrimSpace(line)
		if line != "" && line != "%%EOF" {
			offsetStr = line
			break
		}
	}

	if offsetStr == "" {
		return 0, false, fmt.Errorf("startxref offset not found")
	}

	// Parse offset
	startxrefOffset, err := strconv.ParseInt(offsetStr, 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("invalid startxref offset %q: %w", offsetStr, err)
	}

	if startxrefOffset < 0 || startxrefOffset >= fileSize {
		return 0, false, fmt.Errorf("startxref offset %d out of bounds (file size: %d)", startxrefOffset, fileSize)
	}

	return startxrefOffset, true, nil
}

// parseXRefAndTrailer parses the cross-reference chain following /Prev links.
//
// PDF files with incremental updates have multiple xref sections linked via
// /Prev entries in their trailers. Hybrid-reference PDFs (e.g., MS Word)
// also use /XRefStm to point to a supplementary xref stream.
//
// This method follows the entire chain:
//  1. Parse xref section at startxref offset (newest)
//  2. If trailer has /XRefStm, parse supplementary xref stream and merge
//  3. If trailer has /Prev, follow to older xref section and repeat
//  4. Newer entries always take precedence over older ones
//
// The first (newest) trailer provides /Root, /Info, /ID etc.
//
// Reference: PDF 1.7 specification, Section 7.5.4, 7.5.5, 7.5.6, and 7.5.8.
func (r *Reader) parseXRefAndTrailer(offset int64) error {
	masterXRef := NewXRefTable()
	var masterTrailer *Dictionary

	visitedOffsets := make(map[int64]bool)
	currentOffset := offset
	// All sections share one entry budget (maxXRefEntries), so a long chain
	// of sections cannot multiply the per-section work.
	xrefBudget := maxXRefEntries

	for depth := 0; currentOffset >= 0; depth++ {
		// Depth limit check
		if depth >= maxXRefChainDepth {
			return fmt.Errorf("xref chain exceeds maximum depth of %d (possible corruption)", maxXRefChainDepth)
		}

		// Cycle detection
		if visitedOffsets[currentOffset] {
			return fmt.Errorf("xref chain cycle detected at offset %d", currentOffset)
		}
		visitedOffsets[currentOffset] = true

		// Parse single xref section
		localXRef, localTrailer, err := r.parseSingleXRef(currentOffset, &xrefBudget)
		if err != nil {
			return fmt.Errorf("failed to parse xref at offset %d: %w", currentOffset, err)
		}

		// Merge: newer (already in masterXRef) wins over older (localXRef)
		masterXRef.MergeOlder(localXRef)

		// Save first trailer as master (newest trailer has /Root, /Info, etc.)
		if masterTrailer == nil {
			masterTrailer = localTrailer
		}

		// Handle /XRefStm (hybrid-reference PDF)
		if xrefStmOffset := localTrailer.GetInteger("XRefStm"); xrefStmOffset > 0 {
			if !visitedOffsets[xrefStmOffset] {
				visitedOffsets[xrefStmOffset] = true
				stmXRef, _, err := r.parseSingleXRef(xrefStmOffset, &xrefBudget)
				if err != nil {
					return fmt.Errorf("failed to parse /XRefStm at offset %d: %w", xrefStmOffset, err)
				}
				// XRefStm supplements the same revision — merge as older
				masterXRef.MergeOlder(stmXRef)
			}
		}

		// Follow /Prev to older xref section
		if prevOffset := localTrailer.GetInteger("Prev"); prevOffset > 0 {
			currentOffset = prevOffset
		} else {
			currentOffset = -1 // No more /Prev, end of chain
		}
	}

	r.xrefTable = masterXRef
	r.trailer = masterTrailer

	return nil
}

// parseSingleXRef parses a single cross-reference section (table or stream)
// at the given file offset and returns the xref table and trailer dictionary.
// The entries it declares are taken from xrefBudget.
func (r *Reader) parseSingleXRef(offset int64, xrefBudget *int) (*XRefTable, *Dictionary, error) {
	// Adjust offset for any leading whitespace before %PDF- header
	adjustedOffset := r.adjustOffset(offset)

	// Seek to XRef offset
	if _, err := r.src.Seek(adjustedOffset, io.SeekStart); err != nil {
		return nil, nil, fmt.Errorf("failed to seek to xref at offset %d: %w", offset, err)
	}

	// Peek at first few bytes to determine xref type
	peekBuf := make([]byte, 10)
	n, err := r.src.Read(peekBuf)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to peek at xref: %w", err)
	}

	// Seek back to start of xref
	if _, err := r.src.Seek(adjustedOffset, io.SeekStart); err != nil {
		return nil, nil, fmt.Errorf("failed to seek back to xref: %w", err)
	}

	// Check if it's a traditional xref table or xref stream
	isXRefStream := false
	if n >= 4 {
		if peekBuf[0] >= '0' && peekBuf[0] <= '9' {
			isXRefStream = true
		}
	}

	if isXRefStream {
		xrefTable, err := r.parseXRefStream(adjustedOffset, xrefBudget)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to parse xref stream: %w", err)
		}
		return xrefTable, xrefTable.Trailer, nil
	}

	// Parse traditional xref table
	parser := NewParser(r.src)
	parser.xrefBudget = xrefBudget
	xrefTable, err := parser.ParseXRef()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to parse xref table: %w", err)
	}
	return xrefTable, xrefTable.Trailer, nil
}

// parseXRefStream parses a PDF 1.5+ cross-reference stream.
//
// This method handles xref streams by:
//  1. Parsing the stream object header and dictionary using Parser
//  2. Seeking directly to stream data in the file (avoiding lexer buffer issues)
//  3. Reading and decoding the compressed stream data
//  4. Parsing binary xref entries
//
// Reference: PDF 1.7 specification, Section 7.5.8.
func (r *Reader) parseXRefStream(xrefOffset int64, xrefBudget *int) (*XRefTable, error) {
	parser := NewParser(r.src)
	parser.xrefBudget = xrefBudget
	xrefTable, err := parser.ParseXRefStreamWithFileAccess(r.src, xrefOffset)
	if err != nil {
		return nil, err
	}
	return xrefTable, nil
}

// loadCatalog loads the document catalog (root object).
//
// The catalog is the root of the PDF's object hierarchy and contains
// references to all major document structures:
//   - /Pages: Page tree root
//   - /Outlines: Document outline (bookmarks)
//   - /Names: Named destinations
//   - /Metadata: Document metadata
//
// Reference: PDF 1.7 specification, Section 7.7.2 (Document Catalog).
func (r *Reader) loadCatalog() error {
	// Get /Root from trailer
	rootRef := r.trailer.Get("Root")
	if rootRef == nil {
		return fmt.Errorf("trailer missing /Root entry")
	}

	// Resolve catalog
	catalog, err := r.resolveDictionary(rootRef)
	if err != nil {
		return fmt.Errorf("failed to resolve catalog: %w", err)
	}

	// Verify it's a Catalog
	typeObj := catalog.GetName("Type")
	if typeObj != nil && typeObj.Value() != "Catalog" {
		return fmt.Errorf("root object has wrong /Type: %q (expected 'Catalog')", typeObj.Value())
	}

	r.catalog = catalog

	// Load Pages tree root
	pagesRef := catalog.Get("Pages")
	if pagesRef == nil {
		return fmt.Errorf("catalog missing /Pages entry")
	}

	pages, err := r.resolveDictionary(pagesRef)
	if err != nil {
		return fmt.Errorf("failed to resolve pages tree: %w", err)
	}

	// Verify it's a Pages object
	typeObj = pages.GetName("Type")
	if typeObj != nil && typeObj.Value() != "Pages" {
		return fmt.Errorf("pages object has wrong /Type: %q (expected 'Pages')", typeObj.Value())
	}

	r.pages = pages
	if ref, ok := pagesRef.(*IndirectReference); ok {
		r.pagesRootRef = ref.Number
	}

	return nil
}

// GetObject retrieves and resolves an indirect object by number.
//
// The object is looked up in the cross-reference table, loaded from
// the file at the specified offset, and cached for future access.
//
// For PDF 1.5+ compressed objects (stored in Object Streams), the
// method automatically loads and parses the containing ObjStm.
//
// Nested indirect references are automatically resolved.
//
// Thread-safe: Multiple goroutines can call this method concurrently.
//
// Returns error if object is not found or cannot be parsed.
func (r *Reader) GetObject(objectNum int) (PdfObject, error) {
	return r.GetObjectWithContext(context.Background(), objectNum)
}

// GetObjectWithContext retrieves and resolves an indirect object while
// propagating cancellation to any object-stream decoding required to load it.
func (r *Reader) GetObjectWithContext(ctx context.Context, objectNum int) (PdfObject, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Check cache first (read lock)
	r.mu.RLock()
	if obj, ok := r.objectCache[objectNum]; ok {
		r.mu.RUnlock()
		return obj, nil
	}
	r.mu.RUnlock()

	// Get XRef entry
	entry, ok := r.xrefTable.GetEntry(objectNum)
	if !ok {
		return nil, fmt.Errorf("object %d not found in xref table", objectNum)
	}

	// Handle different entry types
	switch entry.Type {
	case XRefEntryInUse:
		// Traditional in-use object
		return r.getInUseObject(objectNum, entry)

	case XRefEntryCompressed:
		// PDF 1.5+ compressed object (in Object Stream)
		return r.getCompressedObjectWithContext(ctx, objectNum, entry)

	case XRefEntryFree:
		return nil, fmt.Errorf("object %d is free (deleted)", objectNum)

	default:
		return nil, fmt.Errorf("object %d has unknown entry type: %s", objectNum, entry.Type)
	}
}

// getInUseObject retrieves a traditional in-use object from the file.
//
// Security note: Lenient parsing for malformed PDFs carries risks. Recovery mode
// may load objects from unexpected locations, which could enable object substitution
// attacks in adversarial PDFs. Security-sensitive consumers should be aware that
// recovered objects bypass strict xref validation.
func (r *Reader) getInUseObject(objectNum int, entry *XRefEntry) (PdfObject, error) {
	indirectObj, err := r.parseObjectAtOffset(entry.Offset)
	if err != nil {
		return nil, fmt.Errorf("failed to parse object %d: %w", objectNum, err)
	}

	// Check for object number mismatch and attempt recovery
	if indirectObj.Number != objectNum {
		// Try recovery strategies for malformed PDFs with incorrect xref entries
		var recoveredObj *IndirectObject
		var recoveryStrategy string

		if !r.strict {
			// Strategy 1: If found object N-1, try offset for object N+1 (off-by-one pattern)
			if indirectObj.Number == objectNum-1 {
				if nextEntry, ok := r.xrefTable.GetEntry(objectNum + 1); ok && nextEntry.Type == XRefEntryInUse {
					if obj, err := r.parseObjectAtOffset(nextEntry.Offset); err == nil && obj.Number == objectNum {
						recoveredObj = obj
						recoveryStrategy = "off-by-one"
					}
				}
			}

			// Strategy 2: Scan nearby (4KB each direction)
			if recoveredObj == nil {
				recoveredObj = r.scanForObject(objectNum, entry.Offset)
				if recoveredObj != nil {
					recoveryStrategy = "nearby-scan"
				}
			}
		}

		if recoveredObj != nil {
			r.recovered.Store(true)
			logging.Logger().Warn("xref recovery: object number mismatch",
				slog.Int("expected", objectNum),
				slog.Int("found", indirectObj.Number),
				slog.Int64("offset", entry.Offset),
				slog.String("strategy", recoveryStrategy))
			indirectObj = recoveredObj
		} else {
			return nil, fmt.Errorf("object number mismatch: expected %d, got %d",
				objectNum, indirectObj.Number)
		}
	} else {
		// Object found at expected offset - validate generation number
		// (PDF 1.7 Section 7.3.10: generation numbers are part of object identity)
		if indirectObj.Generation != entry.Generation {
			return nil, fmt.Errorf("object %d generation mismatch: expected %d, got %d",
				objectNum, entry.Generation, indirectObj.Generation)
		}
	}

	// Get the object (do NOT auto-resolve references to avoid circular refs)
	obj := indirectObj.Object

	// Decrypt the object if the PDF is encrypted (skip the /Encrypt dict itself)
	if r.decryptor != nil && indirectObj.Number != r.encryptObjNum {
		obj = r.decryptParsedObject(obj, indirectObj.Number, indirectObj.Generation)
	}
	if stream, ok := obj.(*Stream); ok {
		stream.setObjectResolver(r.GetObjectWithContext)
	}

	// Cache the object (write lock)
	r.mu.Lock()
	r.objectCache[objectNum] = obj
	r.mu.Unlock()

	return obj, nil
}

// parseObjectAtOffset parses an indirect object at the given file offset.
// The offset is adjusted for any leading whitespace before the %PDF- header.
func (r *Reader) parseObjectAtOffset(offset int64) (*IndirectObject, error) {
	r.fileMu.Lock()
	defer r.fileMu.Unlock()

	if r.src == nil {
		return nil, fmt.Errorf("reader is closed")
	}

	adjustedOffset := r.adjustOffset(offset)
	if _, err := r.src.Seek(adjustedOffset, io.SeekStart); err != nil {
		return nil, fmt.Errorf("failed to seek to offset %d: %w", offset, err)
	}

	parser := NewParser(r.src)
	return parser.ParseIndirectObject()
}

// scanForObject searches for an object with the given number near the specified offset.
// This is used for recovery when xref offsets are incorrect (e.g., off-by-one errors).
func (r *Reader) scanForObject(objectNum int, startOffset int64) *IndirectObject {
	r.fileMu.Lock()
	defer r.fileMu.Unlock()

	// Adjust offset for any leading whitespace before %PDF- header
	adjustedOffset := r.adjustOffset(startOffset)

	// Search pattern: "N 0 obj" where N is the object number
	searchPattern := fmt.Sprintf("%d 0 obj", objectNum)
	searchBytes := []byte(searchPattern)

	// Scan both forward and backward from the offset
	// Limit search to 4KB in each direction
	const maxScanSize = 4096

	// Try scanning forward first
	if obj := r.scanDirection(adjustedOffset, searchBytes, maxScanSize, true); obj != nil {
		return obj
	}

	// Try scanning backward
	return r.scanDirection(adjustedOffset, searchBytes, maxScanSize, false)
}

// scanDirection scans for a pattern either forward or backward from an offset.
// Must be called with fileMu locked.
func (r *Reader) scanDirection(startOffset int64, pattern []byte, maxSize int, forward bool) *IndirectObject {
	var readOffset int64
	if forward {
		readOffset = startOffset
	} else {
		readOffset = startOffset - int64(maxSize)
		if readOffset < 0 {
			readOffset = 0
		}
	}

	buf := make([]byte, maxSize)
	if _, err := r.src.Seek(readOffset, io.SeekStart); err != nil {
		return nil
	}

	n, err := r.src.Read(buf)
	if err != nil || n == 0 {
		return nil
	}

	// Search for the pattern
	idx := bytes.Index(buf[:n], pattern)
	if idx == -1 {
		return nil
	}

	// Found it - seek to that position and parse
	foundOffset := readOffset + int64(idx)
	if _, err := r.src.Seek(foundOffset, io.SeekStart); err != nil {
		return nil
	}

	parser := NewParser(r.src)
	obj, err := parser.ParseIndirectObject()
	if err != nil {
		return nil
	}

	// Verify we got the right object (handles multi-digit object numbers)
	var expectedNum int
	fmt.Sscanf(string(pattern), "%d", &expectedNum)
	if obj.Number != expectedNum {
		return nil
	}

	return obj
}

// maxObjectStreamDecodeDepth bounds how many object streams may be decoded
// inside each other. Decoding an object stream resolves its /Filter and
// /DecodeParms, which may be compressed objects stored in another object
// stream, whose decoding may in turn need a third one. Writers do not
// compress those entries, so real files need a level or two. Without a bound
// a chain of streams, each needing the next one to decode, recursed once per
// stream, and the work grew with the square of the chain length.
const maxObjectStreamDecodeDepth = 16

// objectStreamDecodeStackKey is the context key of the innermost
// objectStreamDecodeFrame.
type objectStreamDecodeStackKey struct{}

// objectStreamDecodeFrame is an object stream whose decoding is in progress.
// The frames of one resolution form a linked list from the innermost stream
// outward, so entering a level does not copy the levels above it.
type objectStreamDecodeFrame struct {
	objStmNum int
	depth     int
	outer     *objectStreamDecodeFrame
}

// enterObjectStreamDecode returns ctx with objStmNum pushed onto the stack of
// object streams being decoded. It fails if objStmNum is already being
// decoded (its decoding depends on itself) or the stack is full.
func enterObjectStreamDecode(ctx context.Context, objStmNum int) (context.Context, error) {
	outer, _ := ctx.Value(objectStreamDecodeStackKey{}).(*objectStreamDecodeFrame)
	for frame := outer; frame != nil; frame = frame.outer {
		if frame.objStmNum == objStmNum {
			return nil, fmt.Errorf("circular decode dependency through ObjStm %d", objStmNum)
		}
	}
	depth := 1
	if outer != nil {
		depth = outer.depth + 1
	}
	if depth > maxObjectStreamDecodeDepth {
		return nil, &objectStreamDepthError{objStmNum: objStmNum}
	}
	frame := &objectStreamDecodeFrame{objStmNum: objStmNum, depth: depth, outer: outer}
	return context.WithValue(ctx, objectStreamDecodeStackKey{}, frame), nil
}

// objectStreamDecodeDepth returns the number of object streams being decoded
// in ctx, the innermost included.
func objectStreamDecodeDepth(ctx context.Context) int {
	if frame, ok := ctx.Value(objectStreamDecodeStackKey{}).(*objectStreamDecodeFrame); ok {
		return frame.depth
	}
	return 0
}

// objectStreamDepthError reports that decoding an object stream needs more
// than maxObjectStreamDecodeDepth object streams decoded inside each other.
type objectStreamDepthError struct {
	objStmNum int
}

func (e *objectStreamDepthError) Error() string {
	return fmt.Sprintf("%v: decoding ObjStm %d needs more than %d nested object streams",
		ErrResourceLimitExceeded, e.objStmNum, maxObjectStreamDecodeDepth)
}

func (e *objectStreamDepthError) Unwrap() error { return ErrResourceLimitExceeded }

// objectStreamFailure is why an object stream could not be loaded.
type objectStreamFailure struct {
	err error
	// minDepth is the shallowest decode depth at which err holds. Most
	// failures hold at every depth. A failure caused by
	// maxObjectStreamDecodeDepth holds only from the depth it occurred at:
	// entered from fewer outer streams, the stream has more depth left.
	minDepth int
}

// objectStreamFailed returns the recorded failure of object stream objStmNum
// when it holds at depth.
func (r *Reader) objectStreamFailed(objStmNum, depth int) error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if failure, ok := r.objStmFailures[objStmNum]; ok && depth >= failure.minDepth {
		return failure.err
	}
	return nil
}

// recordObjectStreamFailure records that object stream objStmNum, entered at
// depth, failed to load with err. A cancelled or expired ctx is not a failure
// of the stream and is not recorded.
func (r *Reader) recordObjectStreamFailure(ctx context.Context, objStmNum, depth int, err error) {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	minDepth := 1
	var depthErr *objectStreamDepthError
	if errors.As(err, &depthErr) {
		minDepth = depth
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if previous, ok := r.objStmFailures[objStmNum]; ok && previous.minDepth <= minDepth {
		return
	}
	if r.objStmFailures == nil {
		r.objStmFailures = make(map[int]objectStreamFailure)
	}
	r.objStmFailures[objStmNum] = objectStreamFailure{err: err, minDepth: minDepth}
}

// getCompressedObjectWithContext retrieves a compressed object from an Object Stream (PDF 1.5+).
//
// Compressed objects are stored in special stream objects (Type /ObjStm) along
// with other objects for space efficiency.
//
// Reference: PDF 1.7 specification, Section 7.5.7 (Object Streams).
func (r *Reader) getCompressedObjectWithContext(
	ctx context.Context,
	objectNum int,
	entry *XRefEntry,
) (PdfObject, error) {
	// entry.Offset contains the ObjStm object number
	// entry.Generation contains the index within that ObjStm
	objStmNum := int(entry.Offset)
	objIndex := entry.Generation
	ctx, err := enterObjectStreamDecode(ctx, objStmNum)
	if err != nil {
		return nil, err
	}

	// Check if we've already parsed this ObjStm (read lock)
	r.mu.RLock()
	if objStmObjects, ok := r.objStmCache[objStmNum]; ok {
		if obj, ok := objStmObjects[objectNum]; ok {
			r.mu.RUnlock()
			return obj, nil
		}
		r.mu.RUnlock()
		return nil, fmt.Errorf("object %d not found in ObjStm %d at index %d", objectNum, objStmNum, objIndex)
	}
	r.mu.RUnlock()

	// An object stream that failed to load fails every object it holds; it is
	// not loaded again for each of them, which would multiply the work of a
	// stream that decodes to the limit before failing.
	depth := objectStreamDecodeDepth(ctx)
	if err := r.objectStreamFailed(objStmNum, depth); err != nil {
		return nil, err
	}
	objStmObjects, err := r.loadObjectStream(ctx, objStmNum)
	if err != nil {
		r.recordObjectStreamFailure(ctx, objStmNum, depth, err)
		return nil, err
	}

	// Resolve and decode without holding the cache lock: stream decode controls
	// may themselves be indirect objects and therefore need GetObjectWithContext.
	// Concurrent callers may parse the same immutable ObjStm, then converge on
	// the first cached result below.
	r.mu.Lock()
	defer r.mu.Unlock()
	if cached, exists := r.objStmCache[objStmNum]; exists {
		obj, found := cached[objectNum]
		if !found {
			return nil, fmt.Errorf("object %d not found in ObjStm %d at index %d", objectNum, objStmNum, objIndex)
		}
		return obj, nil
	}

	// Cache the parsed objects.
	r.objStmCache[objStmNum] = objStmObjects

	// Also cache the stream's objects in objectCache, but only those that the
	// cross-reference table places in this stream. A stream may hold objects
	// that a later update replaced, or numbers the table gives to objects
	// elsewhere; caching them would make GetObject return them instead of the
	// objects the table names, depending on which object was read first.
	// pdf.js (XRef.fetchCompressed) caches by the same rule.
	for objNum, obj := range objStmObjects {
		if entry, ok := r.xrefTable.GetEntry(objNum); ok &&
			entry.Type == XRefEntryCompressed && int(entry.Offset) == objStmNum {
			r.objectCache[objNum] = obj
		}
	}

	// Return the requested object
	obj, ok := objStmObjects[objectNum]
	if !ok {
		return nil, fmt.Errorf("object %d not found in ObjStm %d (contains %d objects)", objectNum, objStmNum, len(objStmObjects))
	}

	return obj, nil
}

// loadObjectStream reads, decodes and parses object stream objStmNum.
func (r *Reader) loadObjectStream(ctx context.Context, objStmNum int) (map[int]PdfObject, error) {
	// Load the ObjStm object (it must be in-use, not compressed itself)
	objStmEntry, ok := r.xrefTable.GetEntry(objStmNum)
	if !ok {
		return nil, fmt.Errorf("ObjStm %d not found in xref table", objStmNum)
	}
	if objStmEntry.Type != XRefEntryInUse {
		return nil, fmt.Errorf("ObjStm %d is not in-use (type: %s)", objStmNum, objStmEntry.Type)
	}

	// Seek to ObjStm (adjust for any leading whitespace before %PDF- header)
	r.fileMu.Lock()
	adjustedOffset := r.adjustOffset(objStmEntry.Offset)
	if _, err := r.src.Seek(adjustedOffset, io.SeekStart); err != nil {
		r.fileMu.Unlock()
		return nil, fmt.Errorf("failed to seek to ObjStm %d: %w", objStmNum, err)
	}

	// Parse ObjStm indirect object
	parser := NewParser(r.src)
	indirectObj, err := parser.ParseIndirectObject()
	r.fileMu.Unlock()

	if err != nil {
		return nil, fmt.Errorf("failed to parse ObjStm %d: %w", objStmNum, err)
	}

	// Verify it's a stream
	stream, ok := indirectObj.Object.(*Stream)
	if !ok {
		return nil, fmt.Errorf("ObjStm %d is not a stream (got %T)", objStmNum, indirectObj.Object)
	}

	// Verify it's an Object Stream
	dict := stream.Dictionary()
	typeObj := dict.GetName("Type")
	if typeObj == nil || typeObj.Value() != "ObjStm" {
		return nil, fmt.Errorf("stream %d is not an ObjStm (Type: %v)", objStmNum, typeObj)
	}

	// Get /N (number of objects) and /First (offset to first object)
	numObjects := int(dict.GetInteger("N"))
	firstOffset := int(dict.GetInteger("First"))

	if numObjects <= 0 {
		return nil, fmt.Errorf("ObjStm %d has invalid /N: %d", objStmNum, numObjects)
	}
	if firstOffset < 0 {
		return nil, fmt.Errorf("ObjStm %d has invalid /First: %d", objStmNum, firstOffset)
	}

	// Decrypt the ObjStm stream before decoding (individual objects inside are NOT encrypted per spec)
	if r.decryptor != nil {
		decrypted, err := r.decryptor.DecryptStream(stream.Content(), objStmNum, 0)
		if err != nil {
			return nil, fmt.Errorf("failed to decrypt ObjStm %d: %w", objStmNum, err)
		}
		stream.SetContent(decrypted)
	}

	// Decode the stream
	decodedData, err := r.decodeStreamWithContext(ctx, stream)
	if err != nil {
		return nil, fmt.Errorf("failed to decode ObjStm %d: %w", objStmNum, err)
	}

	// Parse the Object Stream
	objStmObjects, err := parser.ParseObjectStream(decodedData, numObjects, firstOffset)
	if err != nil {
		return nil, fmt.Errorf("failed to parse ObjStm %d: %w", objStmNum, err)
	}
	return objStmObjects, nil
}

// decodeStream decodes a stream object based on its filters.
func (r *Reader) decodeStream(stream *Stream) ([]byte, error) {
	return r.decodeStreamWithContext(context.Background(), stream)
}

func (r *Reader) decodeStreamWithContext(ctx context.Context, stream *Stream) ([]byte, error) {
	stream.setObjectResolver(r.GetObjectWithContext)
	return stream.DecodeWithContext(ctx, DefaultStreamDecodeOptions())
}

// resolveReferences resolves the indirect references (e.g. "1 0 R") inside obj.
//
// The result is a new object: obj itself and every cached object are left
// untouched. An IndirectReference is replaced by the object it points to;
// direct (inline) arrays and dictionaries are copied with their elements
// resolved the same way. Resolved objects are not descended into, so the work
// is bounded by the size of obj's inline structure.
//
// Copy-on-resolve is essential because GetObject returns shared, cached
// objects. Writing resolved values back into them turns ordinary PDF reference
// cycles — a form field's /Kids and each kid's /Parent, a widget's /P and the
// page's /Annots — into Go pointer cycles, after which the next resolution of
// the same object recursed without bound and crashed the process with a stack
// overflow. Mutating shared objects was also unsafe for concurrent readers.
func (r *Reader) resolveReferences(obj PdfObject) PdfObject {
	switch o := obj.(type) {
	case *IndirectReference:
		resolved, err := r.GetObject(o.Number)
		if err != nil {
			// Leave the reference unresolved so the caller can handle it.
			return o
		}
		return resolved

	case *Array:
		resolved := NewArrayWithCapacity(o.Len())
		for i := 0; i < o.Len(); i++ {
			resolved.Append(r.resolveReferences(o.Get(i)))
		}
		return resolved

	case *Dictionary:
		keys := o.Keys()
		resolved := NewDictionaryWithCapacity(len(keys))
		for _, key := range keys {
			if value := o.Get(key); value != nil {
				resolved.Set(key, r.resolveReferences(value))
			}
		}
		return resolved

	default:
		// Direct scalar objects (and streams) are immutable here.
		return obj
	}
}

// resolveDictionary is a helper that resolves an object and ensures it's a dictionary.
func (r *Reader) resolveDictionary(obj PdfObject) (*Dictionary, error) {
	return r.resolveDictionaryWithContext(context.Background(), obj)
}

func (r *Reader) resolveDictionaryWithContext(ctx context.Context, obj PdfObject) (*Dictionary, error) {
	// If it's an indirect reference, resolve it
	if ref, ok := obj.(*IndirectReference); ok {
		resolved, err := r.GetObjectWithContext(ctx, ref.Number)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve reference %d %d R: %w",
				ref.Number, ref.Generation, err)
		}
		obj = resolved
	}

	// Ensure it's a dictionary
	dict, ok := obj.(*Dictionary)
	if !ok {
		return nil, fmt.Errorf("expected dictionary, got %T", obj)
	}

	return dict, nil
}

// GetCatalog returns the document catalog (root object).
//
// The catalog must be loaded via Open() before calling this method.
//
// Reference: PDF 1.7 specification, Section 7.7.2 (Document Catalog).
func (r *Reader) GetCatalog() (*Dictionary, error) {
	if r.catalog == nil {
		return nil, fmt.Errorf("catalog not loaded (call Open first)")
	}
	return r.catalog, nil
}

// GetAcroForm returns the interactive form dictionary (AcroForm).
//
// Returns nil if the document has no interactive form.
// The AcroForm dictionary contains form field definitions and settings.
//
// Reference: PDF 1.7 specification, Section 12.7 (Interactive Forms).
func (r *Reader) GetAcroForm() (*Dictionary, error) {
	if r.catalog == nil {
		return nil, fmt.Errorf("catalog not loaded (call Open first)")
	}

	acroFormObj := r.catalog.Get("AcroForm")
	if acroFormObj == nil {
		return nil, nil // No interactive form
	}

	// Resolve if indirect reference
	acroFormObj = r.resolveReferences(acroFormObj)

	dict, ok := acroFormObj.(*Dictionary)
	if !ok {
		return nil, fmt.Errorf("AcroForm is not a dictionary")
	}

	return dict, nil
}

// GetPages returns the page tree root.
//
// The page tree is a hierarchical structure containing all pages.
//
// Reference: PDF 1.7 specification, Section 7.7.3 (Page Tree).
func (r *Reader) GetPages() (*Dictionary, error) {
	if r.pages == nil {
		return nil, fmt.Errorf("pages not loaded (call Open first)")
	}
	return r.pages, nil
}

// GetPageCount returns the total number of pages in the document.
//
// The count is the number of page (leaf) nodes actually reachable in the page
// tree, not the root's /Count entry: /Count is untrusted input and must not be
// able to inflate the page count (a single-page file declaring /Count
// 2000000000 would otherwise make every per-page loop run two billion times).
// A mismatch is logged.
//
// Reference: PDF 1.7 specification, Section 7.7.3.2 (Page Tree Nodes).
func (r *Reader) GetPageCount() (int, error) {
	idx, err := r.pageIndexOrBuild()
	if err != nil {
		return 0, err
	}
	if len(idx.pages) == 0 {
		return 0, fmt.Errorf("invalid page count: document has no reachable pages")
	}
	return len(idx.pages), nil
}

// GetPage returns the page dictionary for the specified page number.
//
// Page numbers are 0-based (first page is 0).
//
// Pages are looked up in the page index, which is built once from the page
// tree (see page_tree.go), so lookup is O(1) and safe against cyclic or
// malformed trees.
//
// Reference: PDF 1.7 specification, Section 7.7.3 (Page Tree).
func (r *Reader) GetPage(pageNum int) (*Dictionary, error) {
	return r.GetPageWithContext(context.Background(), pageNum)
}

// GetPageWithContext returns a page dictionary while observing cancellation
// around construction and access of the bounded page index.
func (r *Reader) GetPageWithContext(ctx context.Context, pageNum int) (*Dictionary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.pages == nil {
		return nil, fmt.Errorf("pages not loaded (call Open first)")
	}

	if pageNum < 0 {
		return nil, fmt.Errorf("invalid page number: %d (must be >= 0)", pageNum)
	}

	idx, err := r.pageIndexOrBuild()
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if pageNum >= len(idx.pages) {
		return nil, fmt.Errorf("page %d not found (page count: %d)", pageNum, len(idx.pages))
	}

	return idx.pages[pageNum], nil
}

// resolveArray is a helper that resolves an object and ensures it's an array.
func (r *Reader) resolveArray(obj PdfObject) (*Array, error) {
	return r.resolveArrayWithContext(context.Background(), obj)
}

func (r *Reader) resolveArrayWithContext(ctx context.Context, obj PdfObject) (*Array, error) {
	// If it's an indirect reference, resolve it
	if ref, ok := obj.(*IndirectReference); ok {
		resolved, err := r.GetObjectWithContext(ctx, ref.Number)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve reference %d %d R: %w",
				ref.Number, ref.Generation, err)
		}
		obj = resolved
	}

	// Ensure it's an array
	arr, ok := obj.(*Array)
	if !ok {
		return nil, fmt.Errorf("expected array, got %T", obj)
	}

	return arr, nil
}

// ResolveArray resolves an object and ensures it's an array.
// This is the exported version of resolveArray.
func (r *Reader) ResolveArray(obj PdfObject) (*Array, error) {
	return r.resolveArray(obj)
}

// ResolveReferences returns a copy of obj with its indirect references
// resolved; obj and cached objects are never modified.
// This is the exported version of resolveReferences.
func (r *Reader) ResolveReferences(obj PdfObject) PdfObject {
	return r.resolveReferences(obj)
}

// Version returns the PDF version string from the file header.
//
// Returns empty string if Open() has not been called.
//
// Reference: PDF 1.7 specification, Section 7.5.1 (File Header).
func (r *Reader) Version() string {
	return r.version
}

// Trailer returns the trailer dictionary.
//
// The trailer contains document-level metadata like:
//   - /Size: Number of entries in xref table
//   - /Root: Reference to catalog
//   - /Info: Document information dictionary
//   - /ID: File identifier array
//
// Reference: PDF 1.7 specification, Section 7.5.5 (File Trailer).
func (r *Reader) Trailer() *Dictionary {
	return r.trailer
}

// XRefTable returns the cross-reference table.
//
// The xref table maps object numbers to byte offsets in the file.
//
// Reference: PDF 1.7 specification, Section 7.5.4 (Cross-Reference Table).
func (r *Reader) XRefTable() *XRefTable {
	return r.xrefTable
}

// DocInfo contains document metadata from the Info dictionary.
type DocInfo struct {
	Version   string
	Title     string
	Author    string
	Subject   string
	Keywords  string
	Creator   string
	Producer  string
	Encrypted bool
}

// GetDocumentInfo returns document metadata from the Info dictionary.
//
// Reference: PDF 1.7 specification, Section 14.3.3 (Document Information Dictionary).
func (r *Reader) GetDocumentInfo() DocInfo {
	info := DocInfo{
		Version: r.version,
	}

	// Check if document is encrypted
	if r.trailer != nil {
		if r.trailer.Get("Encrypt") != nil {
			info.Encrypted = true
		}
	}

	// Get Info dictionary from trailer
	if r.trailer == nil {
		return info
	}

	infoRef := r.trailer.Get("Info")
	if infoRef == nil {
		return info
	}

	// Resolve indirect reference
	infoDict := r.resolveReferences(infoRef)
	dict, ok := infoDict.(*Dictionary)
	if !ok {
		return info
	}

	// Extract string fields using GetString helper
	info.Title = dict.GetString("Title")
	info.Author = dict.GetString("Author")
	info.Subject = dict.GetString("Subject")
	info.Keywords = dict.GetString("Keywords")
	info.Creator = dict.GetString("Creator")
	info.Producer = dict.GetString("Producer")

	return info
}

// OpenPDF is a convenience function that creates a Reader and opens the PDF.
//
// This is equivalent to:
//
//	reader := NewReader(filename)
//	err := reader.Open()
//
// Remember to call Close() when done:
//
//	defer reader.Close()
func OpenPDF(filename string) (*Reader, error) {
	reader := NewReader(filename)
	if err := reader.Open(); err != nil {
		return nil, err
	}
	return reader, nil
}

// ReadPDFInfo is a convenience function that reads basic PDF information
// without loading the entire document structure.
//
// Returns: version, page count, error.
//
// This is useful for quickly checking PDF properties without
// loading all objects into memory.
func ReadPDFInfo(filename string) (version string, pageCount int, err error) {
	reader := NewReader(filename)
	if err := reader.Open(); err != nil {
		return "", 0, err
	}
	defer func() { _ = reader.Close() }()

	count, err := reader.GetPageCount()
	if err != nil {
		return reader.Version(), 0, err
	}

	return reader.Version(), count, nil
}

// String returns a string representation of the reader's state.
func (r *Reader) String() string {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "PDFReader{")
	fmt.Fprintf(&buf, "file=%q, ", r.filename)
	fmt.Fprintf(&buf, "version=%q, ", r.version)

	if r.xrefTable != nil {
		fmt.Fprintf(&buf, "objects=%d, ", r.xrefTable.Size())
	}

	if r.pages != nil {
		count, _ := r.GetPageCount()
		fmt.Fprintf(&buf, "pages=%d, ", count)
	}

	fmt.Fprintf(&buf, "cached=%d", len(r.objectCache))
	fmt.Fprintf(&buf, "}")

	return buf.String()
}

// initDecryption checks if the PDF is encrypted and initializes the decryptor.
//
// If the trailer has an /Encrypt entry, this method:
//  1. Records the /Encrypt object number (to skip decrypting it)
//  2. Parses the /Encrypt dictionary for V, R, P, O, U, CFM, Length
//  3. Extracts the FileID from the trailer /ID array
//  4. Builds an EncryptionInfo and calls security.NewDecryptor
//
// For unencrypted PDFs, this is a no-op.
func (r *Reader) initDecryption(password string) error {
	if r.trailer == nil {
		return nil
	}

	encryptRef := r.trailer.Get("Encrypt")
	if encryptRef == nil {
		return nil // Not encrypted
	}

	// Record the /Encrypt object number so we skip decrypting it
	if ref, ok := encryptRef.(*IndirectReference); ok {
		r.encryptObjNum = ref.Number
	}

	// Resolve /Encrypt to get the dictionary
	encryptDict, err := r.resolveDictionary(encryptRef)
	if err != nil {
		return fmt.Errorf("resolve /Encrypt: %w", err)
	}

	// Extract encryption parameters
	info := &security.EncryptionInfo{
		Filter: "Standard",
		V:      int(encryptDict.GetInteger("V")),
		R:      int(encryptDict.GetInteger("R")),
		Length: int(encryptDict.GetInteger("Length")),
		P:      int32(encryptDict.GetInteger("P")),
	}

	// Default key length
	if info.Length == 0 {
		if info.V == 1 {
			info.Length = 40
		} else {
			info.Length = 128
		}
	}

	// Extract O and U (owner and user password hashes)
	if oStr, ok := encryptDict.Get("O").(*String); ok {
		info.O = oStr.Bytes()
	}
	if uStr, ok := encryptDict.Get("U").(*String); ok {
		info.U = uStr.Bytes()
	}

	// Extract CFM from crypt filter if V=4
	if info.V == 4 {
		info.CFM = r.extractCFM(encryptDict)
	}

	// Extract FileID from trailer /ID array
	info.FileID = r.extractFileID()

	// Create decryptor (verifies password)
	decryptor, err := security.NewDecryptor(info, password)
	if err != nil {
		return err
	}

	r.decryptor = decryptor
	return nil
}

// extractCFM extracts the crypt filter method from the /Encrypt dictionary.
//
// For V=4, the CFM is in /CF -> /StdCF -> /CFM.
// Falls back to checking /StmF and /StrF names.
func (r *Reader) extractCFM(encryptDict *Dictionary) string {
	// Try /CF -> /StdCF -> /CFM
	cfObj := encryptDict.Get("CF")
	if cfObj != nil {
		cfObj = r.resolveReferences(cfObj)
		if cfDict, ok := cfObj.(*Dictionary); ok {
			stdCFObj := cfDict.Get("StdCF")
			if stdCFObj != nil {
				stdCFObj = r.resolveReferences(stdCFObj)
				if stdCFDict, ok := stdCFObj.(*Dictionary); ok {
					if cfmName := stdCFDict.GetName("CFM"); cfmName != nil {
						return cfmName.Value()
					}
				}
			}
		}
	}

	// Fallback: check /StmF or /StrF — if they reference "StdCF" and V=4, assume AESV2
	if stmF := encryptDict.GetName("StmF"); stmF != nil && stmF.Value() == "StdCF" {
		// V=4 with StdCF typically means AESV2
		return "AESV2"
	}

	return ""
}

// extractFileID extracts the first element of the trailer /ID array as bytes.
func (r *Reader) extractFileID() []byte {
	idObj := r.trailer.Get("ID")
	if idObj == nil {
		return nil
	}

	// Resolve if indirect
	idObj = r.resolveReferences(idObj)

	idArray, ok := idObj.(*Array)
	if !ok || idArray.Len() == 0 {
		return nil
	}

	firstID := idArray.Get(0)
	if firstID == nil {
		return nil
	}

	// Resolve if indirect
	firstID = r.resolveReferences(firstID)

	if s, ok := firstID.(*String); ok {
		return s.Bytes()
	}

	return nil
}

// decryptParsedObject recursively decrypts strings and streams within a parsed object.
//
// Per PDF spec, only String and Stream objects are encrypted. Dictionaries
// and Arrays are walked recursively to find encrypted children.
// Names, Integers, Booleans, etc. are never encrypted.
func (r *Reader) decryptParsedObject(obj PdfObject, objNum, genNum int) PdfObject {
	switch o := obj.(type) {
	case *String:
		decrypted, err := r.decryptor.DecryptString(o.Bytes(), objNum, genNum)
		if err != nil {
			logging.Logger().Debug("failed to decrypt string",
				slog.Int("obj", objNum),
				slog.String("error", err.Error()))
			return o // Return original on error
		}
		return NewStringBytes(decrypted)

	case *Stream:
		// Decrypt stream content
		decrypted, err := r.decryptor.DecryptStream(o.Content(), objNum, genNum)
		if err != nil {
			logging.Logger().Debug("failed to decrypt stream",
				slog.Int("obj", objNum),
				slog.String("error", err.Error()))
			return o // Return original on error
		}
		o.SetContent(decrypted)

		// Also decrypt strings within the stream dictionary
		dict := o.Dictionary()
		for _, key := range dict.Keys() {
			value := dict.Get(key)
			if value != nil {
				dict.Set(key, r.decryptParsedObject(value, objNum, genNum))
			}
		}
		return o

	case *Dictionary:
		for _, key := range o.Keys() {
			value := o.Get(key)
			if value != nil {
				o.Set(key, r.decryptParsedObject(value, objNum, genNum))
			}
		}
		return o

	case *Array:
		for i := 0; i < o.Len(); i++ {
			elem := o.Get(i)
			if elem != nil {
				_ = o.Set(i, r.decryptParsedObject(elem, objNum, genNum))
			}
		}
		return o

	default:
		return obj
	}
}

// OpenPDFFromBytes opens a PDF document from an in-memory byte slice.
//
// Equivalent to OpenPDF but reads from memory rather than the filesystem.
// The data slice is not modified and does not need to remain valid after Open
// returns, because bytes.NewReader retains its own reference.
func OpenPDFFromBytes(data []byte) (*Reader, error) {
	return openFromBytesWithPassword(data, "")
}

// OpenPDFWithOptions opens a PDF file with the given options.
func OpenPDFWithOptions(filename string, opts OpenOptions) (*Reader, error) {
	reader := NewReader(filename)
	if err := reader.openWithPasswordOptions("", opts); err != nil {
		return nil, err
	}
	return reader, nil
}

// OpenPDFFromBytesWithOptions opens an in-memory PDF with the given options.
func OpenPDFFromBytesWithOptions(data []byte, opts OpenOptions) (*Reader, error) {
	reader := NewReaderFromBytes(data)
	if err := reader.openWithPasswordOptions("", opts); err != nil {
		return nil, err
	}
	return reader, nil
}

// NewReaderFromReadSeeker creates a reader backed by a caller-owned
// io.ReadSeeker. The seeker is read from offset 0 and its size is discovered
// with Seek; Close does not close the caller's seeker. The caller must not use
// the seeker concurrently while the Reader is in use.
func NewReaderFromReadSeeker(src io.ReadSeeker) (*Reader, error) {
	if src == nil {
		return nil, fmt.Errorf("nil ReadSeeker")
	}
	end, err := src.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, fmt.Errorf("failed to determine reader size: %w", err)
	}
	if end < 0 {
		return nil, fmt.Errorf("invalid reader size %d", end)
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("failed to seek reader to start: %w", err)
	}
	return &Reader{
		src:         src,
		fileSize:    end,
		objectCache: make(map[int]PdfObject),
		objStmCache: make(map[int]map[int]PdfObject),
	}, nil
}

// OpenPDFFromReadSeeker opens a PDF from a caller-owned io.ReadSeeker.
//
// The seeker is read from offset 0; Close does not close it. The caller must
// not read, seek or write the seeker while the Reader is in use.
func OpenPDFFromReadSeeker(src io.ReadSeeker) (*Reader, error) {
	return OpenPDFFromReadSeekerWithOptions(src, OpenOptions{})
}

// OpenPDFFromReadSeekerWithOptions opens a PDF from a caller-owned
// io.ReadSeeker with the given options.
func OpenPDFFromReadSeekerWithOptions(src io.ReadSeeker, opts OpenOptions) (*Reader, error) {
	reader, err := NewReaderFromReadSeeker(src)
	if err != nil {
		return nil, err
	}
	if err := reader.openWithPasswordOptions("", opts); err != nil {
		return nil, err
	}
	return reader, nil
}

// OpenPDFFromBytesWithPassword opens an encrypted PDF from an in-memory byte slice
// using the given password.
//
// For PDFs with an empty user password (permissions-only encryption),
// use OpenPDFFromBytes — it handles empty passwords transparently.
func OpenPDFFromBytesWithPassword(data []byte, password string) (*Reader, error) {
	return openFromBytesWithPassword(data, password)
}

// openFromBytesWithPassword is the shared implementation for in-memory PDF opening.
func openFromBytesWithPassword(data []byte, password string) (*Reader, error) {
	reader := NewReaderFromBytes(data)
	if err := reader.openWithPassword(password); err != nil {
		return nil, err
	}
	return reader, nil
}

// OpenPDFWithPassword is a convenience function that creates a Reader and opens
// an encrypted PDF with the given password.
//
// For PDFs with an empty user password (permissions-only encryption),
// use OpenPDF instead — it handles empty passwords transparently.
//
// Example:
//
//	reader, err := parser.OpenPDFWithPassword("encrypted.pdf", "secret")
//	if err != nil {
//	    log.Fatal(err)
//	}
//	defer reader.Close()
func OpenPDFWithPassword(filename, password string) (*Reader, error) {
	reader := NewReader(filename)
	if err := reader.openWithPassword(password); err != nil {
		return nil, err
	}
	return reader, nil
}
