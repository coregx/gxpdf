package extractor

import (
	"context"
	"errors"
	"fmt"

	"github.com/coregx/gxpdf/internal/parser"
)

// pageContent returns the decoded content of page: its /Contents stream, or
// the streams of its /Contents array joined with a space between them. ISO
// 32000 reads an array of content streams as their concatenation, one
// content stream split into parts.
//
// The content of the whole page, the spaces joining the parts of a /Contents
// array included, is held to the limit of one decoded stream. The per-stream
// limit alone did not bound a page: its /Contents array may name the same
// stream any number of times, and every element was decoded and appended
// again.
func pageContent(ctx context.Context, reader *parser.Reader, page *parser.Dictionary) ([]byte, error) {
	return pageContentWithLimit(ctx, reader, page, parser.DefaultStreamDecodeOptions().MaxDecodedBytes)
}

// pageContentWithLimit is pageContent with maxBytes as the limit on the
// decoded content of the page.
func pageContentWithLimit(ctx context.Context, reader *parser.Reader, page *parser.Dictionary, maxBytes int64) ([]byte, error) {
	ctx = contextOrBackground(ctx)
	contentsObj := page.Get("Contents")
	if contentsObj == nil {
		return []byte{}, nil // a page without content
	}
	if ref, ok := contentsObj.(*parser.IndirectReference); ok {
		resolved, err := reader.GetObjectWithContext(ctx, ref.Number)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve contents reference: %w", err)
		}
		contentsObj = resolved
	}

	options := parser.DefaultStreamDecodeOptions()
	options.MaxDecodedBytes = maxBytes

	switch obj := contentsObj.(type) {
	case *parser.Stream:
		content, err := obj.DecodeWithContext(ctx, options)
		if err != nil {
			if errors.Is(err, parser.ErrStreamDecodeLimit) {
				return nil, fmt.Errorf("%w: page content stream: %w", ErrResourceLimitExceeded, err)
			}
			return nil, fmt.Errorf("failed to decode content stream: %w", err)
		}
		return content, nil

	case *parser.Array:
		var all []byte
		// decoded counts the bytes returned so far, the separator after every
		// part included: it is part of the page buffer. Counting it keeps a
		// long array of empty streams from returning more than maxBytes.
		var decoded int64
		for i := 0; i < obj.Len(); i++ {
			streamRef := obj.Get(i)
			if streamRef == nil {
				return nil, fmt.Errorf("content stream %d is null", i)
			}
			if ref, ok := streamRef.(*parser.IndirectReference); ok {
				resolved, err := reader.GetObjectWithContext(ctx, ref.Number)
				if err != nil {
					return nil, fmt.Errorf("failed to resolve content stream %d: %w", i, err)
				}
				streamRef = resolved
			}
			stream, ok := streamRef.(*parser.Stream)
			if !ok {
				return nil, fmt.Errorf("content stream %d is %T, want Stream", i, streamRef)
			}
			if decoded >= maxBytes {
				return nil, pageContentLimitError(i, maxBytes, nil)
			}

			// Decode each part with what is left of the page's budget after
			// reserving the space that follows the part, so a part past the
			// limit is not decoded in full only to be dropped. The decoder also
			// compares the encoded size with its limit, so the limit is never
			// below that size: a part that shrinks when decoded
			// (ASCIIHexDecode halves it) is judged by its decoded size.
			remaining := maxBytes - decoded - 1
			// Not the min/max builtins: a test file of this package declares
			// its own min(int, int).
			limit := remaining
			if encoded := int64(len(stream.Content())); encoded > limit {
				limit = encoded
			}
			limit = clampInt64(limit, 1, maxBytes)
			options.MaxDecodedBytes = limit
			content, err := stream.DecodeWithContext(ctx, options)
			if err != nil {
				if errors.Is(err, parser.ErrStreamDecodeLimit) {
					return nil, pageContentLimitError(i, maxBytes, err)
				}
				return nil, fmt.Errorf("failed to decode content stream %d: %w", i, err)
			}
			if int64(len(content)) > remaining {
				return nil, pageContentLimitError(i, maxBytes, nil)
			}
			decoded += int64(len(content)) + 1
			all = append(all, content...)
			all = append(all, ' ') // keeps the last token of one part from joining the next
		}
		return all, nil

	default:
		return nil, fmt.Errorf("unexpected Contents type: %T", obj)
	}
}

// clampInt64 returns v limited to the range [lo, hi].
func clampInt64(v, lo, hi int64) int64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// pageContentLimitError reports that content stream i takes the decoded
// content of a page past maxBytes. It wraps ErrResourceLimitExceeded and, when
// decoding the part hit the limit, the decode error.
func pageContentLimitError(i int, maxBytes int64, decodeErr error) error {
	if decodeErr != nil {
		return fmt.Errorf("%w: page content stream %d (limit %d decoded bytes): %w",
			ErrResourceLimitExceeded, i, maxBytes, decodeErr)
	}
	return fmt.Errorf("%w: content stream %d takes the page content past %d decoded bytes",
		ErrResourceLimitExceeded, i, maxBytes)
}
