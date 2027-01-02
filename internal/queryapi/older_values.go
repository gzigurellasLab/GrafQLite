package queryapi

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// olderValue adds a value as the row of an answer has it: elements are only
// their properties.
func olderValue(out []byte, value any) ([]byte, error) {
	value, err := fromBolt(value)
	if err != nil {
		return out, err
	}
	switch value := value.(type) {
	case node:
		return appendMap(out, value.properties, olderValue)
	case relationship:
		return appendMap(out, value.properties, olderValue)
	case path:
		return appendList(out, value, olderValue)
	case []any:
		return appendList(out, value, olderValue)
	case map[string]any:
		return appendMap(out, value, olderValue)
	case []byte:
		return appendSigned(out, value), nil
	case graph.ByteArray:
		return appendSigned(out, value), nil
	case cypher.PointValue:
		return appendGeoJSON(out, value), nil
	case cypher.DateTimeValue, cypher.LocalDateTimeValue, cypher.TimeValue, cypher.LocalTimeValue:
		return appendText(out, shortClock(fmt.Sprint(value))), nil
	}
	return plain(out, value)
}

// appendSigned adds bytes as the numbers from -128 to 127.
func appendSigned(out, value []byte) []byte {
	out, _ = appendList(out, slices.Collect(func(yield func(any) bool) {
		for _, b := range value {
			if !yield(int64(int8(b))) {
				return
			}
		}
	}), plain) // numbers have no errors
	return out
}

var clock = regexp.MustCompile(`(\d\d:\d\d)(:\d\d)(\.\d+)?`)

// shortClock writes a time of day without seconds if they are zero, and their
// fraction with three, six, or nine digits.
func shortClock(text string) string {
	at := clock.FindStringSubmatchIndex(text)
	if at == nil {
		return text
	}
	seconds, fraction := text[at[4]:at[5]], ""
	if at[6] >= 0 {
		fraction = text[at[6]:at[7]]
		fraction += strings.Repeat("0", (3-(len(fraction)-1)%3)%3)
	} else if seconds == ":00" {
		seconds = ""
	}
	return text[:at[3]] + seconds + fraction + text[at[1]:]
}

// appendGeoJSON adds a point as GeoJSON.
func appendGeoJSON(out []byte, point cypher.PointValue) []byte {
	names := map[int64]string{7203: "cartesian", 9157: "cartesian-3d", 4326: "wgs-84", 4979: "wgs-84-3d"}
	id, authority := int64(point.SRID), "sr-org"
	if strings.HasPrefix(names[id], "wgs") {
		authority = "epsg"
	}
	coordinates := cypher.FormatFloat(point.X) + "," + cypher.FormatFloat(point.Y)
	if point.HasZ {
		coordinates += "," + cypher.FormatFloat(point.Z)
	}
	return fmt.Appendf(out, `{"type":"Point","coordinates":[%s],"crs":{"srid":%d,"name":"%s","type":"link","properties":`+
		`{"href":"https://spatialreference.org/ref/%s/%d/ogcwkt/","type":"ogcwkt"}}}`, coordinates, id, names[id], authority, id)
}

// metaOf describes the elements and the types of a value. A list and a map have
// those of their items.
func metaOf(value any) []string {
	value, _ = fromBolt(value) // its error comes with the value itself
	kind := "null"
	switch value := value.(type) {
	case node:
		return []string{elementMeta("node", value.number, value.id, value.deleted)}
	case relationship:
		return []string{elementMeta("relationship", value.number, value.id, value.deleted)}
	case path:
		return []string{"[" + strings.Join(metaOf([]any(value)), ",") + "]"}
	case []any:
		var all []string
		for _, item := range value {
			all = append(all, metaOf(item)...)
		}
		return all
	case map[string]any:
		var all []string
		for _, key := range slices.Sorted(maps.Keys(value)) {
			all = append(all, metaOf(value[key])...)
		}
		return all
	case cypher.DateValue:
		kind = "date"
	case cypher.TimeValue:
		kind = "time"
	case cypher.LocalTimeValue:
		kind = "localtime"
	case cypher.DateTimeValue:
		kind = "datetime"
	case cypher.LocalDateTimeValue:
		kind = "localdatetime"
	case cypher.DurationValue:
		kind = "duration"
	case cypher.PointValue:
		kind = "point"
	}
	if kind == "null" {
		return []string{kind}
	}
	return []string{`{"type":"` + kind + `"}`}
}

func elementMeta(kind string, number int64, id string, deleted bool) string {
	text := append([]byte(`{"id":`), strconv.FormatInt(number, 10)...)
	text = appendText(append(text, `,"elementId":`...), id)
	return string(text) + `,"type":"` + kind + `","deleted":` + strconv.FormatBool(deleted) + "}"
}
