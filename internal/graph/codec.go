package graph

import (
	"encoding/binary"
	"fmt"
	"math"
)

// Type tags used in the on-disk property encoding.
const (
	typeNil         byte = 0
	typeBool        byte = 1
	typeInt         byte = 2
	typeFloat       byte = 3
	typeString      byte = 4
	typeList        byte = 5
	typeTemp        byte = 6
	typeFloat32List byte = 7
)

// TemporalDecoder, when set by the query engine (e.g. cypher), converts a temporal's canonical string back into its concrete
// typed value on decode. When nil, temporals decode to their plain canonical string form. This keeps graph free of any dependency
// on the query language while letting every persistence backend re-hydrate stored date/time/duration values uniformly.
var TemporalDecoder func(string) (any, error)

// AppendValue encodes a property value into buf. It returns the extended
// slice. v must be a valid property value (see ValidateValue).
func AppendValue(buf []byte, v any) []byte {
	switch t := v.(type) {
	case nil:
		buf = append(buf, typeNil)
	case bool:
		buf = append(buf, typeBool)
		if t {
			buf = append(buf, 1)
		} else {
			buf = append(buf, 0)
		}
	case int64:
		buf = append(buf, typeInt)
		var tmp [8]byte
		binary.BigEndian.PutUint64(tmp[:], uint64(t))
		buf = append(buf, tmp[:]...)
	case float64:
		buf = append(buf, typeFloat)
		var tmp [8]byte
		binary.BigEndian.PutUint64(tmp[:], math.Float64bits(t))
		buf = append(buf, tmp[:]...)
	case string:
		buf = append(buf, typeString)
		var tmp [4]byte
		binary.BigEndian.PutUint32(tmp[:], uint32(len(t)))
		buf = append(buf, tmp[:]...)
		buf = append(buf, t...)
	case []any:
		buf = append(buf, typeList)
		var tmp [4]byte
		binary.BigEndian.PutUint32(tmp[:], uint32(len(t)))
		buf = append(buf, tmp[:]...)
		for _, el := range t {
			buf = AppendValue(buf, el)
		}
	case Float32List:
		buf = append(buf, typeFloat32List)
		var tmp [4]byte
		binary.BigEndian.PutUint32(tmp[:], uint32(len(t)))
		buf = append(buf, tmp[:]...)
		for _, el := range t {
			var value [4]byte
			binary.BigEndian.PutUint32(value[:], math.Float32bits(el))
			buf = append(buf, value[:]...)
		}
	case Temporal:
		// Temporal values are serialized by their canonical string form.
		buf = append(buf, typeTemp)
		str := t.TemporalString()
		var tmp [4]byte
		binary.BigEndian.PutUint32(tmp[:], uint32(len(str)))
		buf = append(buf, tmp[:]...)
		buf = append(buf, str...)
	default:
		panic(fmt.Sprintf("graph: cannot encode value of type %T", v))
	}
	return buf
}

// DecodeValue decodes one property value from buf. It returns the value and
// the number of bytes consumed.
func DecodeValue(buf []byte) (any, int, error) {
	if len(buf) < 1 {
		return nil, 0, fmt.Errorf("graph: truncated value (want type byte)")
	}
	typ := buf[0]
	switch typ {
	case typeNil:
		return nil, 1, nil
	case typeBool:
		if len(buf) < 2 {
			return nil, 0, fmt.Errorf("graph: truncated bool value")
		}
		return buf[1] != 0, 2, nil
	case typeInt:
		if len(buf) < 9 {
			return nil, 0, fmt.Errorf("graph: truncated int64 value")
		}
		return int64(binary.BigEndian.Uint64(buf[1:9])), 9, nil
	case typeFloat:
		if len(buf) < 9 {
			return nil, 0, fmt.Errorf("graph: truncated float64 value")
		}
		return math.Float64frombits(binary.BigEndian.Uint64(buf[1:9])), 9, nil
	case typeString:
		if len(buf) < 5 {
			return nil, 0, fmt.Errorf("graph: truncated string length")
		}
		n := int(binary.BigEndian.Uint32(buf[1:5]))
		if len(buf) < 5+n {
			return nil, 0, fmt.Errorf("graph: truncated string value")
		}
		return string(buf[5 : 5+n]), 5 + n, nil
	case typeList:
		if len(buf) < 5 {
			return nil, 0, fmt.Errorf("graph: truncated list length")
		}
		n := int(binary.BigEndian.Uint32(buf[1:5]))
		pos := 5
		out := make([]any, 0, n)
		for i := 0; i < n; i++ {
			el, used, err := DecodeValue(buf[pos:])
			if err != nil {
				return nil, 0, fmt.Errorf("graph: list element %d: %w", i, err)
			}
			pos += used
			out = append(out, el)
		}
		return out, pos, nil
	case typeFloat32List:
		if len(buf) < 5 {
			return nil, 0, fmt.Errorf("graph: truncated float32 list length")
		}
		n := int(binary.BigEndian.Uint32(buf[1:5]))
		if len(buf) < 5+4*n {
			return nil, 0, fmt.Errorf("graph: truncated float32 list value")
		}
		out := make(Float32List, n)
		for i := range out {
			out[i] = math.Float32frombits(binary.BigEndian.Uint32(buf[5+4*i : 9+4*i]))
		}
		return out, 5 + 4*n, nil
	case typeTemp:
		if len(buf) < 5 {
			return nil, 0, fmt.Errorf("graph: truncated temporal length")
		}
		n := int(binary.BigEndian.Uint32(buf[1:5]))
		if len(buf) < 5+n {
			return nil, 0, fmt.Errorf("graph: truncated temporal value")
		}
		str := string(buf[5 : 5+n])
		// Re-hydrate to the concrete temporal type when the engine registered a decoder; otherwise keep the canonical string.
		if TemporalDecoder != nil {
			if rv, err := TemporalDecoder(str); err == nil {
				return rv, 5 + n, nil
			}
		}
		return str, 5 + n, nil
	default:
		return nil, 0, fmt.Errorf("graph: unknown value type byte 0x%02x", typ)
	}
}
