// Package parser implements PDF cross-reference table parsing according to
// PDF 1.7 specification, Section 7.5.4-7.5.8 (File Structure).
package parser

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"strconv"
)

// XRefEntryType represents the type of cross-reference entry.
type XRefEntryType int

const (
	// XRefEntryFree represents a free (deleted) object entry.
	// Format: next_free_object_num generation f.
	XRefEntryFree XRefEntryType = iota

	// XRefEntryInUse represents an in-use object entry.
	// Format: byte_offset generation n.
	XRefEntryInUse

	// XRefEntryCompressed represents a compressed object entry (PDF 1.5+).
	// Found in XRef streams, format varies based on stream /W array.
	XRefEntryCompressed
)

// String returns the string representation of the XRefEntryType.
func (t XRefEntryType) String() string {
	switch t {
	case XRefEntryFree:
		return "free"
	case XRefEntryInUse:
		return "in-use"
	case XRefEntryCompressed:
		return "compressed"
	default:
		return "unknown"
	}
}

// XRefEntry represents a single entry in the cross-reference table.
//
// For in-use entries (type 'n'):
//   - Offset: byte offset in file where object starts
//   - Generation: generation number of the object
//
// For free entries (type 'f'):
//   - Offset: object number of next free object (or 0 if last)
//   - Generation: generation number to use when object is reused
//
// Reference: PDF 1.7 specification, Section 7.5.4 (Cross-Reference Table).
type XRefEntry struct {
	Type       XRefEntryType // Entry type (free, in-use, compressed)
	Offset     int64         // Byte offset (in-use) or next free object (free)
	Generation int           // Generation number
	ObjectNum  int           // Object number (for convenience)
}

// NewXRefEntry creates a new cross-reference entry.
func NewXRefEntry(objectNum int, entryType XRefEntryType, offset int64, generation int) *XRefEntry {
	return &XRefEntry{
		Type:       entryType,
		Offset:     offset,
		Generation: generation,
		ObjectNum:  objectNum,
	}
}

// String returns a string representation of the entry.
func (e *XRefEntry) String() string {
	typeChar := "n"
	if e.Type == XRefEntryFree {
		typeChar = "f"
	}
	return fmt.Sprintf("%010d %05d %s", e.Offset, e.Generation, typeChar)
}

// IsFree returns true if this entry represents a free (deleted) object.
func (e *XRefEntry) IsFree() bool {
	return e.Type == XRefEntryFree
}

// IsInUse returns true if this entry represents an in-use object.
func (e *XRefEntry) IsInUse() bool {
	return e.Type == XRefEntryInUse
}

// XRefTable represents a PDF cross-reference table.
//
// The cross-reference table contains information about the location of
// objects in the PDF file. Each object is identified by an object number
// and generation number.
//
// Reference: PDF 1.7 specification, Section 7.5.4 (Cross-Reference Table).
type XRefTable struct {
	Entries map[int]*XRefEntry // Map: object number -> XRef entry
	Trailer *Dictionary        // Trailer dictionary
}

// NewXRefTable creates a new empty cross-reference table.
func NewXRefTable() *XRefTable {
	return &XRefTable{
		Entries: make(map[int]*XRefEntry),
		Trailer: NewDictionary(),
	}
}

// AddEntry adds an entry to the cross-reference table.
func (t *XRefTable) AddEntry(entry *XRefEntry) {
	if entry != nil {
		t.Entries[entry.ObjectNum] = entry
	}
}

// GetEntry retrieves an entry by object number.
// Returns nil if the entry doesn't exist.
func (t *XRefTable) GetEntry(objectNum int) (*XRefEntry, bool) {
	entry, exists := t.Entries[objectNum]
	return entry, exists
}

// Size returns the number of entries in the table.
func (t *XRefTable) Size() int {
	return len(t.Entries)
}

// HasObject returns true if the table contains an entry for the given object number.
func (t *XRefTable) HasObject(objectNum int) bool {
	_, exists := t.Entries[objectNum]
	return exists
}

// GetInUseEntries returns all in-use entries in the table.
func (t *XRefTable) GetInUseEntries() []*XRefEntry {
	var entries []*XRefEntry
	for _, entry := range t.Entries {
		if entry.IsInUse() {
			entries = append(entries, entry)
		}
	}
	return entries
}

// GetFreeEntries returns all free entries in the table.
func (t *XRefTable) GetFreeEntries() []*XRefEntry {
	var entries []*XRefEntry
	for _, entry := range t.Entries {
		if entry.IsFree() {
			entries = append(entries, entry)
		}
	}
	return entries
}

// SetTrailer sets the trailer dictionary.
func (t *XRefTable) SetTrailer(trailer *Dictionary) {
	if trailer != nil {
		t.Trailer = trailer
	}
}

// GetTrailer returns the trailer dictionary.
func (t *XRefTable) GetTrailer() *Dictionary {
	return t.Trailer
}

// MergeOlder merges entries from an older cross-reference table.
//
// Entries already present in this table (newer) are preserved.
// Only entries missing from this table are added from the older table.
// This implements the PDF incremental update semantics where newer
// xref sections take precedence over older ones.
//
// Reference: PDF 1.7 specification, Section 7.5.6 (Incremental Updates).
func (t *XRefTable) MergeOlder(older *XRefTable) {
	if older == nil {
		return
	}
	for objNum, entry := range older.Entries {
		if _, exists := t.Entries[objNum]; !exists {
			t.Entries[objNum] = entry
		}
	}
}

// String returns a string representation of the XRef table.
func (t *XRefTable) String() string {
	return fmt.Sprintf("XRefTable{entries: %d, trailer: %v}", t.Size(), t.Trailer)
}

// ParseXRef parses a cross-reference table and trailer.
//
// Handles both traditional xref tables (PDF < 1.5) and xref streams (PDF 1.5+):
//
// Traditional format:
//
//	xref
//	startNum count
//	offset1 generation1 type1
//	offset2 generation2 type2
//	...
//	trailer
//	<< trailer dictionary >>
//
// XRef stream format (PDF 1.5+):
//
//	90 0 obj
//	<< /Type /XRef /Size 100 /W [1 3 2] ... >>
//	stream
//	...compressed xref data...
//	endstream
//	endobj
//
// Reference: PDF 1.7 specification, Section 7.5.4 and 7.5.8.
func (p *Parser) ParseXRef() (*XRefTable, error) {
	// Check if this is a traditional xref table or xref stream
	if p.current.Type == TokenInteger {
		// PDF 1.5+ xref stream: starts with object number
		// Example: "90 0 obj" instead of "xref"
		return p.ParseXRefStream()
	}

	// Traditional xref table: expect 'xref' keyword
	if p.current.Type != TokenKeyword || p.current.Value != "xref" {
		return nil, fmt.Errorf("expected 'xref' keyword or object number (for xref stream), got %s(%q) at %d:%d",
			p.current.Type, p.current.Value, p.current.Line, p.current.Column)
	}
	_ = p.advance()

	table := NewXRefTable()

	// Parse subsections (can have multiple subsections)
	if err := p.parseXRefSubsections(table); err != nil {
		return nil, err
	}

	// Parse trailer
	if err := p.parseXRefTrailer(table); err != nil {
		return nil, err
	}

	return table, nil
}

// parseXRefSubsections parses all cross-reference subsections.
// Each subsection starts with: startNum count.
func (p *Parser) parseXRefSubsections(table *XRefTable) error {
	for p.current.Type == TokenInteger {
		// Read start object number
		startNum, err := strconv.Atoi(p.current.Value)
		if err != nil {
			return fmt.Errorf("invalid start object number %q at %d:%d: %w",
				p.current.Value, p.current.Line, p.current.Column, err)
		}
		_ = p.advance()

		// Read count
		if p.current.Type != TokenInteger {
			return fmt.Errorf("expected count after start number, got %s at %d:%d",
				p.current.Type, p.current.Line, p.current.Column)
		}
		count, err := strconv.Atoi(p.current.Value)
		if err != nil {
			return fmt.Errorf("invalid count %q at %d:%d: %w",
				p.current.Value, p.current.Line, p.current.Column, err)
		}
		_ = p.advance()
		if count < 0 {
			return fmt.Errorf("invalid xref subsection count %d", count)
		}
		if err := p.takeXRefEntries(count); err != nil {
			return err
		}

		// Parse entries for this subsection
		for i := 0; i < count; i++ {
			entry, err := p.parseXRefEntry(startNum + i)
			if err != nil {
				return fmt.Errorf("failed to parse xref entry %d: %w", startNum+i, err)
			}
			table.AddEntry(entry)
		}
	}
	return nil
}

// parseXRefTrailer parses the trailer dictionary.
func (p *Parser) parseXRefTrailer(table *XRefTable) error {
	// Expect 'trailer' keyword
	if p.current.Type != TokenKeyword || p.current.Value != "trailer" {
		return fmt.Errorf("expected 'trailer' keyword, got %s(%q) at %d:%d",
			p.current.Type, p.current.Value, p.current.Line, p.current.Column)
	}
	_ = p.advance()

	// Parse trailer dictionary
	trailer, err := p.parseDictionary()
	if err != nil {
		return fmt.Errorf("failed to parse trailer dictionary: %w", err)
	}
	table.SetTrailer(trailer)

	return nil
}

// parseXRefEntry parses a single cross-reference table entry.
//
// Expected format (fixed-width fields):
//
//	nnnnnnnnnn ggggg f
//	nnnnnnnnnn ggggg n
//
// Where:
//   - nnnnnnnnnn: 10-digit offset (in-use) or next free object number (free)
//   - ggggg: 5-digit generation number
//   - f/n: entry type ('f' = free, 'n' = in-use)
//
// Reference: PDF 1.7 specification, Section 7.5.4 (Cross-Reference Table).
func (p *Parser) parseXRefEntry(objectNum int) (*XRefEntry, error) {
	// Expect integer (offset or next free object number)
	if p.current.Type != TokenInteger {
		return nil, fmt.Errorf("expected offset/next for xref entry, got %s at %d:%d",
			p.current.Type, p.current.Line, p.current.Column)
	}
	offset, err := strconv.ParseInt(p.current.Value, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("invalid offset %q at %d:%d: %w",
			p.current.Value, p.current.Line, p.current.Column, err)
	}
	_ = p.advance()

	// Expect generation number
	if p.current.Type != TokenInteger {
		return nil, fmt.Errorf("expected generation for xref entry, got %s at %d:%d",
			p.current.Type, p.current.Line, p.current.Column)
	}
	generation, err := strconv.Atoi(p.current.Value)
	if err != nil {
		return nil, fmt.Errorf("invalid generation %q at %d:%d: %w",
			p.current.Value, p.current.Line, p.current.Column, err)
	}
	_ = p.advance()

	// Expect type character ('n' or 'f')
	// The lexer will parse this as a keyword since it's a regular character
	if p.current.Type != TokenKeyword {
		return nil, fmt.Errorf("expected entry type ('n' or 'f'), got %s at %d:%d",
			p.current.Type, p.current.Line, p.current.Column)
	}

	var entryType XRefEntryType
	switch p.current.Value {
	case "n":
		entryType = XRefEntryInUse
	case "f":
		entryType = XRefEntryFree
	default:
		return nil, fmt.Errorf("invalid xref entry type %q at %d:%d (expected 'n' or 'f')",
			p.current.Value, p.current.Line, p.current.Column)
	}
	_ = p.advance()

	return NewXRefEntry(objectNum, entryType, offset, generation), nil
}

// ParseStartXRef parses the startxref section at the end of a PDF file.
//
// Expected format:
//
//	startxref
//	byte_offset
//	%%EOF
//
// Returns the byte offset of the cross-reference table.
//
// Reference: PDF 1.7 specification, Section 7.5.5 (File Trailer).
func (p *Parser) ParseStartXRef() (int64, error) {
	// Expect 'startxref' keyword
	if p.current.Type != TokenKeyword || p.current.Value != "startxref" {
		return 0, fmt.Errorf("expected 'startxref' keyword, got %s(%q) at %d:%d",
			p.current.Type, p.current.Value, p.current.Line, p.current.Column)
	}
	_ = p.advance()

	// Expect integer offset
	if p.current.Type != TokenInteger {
		return 0, fmt.Errorf("expected integer offset after 'startxref', got %s at %d:%d",
			p.current.Type, p.current.Line, p.current.Column)
	}

	offset, err := strconv.ParseInt(p.current.Value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid startxref offset %q at %d:%d: %w",
			p.current.Value, p.current.Line, p.current.Column, err)
	}
	_ = p.advance()

	return offset, nil
}

// XRefStream represents a compressed cross-reference stream (PDF 1.5+).
//
// Cross-reference streams provide a more compact alternative to traditional
// cross-reference tables by using stream compression.
//
// Note: Full XRef stream support requires stream decoding (compression),
// which will be implemented in a later phase.
//
// Reference: PDF 1.7 specification, Section 7.5.8 (Cross-Reference Streams).
type XRefStream struct {
	Stream  *Stream      // The stream object containing compressed xref data
	Entries []*XRefEntry // Parsed entries (if decoded)
	W       []int        // Field widths from /W array in stream dictionary
	Index   []int        // Object number ranges from /Index array
}

// NewXRefStream creates a new XRef stream structure.
func NewXRefStream(stream *Stream) *XRefStream {
	return &XRefStream{
		Stream:  stream,
		Entries: make([]*XRefEntry, 0),
		W:       make([]int, 0),
		Index:   make([]int, 0),
	}
}

// ParseXRefStreamWithFileAccess parses a cross-reference stream with direct file access.
//
// This version is used when we have access to an io.ReadSeeker (file handle)
// and can seek to the exact stream data position, avoiding lexer buffer issues.
func (p *Parser) ParseXRefStreamWithFileAccess(file io.ReadSeeker, xrefOffset int64) (*XRefTable, error) {
	// Parse object header: "90 0 obj"
	if p.current.Type != TokenInteger {
		return nil, fmt.Errorf("expected object number for xref stream, got %s", p.current.Type)
	}
	_ = p.advance()

	if p.current.Type != TokenInteger {
		return nil, fmt.Errorf("expected generation number for xref stream, got %s", p.current.Type)
	}
	_ = p.advance()

	if p.current.Type != TokenKeyword || p.current.Value != "obj" {
		return nil, fmt.Errorf("expected 'obj' keyword, got %s", p.current.Type)
	}
	_ = p.advance()

	// Parse stream dictionary
	if p.current.Type != TokenDictStart {
		return nil, fmt.Errorf("expected dictionary for xref stream, got %s", p.current.Type)
	}
	dict, err := p.parseDictionary()
	if err != nil {
		return nil, fmt.Errorf("failed to parse xref stream dictionary: %w", err)
	}

	// Verify it's an XRef stream
	typeObj := dict.GetName("Type")
	if typeObj == nil || typeObj.Value() != "XRef" {
		return nil, fmt.Errorf("stream is not an XRef stream")
	}

	// Expect 'stream' keyword
	if p.current.Type != TokenKeyword || p.current.Value != "stream" {
		return nil, fmt.Errorf("expected 'stream' keyword, got %s", p.current.Type)
	}

	// Get stream length
	length := dict.GetInteger("Length")
	if length <= 0 {
		return nil, fmt.Errorf("invalid or missing stream /Length")
	}

	// Find 'stream' keyword in the file by reading from xref offset
	// Try 1KB first (sufficient for most PDFs), expand to 4KB if needed
	// to handle PDFs with large xref dictionaries
	var streamIdx int
	var searchBuf []byte
	var n int
	for _, bufSize := range []int{1024, 4096} {
		if _, err := file.Seek(xrefOffset, io.SeekStart); err != nil {
			return nil, fmt.Errorf("failed to seek to xref offset: %w", err)
		}

		searchBuf = make([]byte, bufSize)
		var err error
		n, err = file.Read(searchBuf)
		if err != nil && err != io.EOF {
			return nil, fmt.Errorf("failed to read for stream search: %w", err)
		}

		streamIdx = bytes.Index(searchBuf[:n], []byte("stream"))
		if streamIdx != -1 {
			break
		}
	}
	if streamIdx == -1 {
		return nil, fmt.Errorf("could not find 'stream' keyword in xref object")
	}

	// Calculate absolute position of stream data
	// streamIdx is relative to xrefOffset
	streamKeywordPos := xrefOffset + int64(streamIdx)
	streamDataStart := streamKeywordPos + 6 // After "stream" (6 bytes)

	// Check for newline after 'stream' and skip it
	if streamIdx+6 < n {
		if searchBuf[streamIdx+6] == '\r' {
			streamDataStart++ // Skip \r
			if streamIdx+7 < n && searchBuf[streamIdx+7] == '\n' {
				streamDataStart++ // Skip \n in \r\n
			}
		} else if searchBuf[streamIdx+6] == '\n' {
			streamDataStart++ // Skip \n
		}
	}

	// Seek to stream data start
	if _, err := file.Seek(streamDataStart, io.SeekStart); err != nil {
		return nil, fmt.Errorf("failed to seek to stream data: %w", err)
	}

	// Read stream data. length comes from the untrusted /Length entry, so it
	// must not size an allocation directly: io.ReadAll over a LimitReader grows
	// the buffer to the bytes actually present, so a stream claiming a huge
	// length but backed by a short body cannot force a multi-gigabyte
	// allocation before the length mismatch is detected below.
	streamData, err := io.ReadAll(io.LimitReader(file, length))
	if err != nil {
		return nil, fmt.Errorf("failed to read stream data: %w", err)
	}
	if int64(len(streamData)) != length {
		return nil, fmt.Errorf("expected %d bytes, got %d", length, len(streamData))
	}

	decodedData, err := NewStream(dict, streamData).Decode()
	if err != nil {
		return nil, fmt.Errorf("failed to decode xref stream: %w", err)
	}

	// Parse binary xref entries (using Parser method)
	table, err := p.parseXRefStreamEntries(dict, decodedData)
	if err != nil {
		return nil, fmt.Errorf("failed to parse xref entries: %w", err)
	}

	// Use dictionary as trailer
	table.SetTrailer(dict)

	return table, nil
}

// ParseXRefStream parses a cross-reference stream object (PDF 1.5+).
//
// When a PDF uses xref streams, the startxref pointer points to an
// indirect object (e.g., "90 0 obj") instead of the "xref" keyword.
//
// The stream dictionary contains:
//   - /Type /XRef
//   - /Size: number of entries
//   - /W [w1 w2 w3]: field widths for parsing binary data
//   - /Index: optional array of [start count ...] pairs (default [0 Size])
//   - Trailer entries: /Root, /Info, /ID, etc.
//
// Reference: PDF 1.7 specification, Section 7.5.8 (Cross-Reference Streams).
func (p *Parser) ParseXRefStream() (*XRefTable, error) {
	// We're positioned right after detecting an INTEGER instead of 'xref'
	// The current token is the object number

	// Parse object number
	if p.current.Type != TokenInteger {
		return nil, fmt.Errorf("expected object number for xref stream, got %s at %d:%d",
			p.current.Type, p.current.Line, p.current.Column)
	}
	_, err := strconv.Atoi(p.current.Value) // objectNum (not needed for xref parsing)
	if err != nil {
		return nil, fmt.Errorf("invalid object number %q: %w", p.current.Value, err)
	}
	_ = p.advance()

	// Parse generation number
	if p.current.Type != TokenInteger {
		return nil, fmt.Errorf("expected generation number for xref stream, got %s at %d:%d",
			p.current.Type, p.current.Line, p.current.Column)
	}
	_, err = strconv.Atoi(p.current.Value) // generation (not needed for xref parsing)
	if err != nil {
		return nil, fmt.Errorf("invalid generation number %q: %w", p.current.Value, err)
	}
	_ = p.advance()

	// Expect 'obj' keyword
	if p.current.Type != TokenKeyword || p.current.Value != "obj" {
		return nil, fmt.Errorf("expected 'obj' keyword, got %s(%q) at %d:%d",
			p.current.Type, p.current.Value, p.current.Line, p.current.Column)
	}
	_ = p.advance()

	// Parse stream dictionary
	if p.current.Type != TokenDictStart {
		return nil, fmt.Errorf("expected dictionary for xref stream, got %s at %d:%d",
			p.current.Type, p.current.Line, p.current.Column)
	}
	dict, err := p.parseDictionary()
	if err != nil {
		return nil, fmt.Errorf("failed to parse xref stream dictionary: %w", err)
	}

	// Verify it's an XRef stream
	typeObj := dict.GetName("Type")
	if typeObj == nil || typeObj.Value() != "XRef" {
		return nil, fmt.Errorf("stream is not an XRef stream (Type: %v)", typeObj)
	}

	// Parse stream data
	stream, err := p.parseStreamData(dict)
	if err != nil {
		return nil, fmt.Errorf("failed to parse xref stream data: %w", err)
	}

	// Decode the stream (typically FlateDecode)
	decodedData, err := p.decodeXRefStream(dict, stream)
	if err != nil {
		return nil, fmt.Errorf("failed to decode xref stream: %w", err)
	}

	// Parse binary xref entries
	table, err := p.parseXRefStreamEntries(dict, decodedData)
	if err != nil {
		return nil, fmt.Errorf("failed to parse xref stream entries: %w", err)
	}

	// Use the stream dictionary as trailer (it contains /Root, /Info, /Size, etc.)
	table.SetTrailer(dict)

	return table, nil
}

// parseStreamData parses the stream content between 'stream' and 'endstream'.
func (p *Parser) parseStreamData(dict *Dictionary) ([]byte, error) {
	// Expect 'stream' keyword
	if p.current.Type != TokenKeyword || p.current.Value != "stream" {
		return nil, fmt.Errorf("expected 'stream' keyword, got %s(%q) at %d:%d",
			p.current.Type, p.current.Value, p.current.Line, p.current.Column)
	}

	// Get stream length from dictionary
	lengthObj := dict.Get("Length")
	if lengthObj == nil {
		return nil, fmt.Errorf("stream dictionary missing /Length entry")
	}

	var length int64
	switch obj := lengthObj.(type) {
	case *Integer:
		length = obj.Value()
	case *IndirectReference:
		// TODO: Resolve indirect length reference
		return nil, fmt.Errorf("indirect /Length references not yet supported")
	default:
		return nil, fmt.Errorf("invalid /Length type: %T", lengthObj)
	}

	if length < 0 {
		return nil, fmt.Errorf("invalid stream length: %d", length)
	}

	// After 'stream' keyword, we need to skip exactly the EOL marker
	// PDF spec allows: \n, \r\n, or \r
	// The lexer has already consumed 'stream', now we need to skip the newline(s)

	// Read one byte (should be \r or \n)
	buf := make([]byte, 1)
	n, err := p.lexer.reader.Read(buf)
	if err != nil || n == 0 {
		return nil, fmt.Errorf("failed to read after 'stream' keyword: %w", err)
	}

	// If \r, check if next is \n (for \r\n)
	if buf[0] == '\r' {
		// Peek at next byte
		n, err = p.lexer.reader.Read(buf)
		if err == nil && n > 0 && buf[0] == '\n' {
			// Found \r\n, both consumed
		} else {
			// Just \r, which is okay (put back the byte we read if it's not \n)
			// For simplicity in this implementation, we'll accept it
			// In a production parser, we'd use a buffered reader with UnreadByte
		}
	} else if buf[0] == '\n' {
		// Found \n, consumed
	} else {
		return nil, fmt.Errorf("expected newline after 'stream', got byte %02x", buf[0])
	}

	// Read stream data. length comes from the untrusted /Length entry, so it
	// must not size an allocation directly: io.ReadAll over a LimitReader grows
	// the buffer to the bytes actually present, so a stream claiming a huge
	// length but backed by a short body cannot force a multi-gigabyte
	// allocation before the length mismatch is detected below.
	data, err := io.ReadAll(io.LimitReader(p.lexer.reader, length))
	if err != nil {
		return nil, fmt.Errorf("failed to read stream data (length=%d): %w", length, err)
	}
	if int64(len(data)) != length {
		return nil, fmt.Errorf("stream length mismatch: expected %d bytes, got %d", length, len(data))
	}

	// Now we should skip forward to find 'endstream'
	// Read until we find 'endstream' keyword
	// For now, we'll advance the parser
	_ = p.advance()

	// Try to find endstream
	for i := 0; i < 10; i++ { // Try a few times
		if p.current.Type == TokenKeyword && p.current.Value == "endstream" {
			_ = p.advance()
			return data, nil
		}
		_ = p.advance()
	}

	return data, nil // Return data even if we didn't find endstream (tolerant parsing)
}

// decodeXRefStream decodes a compressed xref stream.
func (p *Parser) decodeXRefStream(dict *Dictionary, data []byte) ([]byte, error) {
	decoded, err := NewStream(dict, data).Decode()
	if err != nil {
		return nil, fmt.Errorf("failed to decode xref stream: %w", err)
	}
	return decoded, nil
}

// flateDecoder is retained as a compatibility adapter for parser tests and
// callers inside this package. Stream.Decode owns the decoding implementation.
type flateDecoder struct{}

func (d *flateDecoder) Decode(data []byte) ([]byte, error) {
	dictionary := NewDictionary()
	dictionary.Set("Filter", NewName("FlateDecode"))
	return NewStream(dictionary, data).Decode()
}

// DecodeWithPredictor decompresses data and applies PNG predictor filter.
// predictor: 1=none, 10-15=PNG predictors
// columns: number of columns (bytes per row excluding filter byte)
func (d *flateDecoder) DecodeWithPredictor(data []byte, predictor, columns int) ([]byte, error) {
	parameters := NewDictionary()
	parameters.Set("Predictor", NewInteger(int64(predictor)))
	parameters.Set("Columns", NewInteger(int64(columns)))
	dictionary := NewDictionary()
	dictionary.Set("Filter", NewName("FlateDecode"))
	dictionary.Set("DecodeParms", parameters)
	return NewStream(dictionary, data).Decode()
}

// applyPNGPredictor reverses PNG prediction filters.
// PNG encoded data has a filter byte at the start of each row.
// Filter types: 0=None, 1=Sub, 2=Up, 3=Average, 4=Paeth
//
// This implementation requires BitsPerComponent=8 (one byte per component).
// The caller must validate BitsPerComponent before calling this function.
func applyPNGPredictor(data []byte, columns int) ([]byte, error) {
	if columns <= 0 || columns > 100_000 {
		return nil, fmt.Errorf("PNG predictor: columns %d out of valid range (1-100000)", columns)
	}
	return applyPNGPredictorBytes(data, columns, 1)
}

// paethPredictor implements the Paeth predictor algorithm from PNG spec.
func paethPredictor(left, up, upLeft byte) byte {
	iLeft := int(left)
	iUp := int(up)
	iUpLeft := int(upLeft)

	p := iLeft + iUp - iUpLeft
	pLeft := abs(p - iLeft)
	pUp := abs(p - iUp)
	pUpLeft := abs(p - iUpLeft)

	if pLeft <= pUp && pLeft <= pUpLeft {
		return left
	}
	if pUp <= pUpLeft {
		return up
	}
	return upLeft
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// maxXRefEntries bounds the cross-reference entries one document may declare
// in total, across every section of its /Prev and /XRefStm chain. An entry of
// an XRef stream with zero-width fields takes no data and one with narrow
// fields compresses to almost nothing, so neither the file size nor a
// per-section limit bounds the table: a chain of sections could each declare
// the maximum. The budget is twice the object count pdfium accepts (1<<20),
// so a document at that limit can still list every object in two sections
// (a linearized file or one with a full-table update); the merged table then
// takes about 140 MiB.
const maxXRefEntries = 2_000_000

// errXRefEntryBudget reports that the cross-reference sections of one
// document declare more than maxXRefEntries entries.
var errXRefEntryBudget = fmt.Errorf("%w: cross-reference sections declare more than %d entries",
	ErrResourceLimitExceeded, maxXRefEntries)

// takeXRefEntries reserves n entries from the cross-reference entry budget
// before a section builds them. The parsers that read the sections of one
// document share the budget through xrefBudget; a parser without one checks
// each section against maxXRefEntries on its own.
func (p *Parser) takeXRefEntries(n int) error {
	if p.xrefBudget == nil {
		if n > maxXRefEntries {
			return errXRefEntryBudget
		}
		return nil
	}
	if n > *p.xrefBudget {
		return errXRefEntryBudget
	}
	*p.xrefBudget -= n
	return nil
}

// xrefStreamWidths reads the three /W field widths. Each must be an integer
// from 0 to 8: a wider field does not fit in an int64.
func xrefStreamWidths(wObj PdfObject) ([3]int, error) {
	var widths [3]int
	wArray, ok := wObj.(*Array)
	if !ok || wArray.Len() != 3 {
		return widths, fmt.Errorf("invalid /W array: must have 3 elements")
	}
	for i := range widths {
		width, ok := wArray.Get(i).(*Integer)
		if !ok || width.Value() < 0 || width.Value() > 8 {
			return widths, fmt.Errorf("invalid /W[%d]: must be an integer from 0 to 8", i)
		}
		widths[i] = int(width.Value())
	}
	return widths, nil
}

// xrefStreamIndex reads /Index as pairs of nonnegative start and count
// integers whose object numbers fit in an int32, so they also fit an int on
// 32-bit platforms.
func xrefStreamIndex(indexObj PdfObject) ([]int, error) {
	indexArray, ok := indexObj.(*Array)
	if !ok || indexArray.Len()%2 != 0 {
		return nil, fmt.Errorf("invalid /Index: must be an array of start and count pairs")
	}
	index := make([]int, 0, indexArray.Len())
	for i := 0; i < indexArray.Len(); i++ {
		value, ok := indexArray.Get(i).(*Integer)
		if !ok || value.Value() < 0 || value.Value() > math.MaxInt32 {
			return nil, fmt.Errorf("invalid /Index[%d]: must be a nonnegative integer", i)
		}
		index = append(index, int(value.Value()))
	}
	for i := 0; i < len(index); i += 2 {
		if index[i+1] > 0 && index[i+1]-1 > math.MaxInt32-index[i] {
			return nil, fmt.Errorf("invalid /Index pair %d: object numbers overflow", i/2)
		}
	}
	return index, nil
}

// maxXRefStreamEntries bounds the number of entries one cross-reference stream
// may declare.
//
// The truncation check in parseXRefStreamEntries only bounds work when the
// entries carry data: with /W [0 0 0] nothing is consumed, so the check never
// fires and the loop runs exactly as many times as /Index or /Size asks. A file
// of a few hundred bytes could then require billions of entries and die with an
// out-of-memory error. Real documents are orders of magnitude below this limit;
// folio's reader uses the same one for the same reason.
const maxXRefStreamEntries = 1_000_000

// xrefStreamEntryCount checks that an /Index declares at most
// maxXRefStreamEntries entries in total, across all pairs.
func xrefStreamEntryCount(index []int) error {
	var total int64
	for i := 1; i < len(index); i += 2 {
		total += int64(index[i])
		if total > maxXRefStreamEntries {
			return fmt.Errorf("%w: xref stream declares more than %d entries", ErrResourceLimitExceeded, maxXRefStreamEntries)
		}
	}
	return nil
}

// parseXRefStreamEntries parses binary xref entries from decoded stream data.
//
// The /W array specifies field widths: [type_bytes field2_bytes field3_bytes]
//   - type (field 1): 0 = free, 1 = in-use, 2 = compressed
//   - field 2: For type 1: byte offset. For type 2: object stream number.
//   - field 3: For type 1: generation. For type 2: index in object stream.
//
// The /Index array specifies object ranges: [start1 count1 start2 count2 ...]
// Default: [0 Size]
//
// Reference: PDF 1.7 specification, Section 7.5.8.2 and 7.5.8.3.
func (p *Parser) parseXRefStreamEntries(dict *Dictionary, data []byte) (*XRefTable, error) {
	// Get /W array (field widths)
	wObj := dict.Get("W")
	if wObj == nil {
		return nil, fmt.Errorf("xref stream missing /W array")
	}
	widths, err := xrefStreamWidths(wObj)
	if err != nil {
		return nil, err
	}
	w1, w2, w3 := widths[0], widths[1], widths[2]
	entrySize := w1 + w2 + w3

	// Note: entrySize == 0 is valid per PDF spec. When all widths are 0,
	// all fields use defaults: type=1 (in-use), offset=0, generation=0.
	// This is used in stub xref streams that rely on /Prev chain.
	// No data is consumed in that case, so the entry count alone decides how
	// much work the loop below does: maxXRefStreamEntries bounds it.

	// Get /Index array (object ranges) - default is [0 Size]
	var index []int
	indexObj := dict.Get("Index")
	if indexObj != nil {
		index, err = xrefStreamIndex(indexObj)
		if err != nil {
			return nil, err
		}
	} else {
		// Default: [0 Size]
		size := dict.GetInteger("Size")
		if size <= 0 {
			return nil, fmt.Errorf("xref stream missing or invalid /Size")
		}
		if size > maxXRefStreamEntries {
			return nil, fmt.Errorf("%w: xref stream declares more than %d entries", ErrResourceLimitExceeded, maxXRefStreamEntries)
		}
		index = []int{0, int(size)}
	}
	if err := xrefStreamEntryCount(index); err != nil {
		return nil, err
	}

	// Reserve the declared entries from the document's budget before building
	// the table: the per-stream cap above does not bound a /Prev or /XRefStm
	// chain of streams. Also require the data to hold every declared entry.
	// All-zero widths are allowed (each entry then takes the defaults) but
	// consume no data, so only the caps limit them.
	total := 0
	for i := 1; i < len(index); i += 2 {
		total += index[i]
	}
	if err := p.takeXRefEntries(total); err != nil {
		return nil, err
	}
	if entrySize > 0 && total > len(data)/entrySize {
		return nil, fmt.Errorf("xref stream data truncated: %d entries of %d bytes need more than %d bytes",
			total, entrySize, len(data))
	}

	// Parse entries
	table := NewXRefTable()
	offset := 0

	for i := 0; i < len(index); i += 2 {
		startNum := index[i]
		count := index[i+1]

		for j := 0; j < count; j++ {
			objectNum := startNum + j

			if offset+entrySize > len(data) {
				return nil, fmt.Errorf("xref stream data truncated at object %d", objectNum)
			}

			// Read entry fields
			entryData := data[offset : offset+entrySize]
			offset += entrySize

			// Parse fields according to widths
			var type_, field2, field3 int64

			pos := 0
			if w1 > 0 {
				type_ = readBigEndianInt(entryData[pos : pos+w1])
				pos += w1
			} else {
				type_ = 1 // Default type is 1 (in-use)
			}

			if w2 > 0 {
				field2 = readBigEndianInt(entryData[pos : pos+w2])
				pos += w2
			}

			if w3 > 0 {
				field3 = readBigEndianInt(entryData[pos : pos+w3])
			}

			// Create xref entry based on type
			var entry *XRefEntry
			switch type_ {
			case 0:
				// Free entry
				entry = NewXRefEntry(objectNum, XRefEntryFree, field2, int(field3))

			case 1:
				// In-use entry: field2 = byte offset, field3 = generation
				entry = NewXRefEntry(objectNum, XRefEntryInUse, field2, int(field3))

			case 2:
				// Compressed entry: field2 = object stream num, field3 = index
				entry = NewXRefEntry(objectNum, XRefEntryCompressed, field2, int(field3))

			default:
				return nil, fmt.Errorf("invalid xref entry type %d for object %d", type_, objectNum)
			}

			table.AddEntry(entry)
		}
	}

	return table, nil
}

// readBigEndianInt reads a big-endian integer from bytes.
func readBigEndianInt(data []byte) int64 {
	var result int64
	for _, b := range data {
		result = (result << 8) | int64(b)
	}
	return result
}
