package extractor

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/coregx/gxpdf/internal/parser"
)

func TestPageContentWithLimit(t *testing.T) {
	plain := func(data string) *parser.Stream {
		return parser.NewStream(parser.NewDictionary(), []byte(data))
	}
	withFilter := func(filter string, data []byte) *parser.Stream {
		dict := parser.NewDictionary()
		dict.Set("Filter", parser.NewName(filter))
		return parser.NewStream(dict, data)
	}
	flate := func(data string) *parser.Stream {
		var buf bytes.Buffer
		w := zlib.NewWriter(&buf)
		if _, err := w.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return withFilter("FlateDecode", buf.Bytes())
	}
	array := func(parts ...*parser.Stream) *parser.Array {
		arr := parser.NewArray()
		for _, part := range parts {
			arr.Append(part)
		}
		return arr
	}
	repeated := plain("q Q ")

	tests := []struct {
		name     string
		limit    int64 // 10 when zero
		contents parser.PdfObject
		want     string // when wantErr is nil
		wantErr  []error
	}{
		{
			name:     "single stream",
			contents: plain("BT ET"),
			want:     "BT ET",
		},
		{
			name:     "parts joined with a space",
			contents: array(plain("BT"), plain("ET")),
			want:     "BT ET ",
		},
		{
			// The separators are part of the page buffer: 5+1+5+1 = 12.
			name:     "parts fill the limit exactly with separators",
			limit:    12,
			contents: array(plain("aaaaa"), plain("bbbbb")),
			want:     "aaaaa bbbbb ",
		},
		{
			name:     "parts cross the limit once the separators are counted",
			contents: array(plain("aaaaa"), plain("bbbbb")),
			wantErr:  []error{ErrResourceLimitExceeded},
		},
		{
			name:     "empty part after the limit is filled",
			limit:    13,
			contents: array(plain("aaaaa"), plain("bbbbb"), plain("")),
			want:     "aaaaa bbbbb  ",
		},
		{
			name: "empty streams within the limit",
			contents: array(func() []*parser.Stream {
				parts := make([]*parser.Stream, 10)
				for i := range parts {
					parts[i] = plain("")
				}
				return parts
			}()...),
			want: strings.Repeat(" ", 10),
		},
		{
			name: "empty streams repeated past the limit",
			contents: array(func() []*parser.Stream {
				parts := make([]*parser.Stream, 1000)
				for i := range parts {
					parts[i] = plain("")
				}
				return parts
			}()...),
			wantErr: []error{ErrResourceLimitExceeded},
		},
		{
			// Seven bytes of budget left; the part is eleven bytes encoded but
			// five decoded, so it fits.
			name:     "hex part larger encoded than the budget left",
			limit:    12,
			contents: array(plain("aaaaa"), withFilter("ASCIIHexDecode", []byte("6262626262>"))),
			want:     "aaaaa bbbbb ",
		},
		{
			name:     "one byte over the limit",
			contents: array(plain("aaaaa"), plain("bbbbbb")),
			wantErr:  []error{ErrResourceLimitExceeded},
		},
		{
			name:     "single stream past the limit",
			contents: plain("0123456789X"),
			wantErr:  []error{ErrResourceLimitExceeded, parser.ErrStreamDecodeLimit},
		},
		{
			// The decoder's own limit is the page limit here: the encoded
			// part is larger than everything the page may hold.
			name:     "encoded part larger than the page limit",
			contents: array(plain(strings.Repeat("a", 11))),
			wantErr:  []error{ErrResourceLimitExceeded, parser.ErrStreamDecodeLimit},
		},
		{
			name: "same stream repeated past the limit",
			contents: array(func() []*parser.Stream {
				parts := make([]*parser.Stream, 1000)
				for i := range parts {
					parts[i] = repeated
				}
				return parts
			}()...),
			wantErr: []error{ErrResourceLimitExceeded},
		},
		{
			// The decoder stops at the budget left instead of decoding the
			// whole part.
			name:     "compressed part decodes past the budget left",
			limit:    40,
			contents: array(plain("aaaaa"), flate(strings.Repeat("x", 100))),
			wantErr:  []error{ErrResourceLimitExceeded, parser.ErrStreamDecodeLimit},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page := parser.NewDictionary()
			page.Set("Contents", tt.contents)
			limit := tt.limit
			if limit == 0 {
				limit = 10
			}
			got, err := pageContentWithLimit(context.Background(), nil, page, limit)
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("pageContentWithLimit: %v", err)
				}
				if string(got) != tt.want {
					t.Fatalf("pageContentWithLimit = %q, want %q", got, tt.want)
				}
				return
			}
			for _, want := range tt.wantErr {
				if !errors.Is(err, want) {
					t.Errorf("pageContentWithLimit error = %v, want %v", err, want)
				}
			}
		})
	}
}
