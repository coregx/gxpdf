package incremental

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"sort"

	"github.com/coregx/gxpdf/internal/parser"
)

const (
	// maxPDFInteger is the largest signed 32-bit PDF integer, used as the
	// upper bound for object numbers and trailer /Size arithmetic.
	maxPDFInteger int64 = 1<<31 - 1
	// maxClassicXRefOffset is the largest offset a 10-digit classic xref entry
	// can encode.
	maxClassicXRefOffset int64 = 9999999999
)

type xrefStyle int

const (
	xrefStyleClassic xrefStyle = iota
	xrefStyleStream
)

type xrefEntry struct {
	objNum int
	offset int64
	gen    int
}

// nextObjectNumber returns the first free object number above every existing
// xref entry (classic, free, compressed and xref-stream entries) and above the
// trailer /Size. Arithmetic is checked against the PDF integer limit.
func nextObjectNumber(r *parser.Reader, trailer *parser.Dictionary) (int64, error) {
	var maxUsed int64
	if xt := r.XRefTable(); xt != nil {
		for num := range xt.Entries {
			if num > 0 && int64(num) > maxUsed {
				maxUsed = int64(num)
			}
		}
	}
	next := maxUsed + 1
	if sizeObj := trailer.Get("Size"); sizeObj != nil {
		sizeVal, ok := integerValue(r, sizeObj, 32)
		if !ok || sizeVal < 0 {
			return 0, fmt.Errorf("%w: invalid trailer /Size", ErrCorrupted)
		}
		if sizeVal > next {
			next = sizeVal
		}
	}
	if next < 1 {
		next = 1
	}
	if next > maxPDFInteger-2 {
		return 0, fmt.Errorf("%w: object number space exhausted (next %d)", ErrResourceLimit, next)
	}
	return next, nil
}

func integerValue(r *parser.Reader, obj parser.PdfObject, depth int) (int64, bool) {
	if v, ok := resolveObject(r, obj, depth).(*parser.Integer); ok && v != nil {
		return v.Value(), true
	}
	return 0, false
}

// detectXRefStyle inspects the startxref target and reports whether the newest
// cross-reference section is a classic xref table or an xref stream object.
func detectXRefStyle(src io.ReadSeeker, absOffset, fileSize int64) (xrefStyle, error) {
	if absOffset < 0 || absOffset >= fileSize {
		return 0, fmt.Errorf("%w: startxref offset out of range", ErrCorrupted)
	}
	if _, err := src.Seek(absOffset, io.SeekStart); err != nil {
		return 0, fmt.Errorf("%w: seek to xref: %v", ErrCorrupted, err)
	}
	n := 16
	if remaining := fileSize - absOffset; remaining < int64(n) {
		n = int(remaining)
	}
	buf := make([]byte, n)
	read, err := io.ReadFull(src, buf)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return 0, fmt.Errorf("%w: read xref header: %v", ErrCorrupted, err)
	}
	buf = buf[:read]
	i := 0
	for i < len(buf) && isWhitespaceByte(buf[i]) {
		i++
	}
	rest := buf[i:]
	if len(rest) >= 4 && string(rest[:4]) == "xref" &&
		(len(rest) == 4 || isWhitespaceByte(rest[4])) {
		return xrefStyleClassic, nil
	}
	if len(rest) > 0 && rest[0] >= '0' && rest[0] <= '9' {
		return xrefStyleStream, nil
	}
	return 0, fmt.Errorf("%w: unrecognized cross-reference section style", ErrCorrupted)
}

func isWhitespaceByte(b byte) bool {
	switch b {
	case 0, '\t', '\n', '\f', '\r', ' ':
		return true
	default:
		return false
	}
}

func appendClassicXRef(
	dst *bytes.Buffer,
	trailer *parser.Dictionary,
	fileSize, headerOffset, prevStartXRef int64,
	annotNum, annotOffset int64,
	pageObjNum int,
	pageOffset int64,
	pageGen int,
) error {
	if annotNum <= 0 || annotOffset < 0 || pageOffset < 0 {
		return fmt.Errorf("%w: invalid incremental offsets", ErrCorrupted)
	}
	if annotOffset > maxClassicXRefOffset || pageOffset > maxClassicXRefOffset {
		return fmt.Errorf("%w: offset exceeds classic xref capacity", ErrResourceLimit)
	}
	xrefOffset := fileSize + int64(dst.Len()) - headerOffset
	if xrefOffset < 0 {
		return fmt.Errorf("%w: invalid xref offset", ErrCorrupted)
	}

	entries := []xrefEntry{
		{objNum: pageObjNum, offset: pageOffset, gen: pageGen},
		{objNum: int(annotNum), offset: annotOffset, gen: 0},
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].objNum < entries[j].objNum })
	if entries[0].objNum == entries[1].objNum {
		return fmt.Errorf("%w: duplicate new xref object number %d", ErrCorrupted, entries[0].objNum)
	}

	dst.WriteString("xref\n")
	for _, e := range entries {
		if e.offset > maxClassicXRefOffset {
			return fmt.Errorf("%w: offset exceeds classic xref capacity", ErrResourceLimit)
		}
		if e.gen < 0 || e.gen > 65535 {
			return fmt.Errorf("%w: generation %d out of range", ErrCorrupted, e.gen)
		}
		fmt.Fprintf(dst, "%d 1\n%010d %05d n \n", e.objNum, e.offset, e.gen)
	}

	trailerClone, err := cloneTrailer(trailer, []string{"Prev", "Size", "XRefStm"})
	if err != nil {
		return err
	}
	trailerClone.SetInteger("Size", annotNum+1)
	trailerClone.SetInteger("Prev", prevStartXRef)
	dst.WriteString("trailer\n")
	if _, err := trailerClone.WriteTo(dst); err != nil {
		return fmt.Errorf("serialize trailer: %w", err)
	}
	dst.WriteByte('\n')
	fmt.Fprintf(dst, "startxref\n%d\n", xrefOffset)
	dst.WriteString("%%EOF\n")
	return nil
}

func appendXRefStream(
	dst *bytes.Buffer,
	trailer *parser.Dictionary,
	fileSize, headerOffset, prevStartXRef int64,
	annotNum, annotOffset int64,
	pageObjNum int,
	pageOffset int64,
	pageGen int,
) error {
	if annotNum <= 0 || annotOffset < 0 || pageOffset < 0 {
		return fmt.Errorf("%w: invalid incremental offsets", ErrCorrupted)
	}
	xrefObjNum := annotNum + 1
	newSize := xrefObjNum + 1
	if newSize > maxPDFInteger {
		return fmt.Errorf("%w: object number space exhausted", ErrResourceLimit)
	}
	xrefOffset := fileSize + int64(dst.Len()) - headerOffset
	if xrefOffset < 0 {
		return fmt.Errorf("%w: invalid xref offset", ErrCorrupted)
	}

	entries := []xrefEntry{
		{objNum: pageObjNum, offset: pageOffset, gen: pageGen},
		{objNum: int(annotNum), offset: annotOffset, gen: 0},
		{objNum: int(xrefObjNum), offset: xrefOffset, gen: 0},
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].objNum < entries[j].objNum })
	for i := 1; i < len(entries); i++ {
		if entries[i].objNum == entries[i-1].objNum {
			return fmt.Errorf("%w: duplicate new xref object number %d", ErrCorrupted, entries[i].objNum)
		}
	}

	data := encodeXRefStreamEntries(entries)
	indexArr := parser.NewArray()
	for _, sec := range contiguousSections(entries) {
		indexArr.Append(parser.NewInteger(sec.start))
		indexArr.Append(parser.NewInteger(sec.count))
	}
	wArr := parser.NewArray()
	wArr.Append(parser.NewInteger(1))
	wArr.Append(parser.NewInteger(8))
	wArr.Append(parser.NewInteger(2))

	dict, err := cloneTrailer(trailer, []string{
		"Prev", "Size", "XRefStm", "Type", "W", "Index", "Length",
		"Filter", "DecodeParms", "DL", "F", "FFilter", "FDecodeParms",
	})
	if err != nil {
		return err
	}
	dict.SetName("Type", "XRef")
	dict.SetInteger("Size", newSize)
	dict.Set("W", wArr)
	dict.Set("Index", indexArr)
	dict.SetInteger("Prev", prevStartXRef)
	dict.SetInteger("Length", int64(len(data)))

	fmt.Fprintf(dst, "%d 0 obj\n", xrefObjNum)
	if _, err := dict.WriteTo(dst); err != nil {
		return fmt.Errorf("serialize xref stream dictionary: %w", err)
	}
	dst.WriteString("\nstream\n")
	dst.Write(data)
	dst.WriteString("\nendstream\nendobj\n")
	fmt.Fprintf(dst, "startxref\n%d\n", xrefOffset)
	dst.WriteString("%%EOF\n")
	return nil
}

func cloneTrailer(trailer *parser.Dictionary, removeKeys []string) (*parser.Dictionary, error) {
	clone := trailer.Clone()
	if clone == nil {
		return nil, fmt.Errorf("%w: trailer could not be cloned", ErrCorrupted)
	}
	for _, key := range removeKeys {
		clone.Remove(key)
	}
	return clone, nil
}

type xrefSection struct {
	start int64
	count int64
}

// contiguousSections groups sorted entries into contiguous object-number runs.
func contiguousSections(entries []xrefEntry) []xrefSection {
	sections := make([]xrefSection, 0, len(entries))
	for i, e := range entries {
		num := int64(e.objNum)
		if i == 0 || num != sections[len(sections)-1].start+sections[len(sections)-1].count {
			sections = append(sections, xrefSection{start: num, count: 1})
			continue
		}
		sections[len(sections)-1].count++
	}
	return sections
}

// encodeXRefStreamEntries encodes entries with /W [1 8 2]: type 1, 8-byte
// big-endian offset, 2-byte big-endian generation.
func encodeXRefStreamEntries(entries []xrefEntry) []byte {
	const entrySize = 11
	data := make([]byte, 0, len(entries)*entrySize)
	for _, e := range entries {
		var entry [entrySize]byte
		entry[0] = 1
		binary.BigEndian.PutUint64(entry[1:9], uint64(e.offset))
		binary.BigEndian.PutUint16(entry[9:11], uint16(e.gen))
		data = append(data, entry[:]...)
	}
	return data
}
