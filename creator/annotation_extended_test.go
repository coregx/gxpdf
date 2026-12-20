package creator

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTextAnnotationExtendedSetters(t *testing.T) {
	modified := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	note := NewTextAnnotation(10, 20, "hello")
	if got := note.SetRect([4]float64{30, 40, 10, 20}); got != note {
		t.Fatal("SetRect did not return the receiver for chaining")
	}
	note.SetName("n1").SetIcon("Comment").SetModified(modified).SetFlags(4)

	c := New()
	page, err := c.NewPage()
	require.NoError(t, err)
	require.NoError(t, page.AddTextAnnotation(note))

	domain := note.toDomain()
	assert.Equal(t, [4]float64{10, 20, 30, 40}, domain.Rect)
	assert.Equal(t, "n1", domain.Name)
	assert.Equal(t, "Comment", domain.Icon)
	assert.Equal(t, modified, domain.Modified)
	assert.Equal(t, 4, domain.Flags)
}

func TestTextAnnotationDefaultRectUnchanged(t *testing.T) {
	note := NewTextAnnotation(100, 200, "x")
	domain := note.toDomain()
	assert.Equal(t, [4]float64{100, 200, 120, 220}, domain.Rect)
	assert.Empty(t, domain.Name)
	assert.Empty(t, domain.Icon)
	assert.True(t, domain.Modified.IsZero())
	assert.Zero(t, domain.Flags)
}

func TestTextAnnotationInvalidRectRejected(t *testing.T) {
	note := NewTextAnnotation(10, 20, "x").SetRect([4]float64{10, 10, 10, 20})
	c := New()
	page, err := c.NewPage()
	require.NoError(t, err)
	assert.Error(t, page.AddTextAnnotation(note))
}
