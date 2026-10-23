package types

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"runtime"
	"testing"
)

// jpegWithHeaderSize encodes a small JPEG and rewrites the size in its frame
// header to width x height, as a hostile file may.
func jpegWithHeaderSize(t *testing.T, gray bool, width, height int) []byte {
	t.Helper()
	var src image.Image = image.NewRGBA(image.Rect(0, 0, 16, 16))
	if gray {
		src = image.NewGray(image.Rect(0, 0, 16, 16))
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, src, nil); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	sof := bytes.Index(data, []byte{0xFF, 0xC0})
	if sof < 0 {
		t.Fatal("no baseline frame header")
	}
	// Marker, length (2), precision (1), height (2), width (2).
	data[sof+5], data[sof+6] = byte(height>>8), byte(height)
	data[sof+7], data[sof+8] = byte(width>>8), byte(width)
	return data
}

// TestImage_ToGoImageBoundsTheJPEGHeader decodes JPEGs whose frame header
// claims more samples than maxJPEGDecodedBytes: they are rejected before the
// decoder allocates the image, which took 128 MB for the first one and 206 MB
// for the second.
func TestImage_ToGoImageBoundsTheJPEGHeader(t *testing.T) {
	tests := []struct {
		name          string
		gray          bool
		width, height int
	}{
		{name: "RGB just past the limit", width: 9460, height: 9460}, // 3 x 9460^2 > 256 MiB
		{name: "RGB far past the limit", width: 12000, height: 12000},
		{name: "gray past the limit", gray: true, width: 17000, height: 17000},
		{name: "largest header", width: 65535, height: 65535},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			img, err := NewImage(jpegWithHeaderSize(t, tt.gray, tt.width, tt.height), 16, 16, "DeviceRGB", 8, "/DCTDecode")
			if err != nil {
				t.Fatal(err)
			}
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			_, err = img.ToGoImage()
			runtime.ReadMemStats(&after)
			if !errors.Is(err, ErrImageTooLarge) {
				t.Fatalf("ToGoImage error = %v, want ErrImageTooLarge", err)
			}
			if delta := after.TotalAlloc - before.TotalAlloc; delta > 16<<20 {
				t.Fatalf("ToGoImage allocated %d bytes", delta)
			}
		})
	}

	t.Run("JPEG within the limit", func(t *testing.T) {
		img, err := NewImage(jpegWithHeaderSize(t, false, 16, 16), 16, 16, "DeviceRGB", 8, "/DCTDecode")
		if err != nil {
			t.Fatal(err)
		}
		goImg, err := img.ToGoImage()
		if err != nil {
			t.Fatal(err)
		}
		if b := goImg.Bounds(); b.Dx() != 16 || b.Dy() != 16 {
			t.Fatalf("decoded %v, want 16 x 16", b)
		}
	})
}

// TestImage_ToGoImageDimensionsPastInt32 converts raw images whose width x
// height does not fit a 32-bit int. On 32-bit platforms the product wrapped
// negative, passed the data length check, and image.NewGray panicked.
func TestImage_ToGoImageDimensionsPastInt32(t *testing.T) {
	for _, colorSpace := range []string{"DeviceGray", "DeviceRGB"} {
		img, err := NewImage(make([]byte, 1024), 65536, 32768, colorSpace, 8, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := img.ToGoImage(); err == nil {
			t.Errorf("%s: ToGoImage of 65536 x 32768 from 1 KB: want an error", colorSpace)
		}
	}
}
