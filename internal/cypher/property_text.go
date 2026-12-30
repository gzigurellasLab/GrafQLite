package cypher

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// noSeconds finds a time of day without seconds, but not an offset.
var noSeconds = regexp.MustCompile(`(^|T)(\d\d:\d\d)($|[^:\d])`)

// PropertyValueText writes the value of a property as Neo4j does in the errors
// of violated constraints.
func PropertyValueText(value any) string {
	switch v := value.(type) {
	case string:
		return "'" + v + "'"
	case float64:
		return formatFloat(v)
	case []any:
		items := make([]string, len(v))
		for i, item := range v {
			items[i] = PropertyValueText(item)
			if point, ok := item.(PointValue); ok {
				items[i] = point.String()
			}
		}
		return "[" + strings.Join(items, ", ") + "]"
	case TimeValue, LocalTimeValue, DateTimeValue, LocalDateTimeValue:
		return noSeconds.ReplaceAllString(fmt.Sprint(v), "$1$2:00$3")
	case PointValue:
		return pointText(v)
	default:
		return fmt.Sprint(v)
	}
}

// pointText writes a point like GeoJSON.
func pointText(p PointValue) string {
	coordinates := formatFloat(p.X) + ", " + formatFloat(p.Y)
	if p.HasZ {
		coordinates += ", " + formatFloat(p.Z)
	}
	authority, code := "sr-org", strconv.FormatInt(p.SRID, 10)
	if strings.HasPrefix(crsNames[p.SRID], "wgs-84") {
		authority = "epsg"
	}
	return `{geometry: {type: "Point", coordinates: [` + coordinates + `], crs: {type: link, properties: {href: "https://spatialreference.org/ref/` +
		authority + "/" + code + `/", code: ` + code + `}}}}`
}
