package cypher

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// RehydrateTemporal reconstructs a typed temporal value from its canonical string form (the output of TemporalString()),
// inverting the lossy codec round-trip that otherwise collapses stored temporals to plain strings. Disk backends use this so
// properties holding date/time/duration values retain their type for arithmetic, comparison, and component access. It reuses
// the same parsers the engine uses when it first reads these strings, guaranteeing byte-identical results to in-memory values.
func RehydrateTemporal(s string) (any, error) {
	if len(s) == 0 {
		return nil, fmt.Errorf("cypher: cannot rehydrate empty temporal")
	}
	if point, ok := rehydrateLegacyPoint(s); ok {
		return point, nil
	}
	// Duration: ISO 8601, always begins with 'P'.
	if s[0] == 'P' {
		return parseDuration(s)
	}
	function := "date"
	if zoned := hasTemporalZone(s); strings.Contains(s, "T") {
		function = "localdatetime"
		if zoned {
			function = "datetime"
		}
	} else if strings.Contains(s, ":") {
		function = "localtime"
		if zoned {
			function = "time"
		}
	}
	value, err := storedTemporal(function, s)
	if err != nil {
		return nil, fmt.Errorf("cypher: cannot rehydrate temporal %q: %w", s, err)
	}
	return value, nil
}

// storedTemporal reads the text of a stored value. It accepts zones that a
// query cannot name, so that values of earlier versions keep their type.
func storedTemporal(function, s string) (any, error) {
	// Most values do not need the full reader, which is slower.
	for _, layout := range []string{"2006-01-02", "2006-01-02T15:04:05Z07:00", "2006-01-02T15:04:05", "15:04:05Z07:00", "15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			_, offset := t.Zone()
			return temporalNow(function, atOffset(t, fixedZone(offset))), nil
		}
	}
	read, err := readTemporalText(function, s)
	if err != nil {
		return nil, err
	}
	wall, err := read.wallTime()
	if err != nil {
		return nil, err
	}
	zone, err := read.offsetZone()
	if err != nil {
		return nil, err
	}
	if function == "datetime" && read.zone != "" {
		named, err := temporalZone(read.zone)
		if err != nil && read.zone != "Local" {
			named, err = time.LoadLocation(read.zone)
		}
		if err != nil {
			_, offset := wall.In(cmp.Or(zone, time.UTC)).Zone()
			named = time.FixedZone(read.zone, offset)
		}
		if zone == nil {
			return DateTimeValue{t: reinterpretWallClock(wall, named)}, nil
		}
		// The offset gives the instant, also in the hour that the end of summer
		// time repeats and after a change of the rules of the zone.
		return DateTimeValue{t: atOffset(wall, zone).In(named)}, nil
	}
	return temporalNow(function, atOffset(wall, cmp.Or(zone, time.UTC))), nil
}

// rehydrateLegacyPoint handles records written before the codec had a typed
// POINT representation. Those records encoded PointValue.String(), which
// retained coordinates and dimension but not CRS metadata; infer the Cypher
// default CRS for that dimensionality while preserving the available data.
func rehydrateLegacyPoint(s string) (PointValue, bool) {
	if !strings.HasPrefix(s, "point({") || !strings.HasSuffix(s, "})") {
		return PointValue{}, false
	}
	coordinates := map[string]float64{}
	var srid int64
	hasSRID := false
	fields := strings.Split(strings.TrimSuffix(strings.TrimPrefix(s, "point({"), "})"), ",")
	for _, field := range fields {
		key, raw, ok := strings.Cut(field, ":")
		if !ok {
			return PointValue{}, false
		}
		key, raw = strings.TrimSpace(key), strings.TrimSpace(raw)
		if key == "srid" {
			var err error
			srid, err = strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return PointValue{}, false
			}
			hasSRID = true
			continue
		}
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return PointValue{}, false
		}
		coordinates[key] = value
	}
	x, hasX := coordinates["x"]
	y, hasY := coordinates["y"]
	z, hasZ := coordinates["z"]
	if !hasX || !hasY || len(coordinates) != 2 && len(coordinates) != 3 {
		return PointValue{}, false
	}
	if !hasSRID {
		srid = 7203
		if hasZ {
			srid = 9157
		}
	}
	return PointValue{X: x, Y: y, Z: z, SRID: srid, HasZ: hasZ}, true
}

// hasTemporalZone reports whether a date/time canonical string carries an explicit zone — a bracketed IANA name, a numeric offset
// (+HH[-MM[:SS]]), or a trailing 'Z'. For datetimes the marker must appear after the 'T' separator so dashes in the date part are
// ignored; for bare times there is no date part, so any such marker (or trailing Z) is an offset.
// init registers the engine's temporal rehydrator with the graph codec so that every persistence backend restores concrete
// temporal types when decoding stored values, keeping disk round-trips identical to in-memory values.
func init() {
	graph.TemporalDecoder = RehydrateTemporal
}

func hasTemporalZone(s string) bool {
	if strings.ContainsRune(s, '[') {
		return true
	}
	probe := s
	if i := strings.IndexByte(s, 'T'); i >= 0 {
		probe = s[i+1:] // ignore the date portion entirely
	}
	for i := 0; i < len(probe); i++ {
		switch c := probe[i]; c {
		case '+', '-':
			if i+2 < len(probe) && isDigitRune(rune(probe[i+1])) && isDigitRune(rune(probe[i+2])) {
				return true
			}
		case 'Z':
			if i == len(probe)-1 || !isDigitRune(rune(probe[i-1])) {
				return true
			}
		}
	}
	return false
}

func isDigitRune(r rune) bool { return r >= '0' && r <= '9' }
