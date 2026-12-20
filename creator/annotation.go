package creator

import (
	"time"

	"github.com/coregx/gxpdf/internal/document"
)

// TextAnnotation represents a sticky note annotation in the Creator API.
//
// Text annotations appear as icons (sticky notes) on PDF pages.
// When clicked, they display pop-up text.
//
// Example:
//
//	note := creator.NewTextAnnotation(100, 700, "This is a comment")
//	note.SetAuthor("John Doe")
//	note.SetColor(creator.Yellow)
//	note.SetOpen(true)
//	page.AddTextAnnotation(note)
type TextAnnotation struct {
	x        float64 // X coordinate (from left)
	y        float64 // Y coordinate (from bottom)
	contents string  // Pop-up text
	author   string  // Author name
	color    Color   // Annotation color
	open     bool    // Open by default?

	rect     [4]float64 // Explicit icon rectangle [x1 y1 x2 y2], normalized
	useRect  bool       // True when SetRect set an explicit rectangle
	name     string     // Annotation name (/NM)
	icon     string     // Icon name (/Name), e.g. "Comment"
	modified time.Time  // Modification date (/M), zero omits
	flags    int        // Annotation flags (/F), zero omits
}

// NewTextAnnotation creates a new text annotation (sticky note).
//
// The annotation appears as a small icon (typically 20x20 points) at (x, y).
// When clicked, it displays the contents text in a pop-up.
//
// Parameters:
//   - x: Horizontal position in points (from left edge)
//   - y: Vertical position in points (from bottom edge)
//   - contents: Text to display in the pop-up
//
// Example:
//
//	note := creator.NewTextAnnotation(100, 700, "Review this section")
//	note.SetAuthor("Alice")
//	note.SetColor(creator.Yellow)
func NewTextAnnotation(x, y float64, contents string) *TextAnnotation {
	return &TextAnnotation{
		x:        x,
		y:        y,
		contents: contents,
		author:   "",
		color:    Yellow, // Default to yellow (like sticky notes)
		open:     false,
	}
}

// SetAuthor sets the author name for the annotation.
//
// This appears in the annotation properties and can be used to track
// who added the comment.
//
// Example:
//
//	note.SetAuthor("John Doe")
func (a *TextAnnotation) SetAuthor(author string) *TextAnnotation {
	a.author = author
	return a
}

// SetColor sets the annotation color.
//
// Common colors for sticky notes:
//   - Yellow (default)
//   - Red (important)
//   - Green (ok/approved)
//   - Blue (informational)
//
// Example:
//
//	note.SetColor(creator.Red) // Mark as important
func (a *TextAnnotation) SetColor(color Color) *TextAnnotation {
	a.color = color
	return a
}

// SetOpen sets whether the pop-up should be open by default.
//
// If true, the pop-up is visible when the PDF is opened.
// If false, the user must click the icon to see the text.
//
// Example:
//
//	note.SetOpen(true) // Show immediately
func (a *TextAnnotation) SetOpen(open bool) *TextAnnotation {
	a.open = open
	return a
}

// SetRect sets an explicit icon rectangle in PDF user-space coordinates.
//
// The rectangle is normalized so that the first x/y are the lower-left corner
// and the second x/y the upper-right corner. It overrides the 20x20 point
// icon placed at the constructor's (x, y).
func (a *TextAnnotation) SetRect(rect [4]float64) *TextAnnotation {
	x1, x2 := rect[0], rect[2]
	if x1 > x2 {
		x1, x2 = x2, x1
	}
	y1, y2 := rect[1], rect[3]
	if y1 > y2 {
		y1, y2 = y2, y1
	}
	a.rect = [4]float64{x1, y1, x2, y2}
	a.useRect = true
	return a
}

// SetName sets the annotation name (/NM), a unique identifier within the file.
func (a *TextAnnotation) SetName(name string) *TextAnnotation {
	a.name = name
	return a
}

// SetIcon sets the icon name (/Name) displayed for the annotation, for example
// "Comment" or "Note". Empty omits the icon entry (viewers default to Note).
func (a *TextAnnotation) SetIcon(icon string) *TextAnnotation {
	a.icon = icon
	return a
}

// SetModified sets the modification date (/M). A zero time omits the entry.
func (a *TextAnnotation) SetModified(t time.Time) *TextAnnotation {
	a.modified = t
	return a
}

// SetFlags sets the annotation flags (/F), for example 4 for Print.
// Zero omits the entry.
func (a *TextAnnotation) SetFlags(flags int) *TextAnnotation {
	a.flags = flags
	return a
}

// toDomain converts the Creator API annotation to a domain annotation.
func (a *TextAnnotation) toDomain() *document.TextAnnotation {
	rect := a.rect
	if !a.useRect {
		// Icon size is typically 20x20 points.
		const iconSize = 20.0
		rect = [4]float64{
			a.x,            // x1 (left)
			a.y,            // y1 (bottom)
			a.x + iconSize, // x2 (right)
			a.y + iconSize, // y2 (top)
		}
	}

	domainAnnot := document.NewTextAnnotation(rect, a.contents, a.author)
	domainAnnot.SetColor([3]float64{a.color.R, a.color.G, a.color.B})
	domainAnnot.SetOpen(a.open)
	domainAnnot.Name = a.name
	domainAnnot.Icon = a.icon
	domainAnnot.Modified = a.modified
	domainAnnot.Flags = a.flags

	return domainAnnot
}
