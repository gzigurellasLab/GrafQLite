package bolt

import (
	"bytes"
	"math"
	"testing"
)

// TestGoldenBytes asserts the Packer emits exactly the bytes the Neo4j Bolt
// spec / reference drivers expect for representative values. This is the primary
// correctness anchor since we cannot import the driver's internal codec.
func TestGoldenBytes(t *testing.T) {
	cases := []struct {
		name   string
		pack   func(*Packer)
		expect []byte
	}{
		{"int0", func(p *Packer) { p.PackInt(0) }, []byte{0x00}},
		{"int127", func(p *Packer) { p.PackInt(127) }, []byte{0x7F}},
		{"int-1", func(p *Packer) { p.PackInt(-1) }, []byte{0xFF}},
		{"int-16", func(p *Packer) { p.PackInt(-16) }, []byte{0xF0}},
		{"int128", func(p *Packer) { p.PackInt(128) }, []byte{0xC9, 0x00, 0x80}},
		{"int-17", func(p *Packer) { p.PackInt(-17) }, []byte{0xC8, 0xEF}},
		{"null", func(p *Packer) { p.PackNull() }, []byte{0xC0}},
		{"true", func(p *Packer) { p.PackBool(true) }, []byte{0xC3}},
		{"false", func(p *Packer) { p.PackBool(false) }, []byte{0xC2}},
		{"structN3", func(p *Packer) { p.PackStructStart('N', 3) }, []byte{0xB3, 0x4E}},
		{"strTinyHi", func(p *Packer) { p.PackString("hi") }, []byte{0x82, 'h', 'i'}},
		{"listTiny2hdr", func(p *Packer) { p.PackListStart(2) }, []byte{0x92}},
		{"mapTiny1hdr", func(p *Packer) { p.PackMapStart(1) }, []byte{0xA1}},
	}
	for _, c := range cases {
		p := NewPacker()
		c.pack(p)
		if !bytes.Equal(p.Bytes(), c.expect) {
			t.Errorf("%s: got % X, want % X", c.name, p.Bytes(), c.expect)
		}
	}

	// Float 1.0 must be FLOAT_64 (0xC1 + IEEE-754 BE of 1.0 = 3FF0000000000000).
	p := NewPacker()
	p.PackFloat(1.0)
	want := []byte{0xC1, 0x3F, 0xF0, 0, 0, 0, 0, 0, 0}
	if !bytes.Equal(p.Bytes(), want) {
		t.Errorf("float1: got % X, want % X", p.Bytes(), want)
	}

	// A full node struct: STRUCT('N',3)[int id, list labels, map props].
	p = NewPacker()
	p.PackStructStart('N', 3)
	p.PackInt(42)
	p.PackListStart(1)
	p.PackString("Person")
	p.PackMapStart(0)
	got := p.Bytes()
	// [B3 4E][2A][91 86 "Person"...] -> id=42 is tiny (0x2A)
	if got[0] != 0xB3 || got[1] != 'N' || got[2] != 42 {
		t.Errorf("node prefix: got % X", got[:3])
	}
}

// TestRoundTrip packs a variety of values and checks the unpacked result equals
// the original.
func TestRoundTrip(t *testing.T) {
	values := []any{
		int64(0), int64(127), int64(-1), int64(-16), int64(128), int64(-17),
		int64(math.MaxInt32 + 1), int64(math.MinInt64 / 2),
		nil, true, false, 3.5, "hi", "", "a-much-longer-string-than-fifteen-chars",
	}
	for _, v := range values {
		p := NewPacker()
		switch x := v.(type) {
		case nil:
			p.PackNull()
		case bool:
			p.PackBool(x)
		case int64:
			p.PackInt(x)
		case float64:
			p.PackFloat(x)
		case string:
			p.PackString(x)
		}
		u := NewUnpacker(p.Bytes())
		got, err := u.ReadValue()
		if err != nil {
			t.Fatalf("roundtrip %v: unpack error: %v", v, err)
		}
		if got != v && (v == 3.5 || !isFloatEqual(got, v)) {
			t.Errorf("roundtrip %v: got %#v (%T)", v, got, got)
		}
	}

	// Nested list/map round-trip.
	p := NewPacker()
	p.PackListStart(2)
	p.PackInt(1)
	p.PackMapStart(2)
	p.PackString("a")
	p.PackInt(10)
	p.PackString("b")
	p.PackBool(true)
	u := NewUnpacker(p.Bytes())
	got, err := u.ReadValue()
	if err != nil {
		t.Fatalf("nested roundtrip: %v", err)
	}
	lst, ok := got.([]any)
	if !ok || len(lst) != 2 {
		t.Fatalf("expected list of 2, got %#v", got)
	}
	m, ok := lst[1].(map[string]any)
	if !ok || m["a"] != int64(10) || m["b"] != true {
		t.Errorf("nested map mismatch: %#v", lst[1])
	}
}

func isFloatEqual(got, want any) bool {
	gf, gok := got.(float64)
	wf, wok := want.(float64)
	return gok && wok && gf == wf
}
