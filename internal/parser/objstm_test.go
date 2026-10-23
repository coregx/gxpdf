package parser

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// TestParseObjectStream tests the ParseObjectStream method with various scenarios.
func TestParseObjectStream(t *testing.T) {
	tests := []struct {
		name        string
		decodedData string
		numObjects  int
		firstOffset int
		wantObjects map[int]string // object number -> expected type/value
		wantErr     bool
		errContains string
	}{
		{
			name: "simple object stream with single integer",
			decodedData: "10 0 " + // Header: obj 10 at offset 0
				"42", // Object 10: integer 42
			numObjects:  1,
			firstOffset: 5, // "10 0 " = 5 bytes
			wantObjects: map[int]string{
				10: "integer:42",
			},
			wantErr: false,
		},
		{
			name: "object stream with names",
			decodedData: "5 0 6 5 " + // Header
				"/Type " + // Object 5
				"/Page", // Object 6
			numObjects:  2,
			firstOffset: 8,
			wantObjects: map[int]string{
				5: "name:Type",
				6: "name:Page",
			},
			wantErr: false,
		},
		{
			name: "object stream with booleans",
			decodedData: "1 0 2 5 " + // Header
				"true " + // Object 1
				"false", // Object 2
			numObjects:  2,
			firstOffset: 8,
			wantObjects: map[int]string{
				1: "boolean:true",
				2: "boolean:false",
			},
			wantErr: false,
		},
		{
			name:        "invalid numObjects (zero)",
			decodedData: "1 0 ",
			numObjects:  0,
			firstOffset: 4,
			wantErr:     true,
			errContains: "invalid number of objects",
		},
		{
			name:        "invalid numObjects (negative)",
			decodedData: "1 0 ",
			numObjects:  -1,
			firstOffset: 4,
			wantErr:     true,
			errContains: "invalid number of objects",
		},
		{
			name:        "invalid firstOffset (negative)",
			decodedData: "1 0 42",
			numObjects:  1,
			firstOffset: -1,
			wantErr:     true,
			errContains: "invalid first offset",
		},
		{
			name:        "firstOffset beyond data length",
			decodedData: "1 0 42",
			numObjects:  1,
			firstOffset: 100,
			wantErr:     true,
			errContains: "invalid first offset",
		},
		{
			name:        "numObjects exceeds header capacity",
			decodedData: "1 0 2 3 42 43",
			numObjects:  1_000,
			firstOffset: 8,
			wantErr:     true,
			errContains: "exceeds object stream header capacity",
		},
		{
			name:        "numObjects exceeds absolute limit",
			decodedData: "1 0 42",
			numObjects:  maxObjectStreamObjects + 1,
			firstOffset: 4,
			wantErr:     true,
			errContains: "exceeds 100000 objects",
		},
		{
			name:        "descending offsets",
			decodedData: "1 5 2 0 0123456789",
			numObjects:  2,
			firstOffset: 8,
			wantErr:     true,
			errContains: "offsets decrease",
		},
		{
			name:        "negative offset",
			decodedData: "1 0 2 -1 42 43",
			numObjects:  2,
			firstOffset: 9,
			wantErr:     true,
			errContains: "invalid offset -1",
		},
		{
			name:        "next offset beyond object data",
			decodedData: "1 0 2 99 42 43",
			numObjects:  2,
			firstOffset: 9,
			wantErr:     true,
			errContains: "invalid offset 99",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := NewParser(io.NopCloser(bytes.NewReader([]byte(tt.decodedData))))
			_ = p // Parser created for context but ParseObjectStream is standalone

			objects, err := p.ParseObjectStream([]byte(tt.decodedData), tt.numObjects, tt.firstOffset)

			if tt.wantErr {
				if err == nil {
					t.Errorf("ParseObjectStream() error = nil, wantErr %v", tt.wantErr)
					return
				}
				if tt.errContains != "" && !contains(err.Error(), tt.errContains) {
					t.Errorf("ParseObjectStream() error = %v, want error containing %q", err, tt.errContains)
				}
				return
			}

			if err != nil {
				t.Errorf("ParseObjectStream() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			if len(objects) != len(tt.wantObjects) {
				t.Errorf("ParseObjectStream() got %d objects, want %d", len(objects), len(tt.wantObjects))
			}

			for objNum, expectedType := range tt.wantObjects {
				obj, ok := objects[objNum]
				if !ok {
					t.Errorf("ParseObjectStream() missing object %d", objNum)
					continue
				}

				gotType := getObjectTypeString(obj)
				if gotType != expectedType {
					t.Errorf("ParseObjectStream() object %d = %s, want %s", objNum, gotType, expectedType)
				}
			}
		})
	}
}

// TestParseObjectStream_Dictionary tests parsing dictionaries in object streams.
func TestParseObjectStream_Dictionary(t *testing.T) {
	// Object stream with a dictionary
	decodedData := "15 0 " + // Header: obj15 at offset 0
		"<< /Type /Page /Count 10 >>" // Object 15: dictionary

	p := NewParser(io.NopCloser(bytes.NewReader([]byte(decodedData))))
	objects, err := p.ParseObjectStream([]byte(decodedData), 1, 5)

	if err != nil {
		t.Fatalf("ParseObjectStream() error = %v", err)
	}

	obj, ok := objects[15]
	if !ok {
		t.Fatal("ParseObjectStream() missing object 15")
	}

	dict, ok := obj.(*Dictionary)
	if !ok {
		t.Fatalf("ParseObjectStream() object 15 is %T, want *Dictionary", obj)
	}

	// Verify dictionary contents
	typeObj := dict.GetName("Type")
	if typeObj == nil || typeObj.Value() != "Page" {
		t.Errorf("Dictionary /Type = %v, want 'Page'", typeObj)
	}

	count := dict.GetInteger("Count")
	if count != 10 {
		t.Errorf("Dictionary /Count = %d, want 10", count)
	}
}

// TestParseObjectStream_Array tests parsing arrays in object streams.
func TestParseObjectStream_Array(t *testing.T) {
	// Object stream with an array
	decodedData := "20 0 " + // Header
		"[ 1 2 3 4 5 ]" // Object 20: array

	p := NewParser(io.NopCloser(bytes.NewReader([]byte(decodedData))))
	objects, err := p.ParseObjectStream([]byte(decodedData), 1, 5)

	if err != nil {
		t.Fatalf("ParseObjectStream() error = %v", err)
	}

	obj, ok := objects[20]
	if !ok {
		t.Fatal("ParseObjectStream() missing object 20")
	}

	arr, ok := obj.(*Array)
	if !ok {
		t.Fatalf("ParseObjectStream() object 20 is %T, want *Array", obj)
	}

	if arr.Len() != 5 {
		t.Errorf("Array length = %d, want 5", arr.Len())
	}
}

// TestParseObjectStream_MultipleObjects tests parsing multiple objects with various types.
func TestParseObjectStream_MultipleObjects(t *testing.T) {
	// Create a realistic object stream
	// Offsets are calculated from firstOffset position
	obj30 := "42 "               // Integer (3 bytes)
	obj31 := "/FontName "        // Name (10 bytes)
	obj32 := "[ 1 2 3 ] "        // Array (10 bytes)
	obj33 := "<< /Key /Value >>" // Dictionary (18 bytes)

	// Calculate offsets relative to start of object data
	offset30 := 0
	offset31 := len(obj30)                 // 3
	offset32 := len(obj30 + obj31)         // 13
	offset33 := len(obj30 + obj31 + obj32) // 23

	// Build header with proper formatting
	header := fmt.Sprintf("30 %d 31 %d 32 %d 33 %d ", offset30, offset31, offset32, offset33)

	decodedData := header + obj30 + obj31 + obj32 + obj33
	firstOffset := len(header)

	p := NewParser(io.NopCloser(bytes.NewReader([]byte(decodedData))))
	objects, err := p.ParseObjectStream([]byte(decodedData), 4, firstOffset)

	if err != nil {
		t.Fatalf("ParseObjectStream() error = %v", err)
	}

	if len(objects) != 4 {
		t.Fatalf("ParseObjectStream() got %d objects, want 4", len(objects))
	}

	// Verify object 30 (integer)
	if obj, ok := objects[30]; !ok {
		t.Error("Missing object 30")
	} else if _, ok := obj.(*Integer); !ok {
		t.Errorf("Object 30 is %T, want *Integer", obj)
	}

	// Verify object 31 (name)
	if obj, ok := objects[31]; !ok {
		t.Error("Missing object 31")
	} else if _, ok := obj.(*Name); !ok {
		t.Errorf("Object 31 is %T, want *Name", obj)
	}

	// Verify object 32 (array)
	if obj, ok := objects[32]; !ok {
		t.Error("Missing object 32")
	} else if _, ok := obj.(*Array); !ok {
		t.Errorf("Object 32 is %T, want *Array", obj)
	}

	// Verify object 33 (dictionary)
	if obj, ok := objects[33]; !ok {
		t.Error("Missing object 33")
	} else if _, ok := obj.(*Dictionary); !ok {
		t.Errorf("Object 33 is %T, want *Dictionary", obj)
	}
}

// TestDecodeStream tests the decodeStream helper method indirectly through a mock.
func TestDecodeStream_FlateDecode(t *testing.T) {
	// Create test data
	originalData := []byte("This is test data for compression")

	// Compress with zlib
	var buf bytes.Buffer
	writer := zlib.NewWriter(&buf)
	_, err := writer.Write(originalData)
	if err != nil {
		t.Fatalf("Failed to compress test data: %v", err)
	}
	writer.Close()
	compressedData := buf.Bytes()

	// Create a stream with FlateDecode filter
	dict := NewDictionary()
	dict.Set("Filter", NewName("FlateDecode"))
	dict.SetInteger("Length", int64(len(compressedData)))
	stream := NewStream(dict, compressedData)

	// Create a minimal reader to test decodeStream
	reader := &Reader{
		objStmCache: make(map[int]map[int]PdfObject),
	}

	// Decode the stream
	decoded, err := reader.decodeStream(stream)
	if err != nil {
		t.Fatalf("decodeStream() error = %v", err)
	}

	if !bytes.Equal(decoded, originalData) {
		t.Errorf("decodeStream() = %q, want %q", decoded, originalData)
	}
}

func TestGetCompressedObjectWithContext(t *testing.T) {
	objectStream := []byte("5 0 obj\n<< /Type /ObjStm /N 1 /First 5 /Length 7 >>\nstream\n10 0 42\nendstream\nendobj")
	targetEntry := NewXRefEntry(10, XRefEntryCompressed, 5, 0)

	newReader := func() *Reader {
		xref := NewXRefTable()
		xref.AddEntry(NewXRefEntry(5, XRefEntryInUse, 0, 0))
		xref.AddEntry(targetEntry)
		return &Reader{
			src:         bytes.NewReader(objectStream),
			fileSize:    int64(len(objectStream)),
			xrefTable:   xref,
			objectCache: make(map[int]PdfObject),
			objStmCache: make(map[int]map[int]PdfObject),
		}
	}

	t.Run("decodes with active context", func(t *testing.T) {
		object, err := newReader().GetObjectWithContext(context.Background(), 10)
		if err != nil {
			t.Fatal(err)
		}
		integer, ok := object.(*Integer)
		if !ok || integer.Value() != 42 {
			t.Fatalf("object = %#v, want integer 42", object)
		}
	})

	t.Run("cancellation reaches object stream decode", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := newReader().getCompressedObjectWithContext(ctx, 10, targetEntry)
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
	})

	t.Run("resolves indirect decode parameters without holding cache lock", func(t *testing.T) {
		reader := newIndirectDecodeParamsObjectStreamReader(t, targetEntry)

		object, err := reader.GetObjectWithContext(context.Background(), 10)
		if err != nil {
			t.Fatal(err)
		}
		integer, ok := object.(*Integer)
		if !ok || integer.Value() != 42 {
			t.Fatalf("object = %#v, want integer 42", object)
		}
	})

	t.Run("concurrent callers converge on indirect decode parameters", func(t *testing.T) {
		reader := newIndirectDecodeParamsObjectStreamReader(t, targetEntry)
		const callerCount = 16
		start := make(chan struct{})
		errors := make(chan error, callerCount)
		var callers sync.WaitGroup
		for range callerCount {
			callers.Add(1)
			go func() {
				defer callers.Done()
				<-start
				object, err := reader.GetObjectWithContext(context.Background(), 10)
				if err != nil {
					errors <- err
					return
				}
				integer, ok := object.(*Integer)
				if !ok || integer.Value() != 42 {
					errors <- fmt.Errorf("object = %#v, want integer 42", object)
				}
			}()
		}
		close(start)
		callers.Wait()
		close(errors)
		for err := range errors {
			t.Error(err)
		}
	})

	t.Run("rejects circular decode parameters in the same object stream", func(t *testing.T) {
		objectStream := []byte(
			"5 0 obj\n<< /Type /ObjStm /N 1 /First 5 /Length 7 /Filter /FlateDecode /DecodeParms 10 0 R >>\nstream\ninvalid\nendstream\nendobj",
		)
		xref := NewXRefTable()
		xref.AddEntry(NewXRefEntry(5, XRefEntryInUse, 0, 0))
		xref.AddEntry(targetEntry)
		reader := &Reader{
			src:         bytes.NewReader(objectStream),
			fileSize:    int64(len(objectStream)),
			xrefTable:   xref,
			objectCache: make(map[int]PdfObject),
			objStmCache: make(map[int]map[int]PdfObject),
		}

		_, err := reader.GetObjectWithContext(context.Background(), 10)
		if err == nil {
			t.Fatal("GetObjectWithContext() error = nil, want circular dependency error")
		}
		if !strings.Contains(err.Error(), "circular decode dependency through ObjStm 5") {
			t.Fatalf("GetObjectWithContext() error = %v, want circular dependency detail", err)
		}
	})
}

func TestStreamDecodeResolvesFilterFromObjectStream(t *testing.T) {
	raw := []byte("BT /F1 12 Tf (compressed filter reference) Tj ET")
	var compressed bytes.Buffer
	writer := zlib.NewWriter(&compressed)
	if _, err := writer.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	contentObject := []byte(fmt.Sprintf(
		"5 0 obj\n<< /Length %d /Filter 7 0 R >>\nstream\n%s\nendstream\nendobj\n",
		compressed.Len(),
		compressed.Bytes(),
	))
	objectStreamOffset := int64(len(contentObject))
	objectStream := []byte(
		"6 0 obj\n<< /Type /ObjStm /N 1 /First 4 /Length 16 >>\nstream\n7 0 /FlateDecode\nendstream\nendobj",
	)
	source := append(contentObject, objectStream...)
	xref := NewXRefTable()
	xref.AddEntry(NewXRefEntry(5, XRefEntryInUse, 0, 0))
	xref.AddEntry(NewXRefEntry(6, XRefEntryInUse, objectStreamOffset, 0))
	xref.AddEntry(NewXRefEntry(7, XRefEntryCompressed, 6, 0))
	reader := &Reader{
		src:         bytes.NewReader(source),
		fileSize:    int64(len(source)),
		xrefTable:   xref,
		objectCache: make(map[int]PdfObject),
		objStmCache: make(map[int]map[int]PdfObject),
	}

	object, err := reader.GetObjectWithContext(context.Background(), 5)
	if err != nil {
		t.Fatal(err)
	}
	stream, ok := object.(*Stream)
	if !ok {
		t.Fatalf("object = %T, want *Stream", object)
	}
	decoded, err := stream.Decode()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(decoded, raw) {
		t.Fatalf("decoded = %q, want %q", decoded, raw)
	}
}

// objectStreamChainReader returns a reader over n object streams, objects 1
// to n. The /Filter of stream k (k < n) is object n+k, a null stored in
// stream k+1, so decoding stream 1 decodes the whole chain. Stream 1 holds
// the object to read, objectStreamChainTarget(n), also a null.
func objectStreamChainReader(n int) *Reader {
	var source bytes.Buffer
	xref := NewXRefTable()
	for k := 1; k <= n; k++ {
		filter := ""
		if k < n {
			filter = fmt.Sprintf(" /Filter %d 0 R", n+k)
		}
		header := fmt.Sprintf("%d 0 ", n+k-1)
		if k == 1 {
			header = fmt.Sprintf("%d 0 ", objectStreamChainTarget(n))
		}
		content := header + "null"
		xref.AddEntry(NewXRefEntry(k, XRefEntryInUse, int64(source.Len()), 0))
		fmt.Fprintf(&source, "%d 0 obj\n<< /Type /ObjStm /N 1 /First %d%s /Length %d >>\nstream\n%s\nendstream\nendobj\n",
			k, len(header), filter, len(content), content)
		if k > 1 {
			xref.AddEntry(NewXRefEntry(n+k-1, XRefEntryCompressed, int64(k), 0))
		}
	}
	xref.AddEntry(NewXRefEntry(objectStreamChainTarget(n), XRefEntryCompressed, 1, 0))
	data := source.Bytes()
	return &Reader{
		src:         bytes.NewReader(data),
		fileSize:    int64(len(data)),
		xrefTable:   xref,
		objectCache: make(map[int]PdfObject),
		objStmCache: make(map[int]map[int]PdfObject),
	}
}

func objectStreamChainTarget(n int) int { return 2 * n }

// TestObjectStreamDecodeChainDepth covers object streams that need each other
// to decode: a chain as deep as maxObjectStreamDecodeDepth still resolves, a
// deeper one fails with the resource limit instead of recursing per stream.
func TestObjectStreamDecodeChainDepth(t *testing.T) {
	tests := []struct {
		n       int
		wantErr bool
	}{
		{n: 1},
		{n: 2},
		{n: maxObjectStreamDecodeDepth},
		{n: maxObjectStreamDecodeDepth + 1, wantErr: true},
		{n: 5_000, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%d streams", tt.n), func(t *testing.T) {
			reader := objectStreamChainReader(tt.n)
			object, err := reader.GetObjectWithContext(context.Background(), objectStreamChainTarget(tt.n))
			if !tt.wantErr {
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := object.(*Null); !ok {
					t.Fatalf("object = %#v, want null", object)
				}
				return
			}
			if !errors.Is(err, ErrResourceLimitExceeded) {
				t.Fatalf("error = %v, want ErrResourceLimitExceeded", err)
			}
		})
	}
}

func newIndirectDecodeParamsObjectStreamReader(t *testing.T, targetEntry *XRefEntry) *Reader {
	t.Helper()
	decodedObjectStream := []byte("10 0 42")
	var compressed bytes.Buffer
	writer := zlib.NewWriter(&compressed)
	if _, err := writer.Write(decodedObjectStream); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	objectStream := []byte(fmt.Sprintf(
		"5 0 obj\n<< /Type /ObjStm /N 1 /First 5 /Length %d /Filter /FlateDecode /DecodeParms 6 0 R >>\nstream\n%s\nendstream\nendobj\n",
		compressed.Len(),
		compressed.Bytes(),
	))
	parametersOffset := int64(len(objectStream))
	source := append(objectStream, []byte("6 0 obj\n<< /Predictor 1 >>\nendobj")...)

	xref := NewXRefTable()
	xref.AddEntry(NewXRefEntry(5, XRefEntryInUse, 0, 0))
	xref.AddEntry(NewXRefEntry(6, XRefEntryInUse, parametersOffset, 0))
	xref.AddEntry(targetEntry)
	return &Reader{
		src:         bytes.NewReader(source),
		fileSize:    int64(len(source)),
		xrefTable:   xref,
		objectCache: make(map[int]PdfObject),
		objStmCache: make(map[int]map[int]PdfObject),
	}
}

// Helper function to check if a string contains a substring.
func contains(s, substr string) bool {
	return bytes.Contains([]byte(s), []byte(substr))
}

// Helper function to get a string representation of object type and value.
func getObjectTypeString(obj PdfObject) string {
	switch o := obj.(type) {
	case *Integer:
		return "integer:" + o.String()
	case *Name:
		return "name:" + o.Value()
	case *Boolean:
		if o.Value() {
			return "boolean:true"
		}
		return "boolean:false"
	case *Dictionary:
		return "dictionary"
	case *Array:
		return "array"
	default:
		return "unknown"
	}
}

// TestParseObjectStream_HugeCountDoesNotPreallocate checks that an untrusted
// /N is validated before it sizes any allocation.
func TestParseObjectStream_HugeCountDoesNotPreallocate(t *testing.T) {
	p := NewParser(bytes.NewReader(nil))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := p.ParseObjectStream([]byte{}, 50_000_000, 0)
	runtime.ReadMemStats(&after)
	if !errors.Is(err, ErrResourceLimitExceeded) {
		t.Fatalf("ParseObjectStream() error = %v, want ErrResourceLimitExceeded", err)
	}
	if delta := after.TotalAlloc - before.TotalAlloc; delta > 1<<20 {
		t.Fatalf("ParseObjectStream allocated %d bytes for an empty stream", delta)
	}
}

// objectStreamShadowReader returns a reader whose object stream 1 holds
// objects 4, 5 and 99. The cross-reference table places only object 4 in
// that stream: object 5 was replaced by an uncompressed object, as an
// incremental update does, and object 99 is not in the table at all.
func objectStreamShadowReader() *Reader {
	header := "4 0 5 7 99 15 "
	content := header + "(four) (stale) (extra)"
	var source bytes.Buffer
	fmt.Fprintf(&source, "1 0 obj\n<< /Type /ObjStm /N 3 /First %d /Length %d >>\nstream\n%s\nendstream\nendobj\n",
		len(header), len(content), content)
	replacementOffset := int64(source.Len())
	source.WriteString("5 0 obj\n(current)\nendobj\n")

	xref := NewXRefTable()
	xref.AddEntry(NewXRefEntry(1, XRefEntryInUse, 0, 0))
	xref.AddEntry(NewXRefEntry(4, XRefEntryCompressed, 1, 0))
	xref.AddEntry(NewXRefEntry(5, XRefEntryInUse, replacementOffset, 0))
	data := source.Bytes()
	return &Reader{
		src:         bytes.NewReader(data),
		fileSize:    int64(len(data)),
		xrefTable:   xref,
		objectCache: make(map[int]PdfObject),
		objStmCache: make(map[int]map[int]PdfObject),
	}
}

// TestObjectStreamDoesNotShadowCrossReferences reads objects in different
// orders: an object that an object stream holds but the cross-reference table
// places elsewhere, or not at all, is never returned from that stream.
func TestObjectStreamDoesNotShadowCrossReferences(t *testing.T) {
	tests := []struct {
		name  string
		reads []int
		want  string // the value of the last object read; "" when it must fail
	}{
		{name: "compressed object", reads: []int{4}, want: "four"},
		{name: "replaced object after its stream", reads: []int{4, 5}, want: "current"},
		{name: "replaced object read again after its stream", reads: []int{5, 4, 5}, want: "current"},
		{name: "object missing from the table after its stream", reads: []int{4, 99}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reader := objectStreamShadowReader()
			var object PdfObject
			var err error
			for _, number := range tt.reads {
				object, err = reader.GetObject(number)
			}
			if tt.want == "" {
				if err == nil {
					t.Fatalf("object %d = %v, want an error", tt.reads[len(tt.reads)-1], object)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if s, ok := object.(*String); !ok || s.Value() != tt.want {
				t.Fatalf("object %d = %v, want (%s)", tt.reads[len(tt.reads)-1], object, tt.want)
			}
		})
	}
}

// seekCountingSource counts the seeks of a reader's source and calls onSeek,
// when set, on each of them.
type seekCountingSource struct {
	io.ReadSeeker
	seeks  int
	onSeek func()
}

func (s *seekCountingSource) Seek(offset int64, whence int) (int64, error) {
	s.seeks++
	if s.onSeek != nil {
		s.onSeek()
	}
	return s.ReadSeeker.Seek(offset, whence)
}

// objectStreamFailureReader returns a reader over object stream 1, which
// holds objects 2 to objects+1, and a reader source that counts seeks. When
// broken, the stream names a filter that does not exist.
func objectStreamFailureReader(objects int, broken bool) (*Reader, *seekCountingSource) {
	var header, body strings.Builder
	for i := range objects {
		fmt.Fprintf(&header, "%d %d ", i+2, body.Len())
		body.WriteString("null ")
	}
	content := header.String() + body.String()
	filter := ""
	if broken {
		filter = " /Filter /NoSuchFilter"
	}
	data := fmt.Appendf(nil, "1 0 obj\n<< /Type /ObjStm /N %d /First %d%s /Length %d >>\nstream\n%s\nendstream\nendobj\n",
		objects, header.Len(), filter, len(content), content)

	xref := NewXRefTable()
	xref.AddEntry(NewXRefEntry(1, XRefEntryInUse, 0, 0))
	for i := range objects {
		xref.AddEntry(NewXRefEntry(i+2, XRefEntryCompressed, 1, i))
	}
	source := &seekCountingSource{ReadSeeker: bytes.NewReader(data)}
	return &Reader{
		src:         source,
		fileSize:    int64(len(data)),
		xrefTable:   xref,
		objectCache: make(map[int]PdfObject),
		objStmCache: make(map[int]map[int]PdfObject),
	}, source
}

// TestObjectStreamFailureIsRecorded reads every object of an object stream
// that cannot be decoded: the stream is read once, not once per object.
func TestObjectStreamFailureIsRecorded(t *testing.T) {
	const objects = 1000
	reader, source := objectStreamFailureReader(objects, true)
	var first error
	for number := 2; number <= objects+1; number++ {
		_, err := reader.GetObject(number)
		if err == nil {
			t.Fatalf("object %d: want an error", number)
		}
		if first == nil {
			first = err
		} else if err.Error() != first.Error() {
			t.Fatalf("object %d: error %q, want the first error %q", number, err, first)
		}
	}
	if source.seeks != 1 {
		t.Fatalf("object stream read %d times for %d objects, want once", source.seeks, objects)
	}

	t.Run("readable stream", func(t *testing.T) {
		reader, source := objectStreamFailureReader(objects, false)
		for number := 2; number <= objects+1; number++ {
			object, err := reader.GetObject(number)
			if err != nil {
				t.Fatalf("object %d: %v", number, err)
			}
			if _, ok := object.(*Null); !ok {
				t.Fatalf("object %d = %#v, want null", number, object)
			}
		}
		if source.seeks != 1 {
			t.Fatalf("object stream read %d times for %d objects, want once", source.seeks, objects)
		}
	})
}

// TestObjectStreamCancelledLoadIsNotRecorded cancels the context while an
// object stream loads: the next read with a live context loads it.
func TestObjectStreamCancelledLoadIsNotRecorded(t *testing.T) {
	reader, source := objectStreamFailureReader(1, false)
	ctx, cancel := context.WithCancel(context.Background())
	source.onSeek = cancel
	if _, err := reader.GetObjectWithContext(ctx, 2); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	source.onSeek = nil
	object, err := reader.GetObject(2)
	if err != nil {
		t.Fatalf("after cancellation: %v", err)
	}
	if _, ok := object.(*Null); !ok {
		t.Fatalf("object = %#v, want null", object)
	}
}

// TestObjectStreamDepthFailureHoldsOnlyFromItsDepth reads a chain of object
// streams one longer than maxObjectStreamDecodeDepth. From its first stream
// the chain is too deep; from its second it fits, though the second stream
// already failed once, entered from the first.
func TestObjectStreamDepthFailureHoldsOnlyFromItsDepth(t *testing.T) {
	const n = maxObjectStreamDecodeDepth + 1
	reader := objectStreamChainReader(n)
	for range 2 {
		if _, err := reader.GetObject(objectStreamChainTarget(n)); !errors.Is(err, ErrResourceLimitExceeded) {
			t.Fatalf("target: error = %v, want ErrResourceLimitExceeded", err)
		}
	}
	// Object n+1 is the only object of the second stream.
	object, err := reader.GetObject(n + 1)
	if err != nil {
		t.Fatalf("object of the second stream: %v", err)
	}
	if _, ok := object.(*Null); !ok {
		t.Fatalf("object of the second stream = %#v, want null", object)
	}
}
