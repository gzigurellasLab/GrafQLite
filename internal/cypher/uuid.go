package cypher

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// UUIDValue is a first-class 128-bit Cypher UUID property value.
type UUIDValue [16]byte

func init() {
	graph.UUIDDecoder = func(value [16]byte) any { return UUIDValue(value) }
}

func (u UUIDValue) UUIDBytes() [16]byte { return [16]byte(u) }

func (u UUIDValue) String() string {
	var out [36]byte
	hex.Encode(out[0:8], u[0:4])
	out[8] = '-'
	hex.Encode(out[9:13], u[4:6])
	out[13] = '-'
	hex.Encode(out[14:18], u[6:8])
	out[18] = '-'
	hex.Encode(out[19:23], u[8:10])
	out[23] = '-'
	hex.Encode(out[24:36], u[10:16])
	return string(out[:])
}

func parseUUID(text string) (UUIDValue, error) {
	if len(text) != 36 || text[8] != '-' || text[13] != '-' || text[18] != '-' || text[23] != '-' {
		return UUIDValue{}, fmt.Errorf("cypher: uuid() expects 32 hexadecimal digits in 8-4-4-4-12 form")
	}
	var raw [32]byte
	position := 0
	for i := range text {
		if text[i] == '-' {
			continue
		}
		raw[position] = text[i]
		position++
	}
	var value UUIDValue
	if _, err := hex.Decode(value[:], raw[:]); err != nil {
		return UUIDValue{}, fmt.Errorf("cypher: uuid() expects hexadecimal digits: %w", err)
	}
	return value, nil
}

func fnUUID(args []any) (any, error) {
	switch len(args) {
	case 0:
		var value UUIDValue
		if _, err := rand.Read(value[:]); err != nil {
			return nil, fmt.Errorf("cypher: uuid() could not generate a UUID: %w", err)
		}
		return value, nil
	case 1:
		if args[0] == nil {
			return nil, nil
		}
		text, ok := args[0].(string)
		if !ok {
			return nil, fmt.Errorf("cypher: uuid() expects a STRING, got %s", describe(args[0]))
		}
		return parseUUID(text)
	case 2:
		if args[0] == nil || args[1] == nil {
			return nil, nil
		}
		most, mostOK := args[0].(int64)
		least, leastOK := args[1].(int64)
		if !mostOK || !leastOK {
			return nil, fmt.Errorf("cypher: uuid() expects two INTEGER arguments")
		}
		var value UUIDValue
		binary.BigEndian.PutUint64(value[:8], uint64(most))
		binary.BigEndian.PutUint64(value[8:], uint64(least))
		return value, nil
	default:
		return nil, fmt.Errorf("cypher: uuid() takes zero, one, or two arguments")
	}
}

func fnUUIDBits(args []any, mostSignificant bool) (any, error) {
	name := "uuid.leastSignificantBits()"
	if mostSignificant {
		name = "uuid.mostSignificantBits()"
	}
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: %s takes one argument", name)
	}
	if args[0] == nil {
		return nil, nil
	}
	value, ok := args[0].(UUIDValue)
	if !ok {
		return nil, fmt.Errorf("cypher: %s expects a UUID", name)
	}
	if mostSignificant {
		return int64(binary.BigEndian.Uint64(value[:8])), nil
	}
	return int64(binary.BigEndian.Uint64(value[8:])), nil
}

func isUUIDFunction(name string) bool {
	switch strings.ToLower(name) {
	case "uuid", "uuid.mostsignificantbits", "uuid.leastsignificantbits":
		return true
	default:
		return false
	}
}
