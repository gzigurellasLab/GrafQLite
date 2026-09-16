package cypher

import (
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/graph"
	"strings"
)

// RehydrateTemporal reconstructs a typed temporal value from its canonical string form (the output of TemporalString()),
// inverting the lossy codec round-trip that otherwise collapses stored temporals to plain strings. Disk backends use this so
// properties holding date/time/duration values retain their type for arithmetic, comparison, and component access. It reuses
// the same parsers the engine uses when it first reads these strings, guaranteeing byte-identical results to in-memory values.
func RehydrateTemporal(s string) (any, error) {
	if len(s) == 0 {
		return nil, fmt.Errorf("cypher: cannot rehydrate empty temporal")
	}
	// Duration: ISO 8601, always begins with 'P'.
	if s[0] == 'P' {
		return parseDuration(s)
	}
	if strings.ContainsRune(s, 'T') {
		// Datetime family: zoned when a zone follows the clock, otherwise local.
		if hasTemporalZone(s) {
			t, err := parseDateTimeString(s)
			if err != nil {
				return nil, fmt.Errorf("cypher: cannot rehydrate temporal %q", s)
			}
			return DateTimeValue{t}, nil
		}
		l, err := parseLocalDateTime(s)
		if err != nil {
			return nil, fmt.Errorf("cypher: cannot rehydrate temporal %q", s)
		}
		return l, nil
	}
	if strings.ContainsRune(s, ':') {
		// Time family: zoned when a numeric offset (or bracketed zone) follows the clock.
		if hasTemporalZone(s) {
			t, ok := parseClockString(s, true)
			if !ok {
				return nil, fmt.Errorf("cypher: cannot rehydrate temporal %q", s)
			}
			return TimeValue{t}, nil
		}
		t, ok := parseClockString(s, false)
		if !ok {
			return nil, fmt.Errorf("cypher: cannot rehydrate temporal %q", s)
		}
		return LocalTimeValue{t}, nil
	}
	d, err := parseDate(s)
	if err != nil {
		return nil, fmt.Errorf("cypher: cannot rehydrate temporal %q", s)
	}
	return d, nil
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
