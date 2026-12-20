package parser

import (
	"bytes"
	"strings"
	"testing"
)

func TestClone_Fidelity(t *testing.T) {
	nested := NewDictionary()
	nested.Set("Key", NewString("Val"))
	nested.Set("Ref", NewIndirectReference(7, 2))

	arr := NewArray()
	arr.Append(NewInteger(1))
	arr.Append(NewHexString("\x00\xff"))
	arr.Append(NewString("lit(er)\n"))
	arr.Append(NewIndirectReference(3, 1))

	streamDict := NewDictionary()
	streamDict.SetName("Type", "Font")
	stream := NewStream(streamDict, []byte("stream data\x00"))

	d := NewDictionary()
	d.Set("Nested", nested)
	d.Set("Arr", arr)
	d.Set("Stream", stream)
	d.Set("Hex", NewHexString("Hello"))
	d.Set("Lit", NewString("a(b)\\c"))
	d.Set("Ref", NewIndirectReference(5, 2))
	d.SetName("Type", "Page")

	clone := d.Clone()
	if clone == nil {
		t.Fatal("Clone returned nil for a dictionary")
	}

	var want, got bytes.Buffer
	if _, err := d.WriteTo(&want); err != nil {
		t.Fatalf("original WriteTo: %v", err)
	}
	if _, err := clone.WriteTo(&got); err != nil {
		t.Fatalf("clone WriteTo: %v", err)
	}
	if want.String() != got.String() {
		t.Fatalf("serialized clone differs:\nwant: %s\ngot:  %s", want.String(), got.String())
	}
	serialized := got.String()
	for _, needle := range []string{
		"7 2 R", "3 1 R", "5 2 R",
		"<48656C6C6F>", "(a\\(b\\)\\\\c)",
		"/Type /Page", "/Type /Font",
	} {
		if !strings.Contains(serialized, needle) {
			t.Errorf("serialized clone lacks %q: %s", needle, serialized)
		}
	}

	// Mutating the clone must not affect the original.
	cloneNested := clone.GetDictionary("Nested")
	if cloneNested == nil {
		t.Fatal("clone lost nested dictionary")
	}
	cloneNested.SetString("Key", "Changed")
	if gotKey := d.GetDictionary("Nested").GetString("Key"); gotKey != "Val" {
		t.Errorf("original nested dictionary changed through clone: %q", gotKey)
	}
	cloneArr := clone.GetArray("Arr")
	if cloneArr == nil || cloneArr.Len() != 4 {
		t.Fatalf("clone array = %v", cloneArr)
	}
	if _, ok := cloneArr.Get(3).(*IndirectReference); !ok {
		t.Errorf("clone lost indirect reference in array: %T", cloneArr.Get(3))
	}
	cloneStream, ok := clone.Get("Stream").(*Stream)
	if !ok || cloneStream == nil {
		t.Fatalf("clone lost stream: %T", clone.Get("Stream"))
	}
	if string(cloneStream.Content()) != "stream data\x00" {
		t.Errorf("clone stream content = %q", cloneStream.Content())
	}
}
