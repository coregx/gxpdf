package incremental

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	maxExistingAnnotations = 100000
	maxContentsBytes       = 1 << 20 // 1 MiB
	maxFieldBytes          = 4096
	maxIconBytes           = 256
)

func validateTextAnnotation(a *TextAnnotation) error {
	for _, v := range [...]float64{a.X1, a.Y1, a.X2, a.Y2} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return fmt.Errorf("annotation rectangle must be finite")
		}
	}
	if !(a.X1 < a.X2 && a.Y1 < a.Y2) {
		return fmt.Errorf("annotation rectangle must be normalized and have positive width and height")
	}
	if err := validateTextField("contents", a.Contents, maxContentsBytes); err != nil {
		return err
	}
	if err := validateTextField("title", a.Title, maxFieldBytes); err != nil {
		return err
	}
	if err := validateTextField("name", a.Name, maxFieldBytes); err != nil {
		return err
	}
	if err := validateTextField("modified", a.Modified, maxFieldBytes); err != nil {
		return err
	}
	icon := strings.TrimPrefix(a.Icon, "/")
	if err := validateTextField("icon", icon, maxIconBytes); err != nil {
		return err
	}
	if a.Icon != "" && icon == "" {
		return fmt.Errorf("icon name must not be empty after '/'")
	}
	switch len(a.Color) {
	case 0:
	case 1, 3, 4:
		for _, c := range a.Color {
			if math.IsNaN(c) || math.IsInf(c, 0) || c < 0 || c > 1 {
				return fmt.Errorf("annotation color components must be finite values in [0, 1]")
			}
		}
	default:
		return fmt.Errorf("annotation color must have 1, 3 or 4 components, got %d", len(a.Color))
	}
	return nil
}

func validateTextField(name, value string, maxLen int) error {
	if len(value) > maxLen {
		return fmt.Errorf("annotation %s exceeds %d bytes: %w", name, maxLen, ErrResourceLimit)
	}
	if !utf8.ValidString(value) {
		return fmt.Errorf("annotation %s is not valid UTF-8", name)
	}
	return nil
}

// serializeTextAnnotation returns the text annotation dictionary body (without
// the enclosing indirect object header/endobj).
func serializeTextAnnotation(a *TextAnnotation, pageObjNum, pageGen int) string {
	var b strings.Builder
	b.WriteString("<< /Type /Annot /Subtype /Text")
	b.WriteString(" /Rect [")
	b.WriteString(formatPDFNumber(a.X1))
	b.WriteByte(' ')
	b.WriteString(formatPDFNumber(a.Y1))
	b.WriteByte(' ')
	b.WriteString(formatPDFNumber(a.X2))
	b.WriteByte(' ')
	b.WriteString(formatPDFNumber(a.Y2))
	b.WriteByte(']')
	b.WriteString(" /Contents ")
	b.WriteString(encodeTextString(a.Contents))
	if a.Title != "" {
		b.WriteString(" /T ")
		b.WriteString(encodeTextString(a.Title))
	}
	if a.Name != "" {
		b.WriteString(" /NM ")
		b.WriteString(encodeTextString(a.Name))
	}
	icon := strings.TrimPrefix(a.Icon, "/")
	if icon == "" {
		icon = "Comment"
	}
	b.WriteString(" /Name ")
	b.WriteString(encodePDFName(icon))
	if len(a.Color) > 0 {
		b.WriteString(" /C [")
		for i, c := range a.Color {
			if i > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(formatPDFNumber(c))
		}
		b.WriteByte(']')
	}
	if a.Open {
		b.WriteString(" /Open true")
	} else {
		b.WriteString(" /Open false")
	}
	if a.Modified != "" {
		b.WriteString(" /M ")
		b.WriteString(encodeTextString(a.Modified))
	}
	b.WriteString(" /F 4")
	fmt.Fprintf(&b, " /P %d %d R", pageObjNum, pageGen)
	b.WriteString(" >>")
	return b.String()
}

func formatPDFNumber(v float64) string {
	if v == 0 {
		v = 0 // normalize negative zero
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// encodeTextString encodes a Go UTF-8 string as a PDF text string: printable
// ASCII becomes an escaped literal string, anything else becomes a UTF-16BE
// hex string with a byte order mark.
func encodeTextString(s string) string {
	if s == "" {
		return "()"
	}
	printable := true
	for _, r := range s {
		if r < 0x20 || r > 0x7E {
			printable = false
			break
		}
	}
	if printable {
		var b strings.Builder
		b.Grow(len(s) + 2)
		b.WriteByte('(')
		for i := 0; i < len(s); i++ {
			c := s[i]
			if c == '\\' || c == '(' || c == ')' {
				b.WriteByte('\\')
			}
			b.WriteByte(c)
		}
		b.WriteByte(')')
		return b.String()
	}
	units := utf16.Encode([]rune(s))
	var b strings.Builder
	b.Grow(6 + len(units)*4)
	b.WriteString("<FEFF")
	for _, u := range units {
		fmt.Fprintf(&b, "%04X", u)
	}
	b.WriteByte('>')
	return b.String()
}

// encodePDFName encodes a PDF name value with its leading slash
// (ISO 32000-1 §7.3.5).
func encodePDFName(name string) string {
	name = strings.TrimPrefix(name, "/")
	var b strings.Builder
	b.WriteByte('/')
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c <= 0x20 || c >= 0x7F || strings.IndexByte("()<>[]{}/%#", c) >= 0 {
			fmt.Fprintf(&b, "#%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}
