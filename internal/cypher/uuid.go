package cypher

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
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

// parseUUID reads five hexadecimal numbers. As in Neo4j, they can be shorter, and
// digits that do not fit are left out: 1-2-3-4-5 is valid.
func parseUUID(text string) (UUIDValue, error) {
	groups := strings.Split(text, "-")
	valid := len(text) <= 36 && len(groups) == 5
	numbers := [5]uint64{}
	for i := 0; valid && i < len(groups); i++ {
		number, err := strconv.ParseInt(groups[i], 16, 64)
		numbers[i], valid = uint64(number), err == nil
	}
	if !valid {
		return UUIDValue{}, argumentMistake(func(function string) error {
			return &describedError{argumentError("The argument `input` in the `%s()` function must be a valid uuid string.", function),
				gqlstatus.New("22N38", function).Because("22N04", text, "input",
					"'The UUID string must consist of 32 hexadecimal digits displayed in 5 groups, separated by 4 hyphens.'")}
		})
	}
	return uuidOf(numbers[0]<<32|numbers[1]&0xffff<<16|numbers[2]&0xffff, numbers[3]<<48|numbers[4]&0xffffffffffff), nil
}

func uuidOf(most, least uint64) UUIDValue {
	var value UUIDValue
	binary.BigEndian.PutUint64(value[:8], most)
	binary.BigEndian.PutUint64(value[8:], least)
	return value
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
			return nil, needsText(args[0])
		}
		return parseUUID(text)
	case 2:
		if args[0] == nil || args[1] == nil {
			return nil, nil
		}
		var halves [2]uint64
		for i, arg := range args {
			half, isInteger := arg.(int64)
			if !isInteger {
				return nil, wrongArgument(arg, "INTEGER", "%s() requires integers%.0s")
			}
			halves[i] = uint64(half)
		}
		return uuidOf(halves[0], halves[1]), nil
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
		return nil, wrongArgument(args[0], "UUID", "%s() requires a uuid%.0s")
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

// UUIDFromText returns the value that the function uuid has for a text.
func UUIDFromText(text string) (UUIDValue, error) { return parseUUID(text) }
