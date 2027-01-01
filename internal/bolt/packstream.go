// Package bolt implements the Neo4j Bolt wire protocol (v3/v4) so that standard
// neo4j drivers can connect to graphdb over TCP and exchange records using
// PackStream-encoded structs. It is layered: a PackStream codec (this file),
// Cypher-value struct encoding (value.go), chunked message framing (framing.go)
// and the connection state machine (server.go).
package bolt

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// PackStream scalar/container tags. These match the Neo4j Bolt spec exactly as
// implemented by the reference drivers: tiny ints are -16..127 in a single byte;
// tiny string/array/map/struct carry their length (0..15) in the low nibble of
// 0x80/0x90/0xA0/0xB0 respectively. A struct's tag byte follows its marker byte.
const (
	nullTag    byte = 0xC0
	float64Tag byte = 0xC1
	falseTag   byte = 0xC2
	trueTag    byte = 0xC3

	int8Tag  byte = 0xC8
	int16Tag byte = 0xC9
	int32Tag byte = 0xCA
	int64Tag byte = 0xCB

	bytes8Tag  byte = 0xCC
	bytes16Tag byte = 0xCD
	bytes32Tag byte = 0xCE

	string8Tag  byte = 0xD0
	string16Tag byte = 0xD1
	string32Tag byte = 0xD2

	list8Tag  byte = 0xD4
	list16Tag byte = 0xD5
	list32Tag byte = 0xD6

	map8Tag  byte = 0xD8
	map16Tag byte = 0xD9
	map32Tag byte = 0xDA

	uuidTag byte = 0xE0 // from Bolt 6.1

	tinyStringBase byte = 0x80 // + length (0..15)
	tinyListBase   byte = 0x90 // + count (0..15)
	tinyMapBase    byte = 0xA0 // + pair count (0..15)
	structBase     byte = 0xB0 // + field count (0..15), then a tag byte, then fields

	// Bolt-level struct tags for graph / temporal / spatial values (value.go).
	tagNode                byte = 'N' // NODE: [id:int, labels:list[string], props:map]
	tagRelationship        byte = 'R' // RELATIONSHIP: [id:int, startNode:int, endNode:int, type:string, props:map]
	tagUnboundRelationship byte = 'r' // RELATIONSHIP in a path: [id:int, type:string, props:map]
	tagPath                byte = 'P' // PATH: [nodes:list[node], rels:list[relationship]]
	tagDate                byte = 'D' // DATE: [days:int]
	tagTime                byte = 'T' // TIME (zoned): [nanosOfDay:int, offsetSeconds:int]
	tagLocalTime           byte = 't' // LOCAL_TIME: [nanosOfDay:int]
	tagLocalDateTime       byte = 'd' // LOCAL_DATETIME: [seconds:int, nanos:int]
	tagZonedDateTime       byte = 'F' // ZONED_DATETIME (offset form): [localSeconds:int, nanos:int, offsetSeconds:int]
	tagZonedDateTimeZone   byte = 'f' // ZONED_DATETIME (zone-id form): [localSeconds:int, nanos:int, zone:string]
	tagUTCDateTime         byte = 'I' // Bolt 5 UTC-patched offset form
	tagUTCDateTimeZone     byte = 'i' // Bolt 5 UTC-patched named-zone form
	tagDuration            byte = 'E' // DURATION: [months:int, days:int, seconds:int, nanos:int]
	tagVector              byte = 'V' // VECTOR: [type of the coordinates:bytes, coordinates:bytes], from Bolt 6
	tagPoint2D             byte = 'X' // POINT: [srid:int, x:float, y:float]
	tagPoint3D             byte = 'Y' // POINT: [srid:int, x:float, y:float, z:float]
)

// errShort reports a truncated PackStream stream.
var errShort = errors.New("bolt: input is shorter than packstream structure")

// Packer appends PackStream-encoded values to an internal, reusable buffer. It is
// not safe for concurrent use; each connection owns one.
type Packer struct {
	buf []byte
}

func NewPacker() *Packer { return &Packer{buf: make([]byte, 0, 4096)} }

// Bytes returns the encoded content produced so far (valid until Reset or a
// further pack call). Callers copy what they need.
func (p *Packer) Bytes() []byte { return p.buf }

// Len returns the number of bytes packed so far.
func (p *Packer) Len() int { return len(p.buf) }

// Reset clears all packed content, retaining the underlying capacity.
func (p *Packer) Reset() { p.buf = p.buf[:0] }

func (p *Packer) u8(b byte)    { p.buf = append(p.buf, b) }
func (p *Packer) u16(v uint16) { p.buf = append(p.buf, byte(v>>8), byte(v)) }
func (p *Packer) u32(v uint32) {
	p.buf = append(p.buf, byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
}
func (p *Packer) u64(v uint64) {
	for i := 7; i >= 0; i-- {
		p.buf = append(p.buf, byte(v>>(uint(i)*8)))
	}
}

// PackInt encodes v using the smallest representation.
func (p *Packer) PackInt(v int64) {
	switch {
	case -16 <= v && v <= 127: // tiny int, single byte
		p.u8(byte(v))
	case v >= math.MinInt8 && v <= math.MaxInt8:
		p.u8(int8Tag)
		p.u8(byte(uint8(v)))
	case v >= math.MinInt16 && v <= math.MaxInt16:
		p.u8(int16Tag)
		p.u16(uint16(v))
	case v >= math.MinInt32 && v <= math.MaxInt32:
		p.u8(int32Tag)
		p.u32(uint32(v))
	default:
		p.u8(int64Tag)
		p.u64(uint64(v))
	}
}

// PackBool encodes a boolean.
func (p *Packer) PackBool(b bool) {
	if b {
		p.u8(trueTag)
	} else {
		p.u8(falseTag)
	}
}

// PackNull encodes NULL.
func (p *Packer) PackNull() { p.u8(nullTag) }

// PackFloat encodes a float64 as FLOAT_64 (IEEE-754 big-endian).
func (p *Packer) PackFloat(f float64) {
	p.u8(float64Tag)
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], math.Float64bits(f))
	p.buf = append(p.buf, b[:]...)
}

// PackString encodes a UTF-8 string. Lengths <= 15 use the tiny form.
func (p *Packer) PackString(s string) {
	n := len(s)
	switch {
	case n <= 15:
		p.u8(tinyStringBase + byte(n))
	case n <= math.MaxUint8:
		p.u8(string8Tag)
		p.u8(byte(n))
	case n <= math.MaxUint16:
		p.u8(string16Tag)
		p.u16(uint16(n))
	default:
		p.u8(string32Tag)
		p.u32(uint32(n))
	}
	p.buf = append(p.buf, s...)
}

// PackBytes encodes a raw byte string with an explicit length.
func (p *Packer) PackBytes(b []byte) {
	n := len(b)
	switch {
	case n <= math.MaxUint8:
		p.u8(bytes8Tag)
		p.u8(byte(n))
	case n <= math.MaxUint16:
		p.u8(bytes16Tag)
		p.u16(uint16(n))
	default:
		p.u8(bytes32Tag)
		p.u32(uint32(n))
	}
	p.buf = append(p.buf, b...)
}

// PackUUID writes the 16 bytes of a UUID.
func (p *Packer) PackUUID(id [16]byte) { p.buf = append(append(p.buf, uuidTag), id[:]...) }

// PackListStart emits the length header for a list of count elements. The caller
// then packs exactly count values immediately after it.
func (p *Packer) PackListStart(count int) {
	switch {
	case count <= 15:
		p.u8(tinyListBase + byte(count))
	case count <= math.MaxUint8:
		p.u8(list8Tag)
		p.u8(byte(count))
	case count <= math.MaxUint16:
		p.u8(list16Tag)
		p.u16(uint16(count))
	default:
		p.u8(list32Tag)
		p.u32(uint32(count))
	}
}

// PackMapStart emits the length header for a map of count key/value pairs. The
// caller then packs 2*count values (keys and values in order).
func (p *Packer) PackMapStart(count int) {
	switch {
	case count <= 15:
		p.u8(tinyMapBase + byte(count))
	case count <= math.MaxUint8:
		p.u8(map8Tag)
		p.u8(byte(count))
	case count <= math.MaxUint16:
		p.u8(map16Tag)
		p.u16(uint16(count))
	default:
		p.u8(map32Tag)
		p.u32(uint32(count))
	}
}

// PackStructStart emits the header for a struct with the given tag and field
// count (0..15). The marker byte encodes the count; the tag byte follows it. The
// caller then packs exactly fieldCount values immediately after.
func (p *Packer) PackStructStart(tag byte, fieldCount int) {
	p.u8(structBase + byte(fieldCount))
	p.u8(tag)
}

// Unpacker decodes PackStream values from a byte slice with a moving cursor. It is
// not safe for concurrent use.
type Unpacker struct {
	data  []byte
	pos   int
	depth int // of the value that ReadValue is in
}

// maxDepth limits nested values. ReadValue is recursive, and Go cannot recover
// from a stack overflow.
const maxDepth = 10_000

func NewUnpacker(data []byte) *Unpacker { return &Unpacker{data: data} }

func (u *Unpacker) remaining() int { return len(u.data) - u.pos }

func (u *Unpacker) need(n int) error {
	if u.remaining() < n {
		return errShort
	}
	return nil
}

// byteAt reads and advances one tag/marker byte.
func (u *Unpacker) byteAt() (byte, error) {
	if err := u.need(1); err != nil {
		return 0, err
	}
	b := u.data[u.pos]
	u.pos++
	return b, nil
}

// take advances and returns the next n raw bytes.
func (u *Unpacker) take(n int) ([]byte, error) {
	if err := u.need(n); err != nil {
		return nil, err
	}
	out := append([]byte(nil), u.data[u.pos:u.pos+n]...)
	u.pos += n
	return out, nil
}

// readLen reads a big-endian length of the given byte width.
func (u *Unpacker) readLen(w int) (int64, error) {
	b, err := u.take(w)
	if err != nil {
		return 0, err
	}
	var v uint64
	for i := range b {
		v = v<<8 | uint64(b[i])
	}
	return int64(v), nil
}

// PeekStruct returns the tag and field count if the next value is a struct,
// consuming nothing on success. Used by framing to inspect message types before
// fully decoding them.
func (u *Unpacker) PeekStruct() (tag byte, fields int, ok bool, err error) {
	if err := u.need(1); err != nil {
		return 0, 0, false, err
	}
	b := u.data[u.pos]
	if b < structBase || b > structBase+15 { // 0xB0..0xBF
		return 0, 0, false, nil
	}
	count := int(b - structBase)
	if err := u.need(2); err != nil { // marker + tag byte
		return 0, 0, false, err
	}
	return u.data[u.pos+1], count, true, nil
}

// ReadValue decodes and returns the next PackStream value as a generic Go value.
func (u *Unpacker) ReadValue() (any, error) {
	if u.depth++; u.depth > maxDepth {
		return nil, fmt.Errorf("bolt: value nested too deep: the limit is %d levels", maxDepth)
	}
	defer func() { u.depth-- }()
	b, err := u.byteAt()
	if err != nil {
		return nil, err
	}
	switch {
	case b <= 0x7F: // tiny positive int 0..127
		return int64(b), nil
	case b >= 0xF0 && b <= 0xFF: // tiny negative int -32..-1 (only -16..-1 valid)
		return int64(int8(b)), nil
	case b == nullTag:
		return nil, nil
	case b == trueTag:
		return true, nil
	case b == falseTag:
		return false, nil
	case b >= tinyStringBase && b <= tinyStringBase+15: // 0x80..0x8F
		n := int(b - tinyStringBase)
		v, err := u.take(n)
		if err != nil {
			return nil, err
		}
		return string(v), nil
	case b >= tinyListBase && b <= tinyListBase+15: // 0x90..0x9F
		n := int(b - tinyListBase)
		return u.readList(n)
	case b >= tinyMapBase && b <= tinyMapBase+15: // 0xA0..0xAF
		n := int(b - tinyMapBase)
		return u.readMap(n)
	case b >= structBase && b <= structBase+15: // 0xB0..0xBF
		count := int(b - structBase)
		tag, err := u.byteAt()
		if err != nil {
			return nil, err
		}
		fields, err := u.readStructFields(count)
		if err != nil {
			return nil, err
		}
		return &PackStruct{Tag: tag, Fields: fields}, nil
	case b == int8Tag:
		v, err := u.take(1)
		if err != nil {
			return nil, err
		}
		return int64(int8(v[0])), nil
	case b == int16Tag:
		l, err := u.readLen(2)
		if err != nil {
			return nil, err
		}
		return int64(int16(uint16(l))), nil
	case b == int32Tag:
		l, err := u.readLen(4)
		if err != nil {
			return nil, err
		}
		return int64(int32(uint32(l))), nil
	case b == int64Tag:
		l, err := u.readLen(8)
		if err != nil {
			return nil, err
		}
		return l, nil
	case b == float64Tag:
		v, err := u.take(8)
		if err != nil {
			return nil, err
		}
		return math.Float64frombits(binary.BigEndian.Uint64(v)), nil
	case b >= bytes8Tag && b <= bytes32Tag: // 0xCC/CD/CE
		w := 1 << (b - bytes8Tag)
		l, err := u.readLen(w)
		if err != nil {
			return nil, err
		}
		v, err := u.take(int(l))
		if err != nil {
			return nil, err
		}
		return v, nil
	case b >= string8Tag && b <= string32Tag: // 0xD0/D1/D2
		w := 1 << (b - string8Tag)
		l, err := u.readLen(w)
		if err != nil {
			return nil, err
		}
		v, err := u.take(int(l))
		if err != nil {
			return nil, err
		}
		return string(v), nil
	case b >= list8Tag && b <= list32Tag: // 0xD4/D5/D6
		w := 1 << (b - list8Tag)
		l, err := u.readLen(w)
		if err != nil {
			return nil, err
		}
		return u.readList(int(l))
	case b >= map8Tag && b <= map32Tag: // 0xD8/D9/DA
		w := 1 << (b - map8Tag)
		l, err := u.readLen(w)
		if err != nil {
			return nil, err
		}
		return u.readMap(int(l))
	case b == uuidTag:
		v, err := u.take(16)
		if err != nil {
			return nil, err
		}
		return cypher.UUIDValue(v), nil
	default:
		return nil, fmt.Errorf("bolt: unhandled packstream tag 0x%02X", b)
	}
}

func (u *Unpacker) readList(n int) ([]any, error) {
	if err := u.need(n); err != nil { // an element has at least one byte
		return nil, err
	}
	out := make([]any, 0, n)
	for i := 0; i < n; i++ {
		v, err := u.ReadValue()
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func (u *Unpacker) readMap(n int) (map[string]any, error) {
	if err := u.need(2 * n); err != nil { // so have a key and a value each
		return nil, err
	}
	out := make(map[string]any, n)
	for i := 0; i < n; i++ {
		kv, err := u.ReadValue()
		if err != nil {
			return nil, err
		}
		v, err := u.ReadValue()
		if err != nil {
			return nil, err
		}
		key, ok := kv.(string)
		if !ok {
			// Bolt maps from clients are expected to have string keys; coerce otherwise.
			key = fmt.Sprintf("%v", kv)
		}
		out[key] = v
	}
	return out, nil
}

func (u *Unpacker) readStructFields(n int) ([]any, error) {
	out := make([]any, n)
	for i := 0; i < n; i++ {
		v, err := u.ReadValue()
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

// PackStruct is a decoded PackStream struct: a tag byte plus its fields.
type PackStruct struct {
	Tag    byte
	Fields []any
}
