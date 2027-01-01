package graph

import (
	"bytes"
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
	typeUUID        byte = 8
	typeVector      byte = 9
	typeByteArray   byte = 10
)

// TemporalDecoder, when set by the query engine (e.g. cypher), converts a temporal's canonical string back into its concrete
// typed value on decode. When nil, temporals decode to their plain canonical string form. This keeps graph free of any dependency
// on the query language while letting every persistence backend re-hydrate stored date/time/duration values uniformly.
var TemporalDecoder func(string) (any, error)

// UUIDDecoder rehydrates UUID properties without introducing a dependency on
// the package that owns the concrete UUID value type.
var UUIDDecoder func([16]byte) any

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
	case ByteArray:
		buf = binary.BigEndian.AppendUint32(append(buf, typeByteArray), uint32(len(t)))
		buf = append(buf, t...)
	case Vector:
		buf = append(buf, typeVector)
		var tmp [4]byte
		binary.BigEndian.PutUint32(tmp[:], uint32(len(t.coordinateType)))
		buf = append(buf, tmp[:]...)
		buf = append(buf, t.coordinateType...)
		binary.BigEndian.PutUint32(tmp[:], uint32(len(t.coordinates)))
		buf = append(buf, tmp[:]...)
		for _, coordinate := range t.coordinates {
			if number, ok := coordinate.(float32); ok {
				coordinate = float64(number) // exactly preserves every FLOAT32 coordinate
			}
			buf = AppendValue(buf, coordinate)
		}
	case UUID:
		buf = append(buf, typeUUID)
		value := t.UUIDBytes()
		buf = append(buf, value[:]...)
	case SpatialValue:
		x, y, z, srid, hasZ := t.SpatialCoordinates()
		var str string
		if hasZ {
			str = fmt.Sprintf("point({x: %g, y: %g, z: %g, srid: %d})", x, y, z, srid)
		} else {
			str = fmt.Sprintf("point({x: %g, y: %g, srid: %d})", x, y, srid)
		}
		buf = append(buf, typeTemp)
		var tmp [4]byte
		binary.BigEndian.PutUint32(tmp[:], uint32(len(str)))
		buf = append(buf, tmp[:]...)
		buf = append(buf, str...)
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

// AppendComparable encodes a value like AppendValue, but a float with the value
// of an integer becomes that integer. Neo4j tells -0.0 from 0.
func AppendComparable(buf []byte, value any) []byte { return appendComparable(buf, value, true) }

func appendComparable(buf []byte, value any, signedZero bool) []byte {
	switch value := Expand(value).(type) {
	case float64:
		negativeZero := signedZero && value == 0 && math.Signbit(value)
		if value == math.Trunc(value) && value >= math.MinInt64 && value < math.MaxInt64 && !negativeZero {
			return AppendValue(buf, int64(value))
		}
	case []any:
		// The type list keeps [1] apart from 1.
		buf = append(AppendValue(buf, []any{}), binary.BigEndian.AppendUint32(nil, uint32(len(value)))...)
		for _, item := range value {
			buf = appendComparable(buf, item, signedZero)
		}
		return buf
	}
	return AppendValue(buf, value)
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
	case typeByteArray:
		if len(buf) < 5 {
			return nil, 0, fmt.Errorf("graph: truncated byte array length")
		}
		n := int(binary.BigEndian.Uint32(buf[1:5]))
		if len(buf)-5 < n {
			return nil, 0, fmt.Errorf("graph: truncated byte array")
		}
		return ByteArray(bytes.Clone(buf[5 : 5+n])), 5 + n, nil
	case typeVector:
		if len(buf) < 5 {
			return nil, 0, fmt.Errorf("graph: truncated vector coordinate type length")
		}
		typeLen := int(binary.BigEndian.Uint32(buf[1:5]))
		if len(buf) < 5+typeLen+4 {
			return nil, 0, fmt.Errorf("graph: truncated vector coordinate type")
		}
		coordinateType := string(buf[5 : 5+typeLen])
		n := int(binary.BigEndian.Uint32(buf[5+typeLen : 9+typeLen]))
		if n == 0 || n > 4096 {
			return nil, 0, fmt.Errorf("graph: invalid vector dimension %d", n)
		}
		pos := 9 + typeLen
		coordinates := make([]any, 0, n)
		for i := 0; i < n; i++ {
			coordinate, used, err := DecodeValue(buf[pos:])
			if err != nil {
				return nil, 0, fmt.Errorf("graph: vector coordinate %d: %w", i, err)
			}
			pos += used
			if number, ok := coordinate.(float64); ok && coordinateType == "FLOAT32" {
				coordinate = float32(number) // as it was before it was stored
			}
			coordinates = append(coordinates, coordinate)
		}
		vector := NewVector(coordinateType, coordinates)
		if err := ValidateValue(vector); err != nil {
			return nil, 0, fmt.Errorf("graph: invalid vector: %w", err)
		}
		return vector, pos, nil
	case typeUUID:
		if len(buf) < 17 {
			return nil, 0, fmt.Errorf("graph: truncated UUID value")
		}
		var value [16]byte
		copy(value[:], buf[1:17])
		if UUIDDecoder != nil {
			return UUIDDecoder(value), 17, nil
		}
		return value, 17, nil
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
		if point, ok := parseStoredPoint(str); ok {
			return point, 5 + n, nil
		}
		return str, 5 + n, nil
	default:
		return nil, 0, fmt.Errorf("graph: unknown value type byte 0x%02x", typ)
	}
}
