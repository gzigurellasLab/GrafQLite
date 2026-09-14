package graph

import (
	"math"
	"reflect"
	"testing"
)

func TestValueRoundTrip(t *testing.T) {
	cases := []any{
		nil,
		true, false,
		int64(0), int64(-42), int64(math.MaxInt64),
		float64(0), float64(-3.5), float64(1e300),
		"", "hello world", "unicode ✓ 你好",
	}
	for _, v := range cases {
		buf := AppendValue(nil, v)
		got, used, err := DecodeValue(buf)
		if err != nil {
			t.Fatalf("decode %v: %v", v, err)
		}
		if used != len(buf) {
			t.Fatalf("decode %v consumed %d of %d bytes", v, used, len(buf))
		}
		if !valEq(got, v) {
			t.Fatalf("roundtrip mismatch: got %v (%T) want %v (%T)", got, got, v, v)
		}
	}
}

func TestDecodeErrors(t *testing.T) {
	if _, _, err := DecodeValue(nil); err == nil {
		t.Fatal("expected error on empty buffer")
	}
	if _, _, err := DecodeValue([]byte{typeBool}); err == nil {
		t.Fatal("expected error on truncated bool")
	}
	if _, _, err := DecodeValue([]byte{typeInt, 1, 2, 3}); err == nil {
		t.Fatal("expected error on truncated int")
	}
	if _, _, err := DecodeValue([]byte{typeFloat, 1}); err == nil {
		t.Fatal("expected error on truncated float")
	}
	if _, _, err := DecodeValue([]byte{typeString}); err == nil {
		t.Fatal("expected error on truncated string length")
	}
	if _, _, err := DecodeValue([]byte{typeString, 0, 0, 0, 5, 'a'}); err == nil {
		t.Fatal("expected error on truncated string value")
	}
	if _, _, err := DecodeValue([]byte{0xEE}); err == nil {
		t.Fatal("expected error on unknown type byte")
	}
}

func TestAppendValuePanicsOnUnsupported(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic encoding unsupported type")
		}
	}()
	AppendValue(nil, []int{1})
}

func valEq(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if af, aok := a.(float64); aok {
		bf, bok := b.(float64)
		return aok && bok && af == bf
	}
	if ai, aok := a.(int64); aok {
		bi, bok := b.(int64)
		return aok && bok && ai == bi
	}
	return a == b
}

func TestListRoundTrip(t *testing.T) {
	v := []any{int64(1), "two", true, nil, []any{int64(3), float64(4.5)}}
	buf := AppendValue(nil, v)
	got, used, err := DecodeValue(buf)
	if err != nil {
		t.Fatal(err)
	}
	if used != len(buf) {
		t.Fatalf("consumed %d of %d", used, len(buf))
	}
	g, ok := got.([]any)
	if !ok || len(g) != 5 || g[0] != int64(1) || g[1] != "two" || g[2] != true {
		t.Fatalf("list roundtrip: %v", g)
	}
	if nested, ok := g[4].([]any); !ok || len(nested) != 2 {
		t.Fatalf("nested list: %v", g[4])
	}
	// truncated list length
	if _, _, err := DecodeValue([]byte{typeList, 0, 0, 0, 5}); err == nil {
		t.Fatal("expected truncated list error")
	}
	// truncated temporal
	if _, _, err := DecodeValue([]byte{typeTemp}); err == nil {
		t.Fatal("expected truncated temporal error")
	}
}

func TestFloat32ListRoundTrip(t *testing.T) {
	want := Float32List{1.25, -2.5, 3.75}
	buf := AppendValue(nil, want)
	got, used, err := DecodeValue(buf)
	if err != nil {
		t.Fatal(err)
	}
	if used != len(buf) {
		t.Fatalf("consumed %d of %d", used, len(buf))
	}
	if typed, ok := got.(Float32List); !ok || !reflect.DeepEqual(typed, want) {
		t.Fatalf("float32 list roundtrip: got %#v (%T), want %#v", got, got, want)
	}
}
