package cypher

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"sync/atomic"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// nanCount makes the key of each NaN different, because NaN equals nothing.
var nanCount atomic.Uint64

// groupingKey returns the same key for two lists of values if DISTINCT, UNION
// and grouping treat them as one. Every value starts with its kind, and
// strings have their length, so no value can look like another.
func groupingKey(values []any) string {
	key := make([]byte, 0, 16*len(values))
	for _, value := range values {
		key = appendGroupingKey(key, value)
	}
	return string(key)
}

func appendElementKey(key []byte, kind byte, id uint64, source uint32) []byte {
	key = strconv.AppendUint(append(key, kind), id, 10)
	return append(strconv.AppendUint(append(key, ':'), uint64(source), 10), ';')
}

func appendGroupingKey(key []byte, value any) []byte {
	switch value := graph.Expand(value).(type) {
	case nil:
		return append(key, 'N')
	case bool:
		if value {
			return append(key, 'T')
		}
		return append(key, 'F')
	case int64:
		return append(strconv.AppendInt(append(key, 'i'), value, 10), ';')
	case float64:
		if math.IsNaN(value) {
			return append(strconv.AppendUint(append(key, '?'), nanCount.Add(1), 10), ';')
		}
		// A FLOAT without a fraction equals the INTEGER, and -0.0 equals 0.
		// 2^63 is the first FLOAT that is too large for an INTEGER.
		if value == math.Trunc(value) && value >= math.MinInt64 && value < 1<<63 {
			return appendGroupingKey(key, int64(value))
		}
		return append(strconv.AppendUint(append(key, 'f'), math.Float64bits(value), 16), ';')
	case string:
		return appendGroupingText(key, 's', value)
	case *graph.Node:
		return appendElementKey(key, 'n', value.ID, value.Source)
	case *graph.Relationship:
		return appendElementKey(key, 'r', value.ID, value.Source)
	case []any:
		return appendGroupingList(key, '[', value)
	case PathValue:
		return appendGroupingList(key, 'p', value)
	case map[string]any:
		names := make([]string, 0, len(value))
		for name := range value {
			names = append(names, name)
		}
		sort.Strings(names)
		key = append(key, '{')
		for _, name := range names {
			key = appendGroupingKey(appendGroupingText(key, 's', name), value[name])
		}
		return append(key, '}')
	case DurationValue:
		return fmt.Appendf(key, "d%d,%d,%d;", value.Months, value.Days, value.Seconds*1_000_000_000+value.Nanos)
	case PointValue:
		key = fmt.Appendf(key, "@%d,%t", value.SRID, value.HasZ)
		for _, coordinate := range []float64{value.X, value.Y, value.Z} {
			key = appendGroupingKey(key, coordinate)
		}
		return key
	default:
		return appendGroupingText(key, 'v', fmt.Sprintf("%T %v", value, value))
	}
}

func appendGroupingList(key []byte, kind byte, values []any) []byte {
	key = append(key, kind)
	for _, value := range values {
		key = appendGroupingKey(key, value)
	}
	return append(key, ']')
}

func appendGroupingText(key []byte, kind byte, text string) []byte {
	key = append(strconv.AppendInt(append(key, kind), int64(len(text)), 10), ':')
	return append(key, text...)
}
