package cypher

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

func parseDate(s string) (DateValue, error) {
	layouts := []string{"2006-01-02", "20060102", "2006-01", "200601"}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return DateValue{t: t}, nil
		}
	}
	// Week dates (2015-W30-2, 2015-W30) and compact forms (2015W302).
	if t, ok := parseISODateTime(s); ok {
		return DateValue{t: t}, nil
	}
	// Signed / wide years that time.Parse cannot handle.
	if wt := parseWideTemporal(s); wt != nil {
		return DateValue{t: *wt}, nil
	}
	return DateValue{}, fmt.Errorf("cypher: invalid date %q", s)
}

func parseLocalDateTime(s string) (LocalDateTimeValue, error) {
	// Wide years (>4 digits or signed) must bypass time.Parse, which truncates the
	// clock at extreme years in Go's wall-clock encoding; construct them directly.
	if isWideYearString(s) {
		if wt := parseWideTemporal(s); wt != nil {
			return LocalDateTimeValue{t: *wt}, nil
		}
		return LocalDateTimeValue{}, fmt.Errorf("cypher: invalid local datetime %q", s)
	}
	layouts := []string{"2006-01-02T15:04:05", "2006-01-02T15:04:05.999999999", "2006-01-02T15:04"}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return LocalDateTimeValue{t: t}, nil
		}
	}
	if wt := parseWideTemporal(s); wt != nil {
		return LocalDateTimeValue{t: *wt}, nil
	}
	return LocalDateTimeValue{}, fmt.Errorf("cypher: invalid local datetime %q", s)
}

// isWideYearString reports whether the leading year field of a temporal string has
// more than four digits or an explicit sign, indicating Go's time.Parse would lose clock precision.
func isWideYearString(s string) bool {
	i := 0
	if len(s) > 0 && (s[0] == '+' || s[0] == '-') {
		i = 1
	}
	n := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		n++
		i++
	}
	return n > 4 && i < len(s) && s[i] == '-'
}

// addCalendarTime adds a fractional-calendar-unit remainder (in nanoseconds, < one day when called per-component) to the
// duration, carrying any whole days it represents into the day field. This mirrors Neo4j: a fraction of a month/day/week is
// converted to time and its integer-day part joins D, whereas explicit H/M/S components are never carried (see addTime).
func addCalendarTime(d *DurationValue, ns int64) {
	d.Days += ns / 86_400_000_000_000
	addTime(d, ns%86_400_000_000_000)
}

// normalize carries nanosecond overflow into seconds so Nanos stays within
// (-1e9, 1e9), matching how map/approximate constructors canonicalize values.
func (d *DurationValue) normalize() {
	d.Seconds += d.Nanos / 1e9
	d.Nanos = d.Nanos % 1e9
}

// decToNanos parses a signed decimal string (e.g. "1.999", "-2", "+3") into an
// exact nanosecond count without going through float64, so sub-second precision
// is preserved for round-tripping against integer-constructed durations.
func decToNanos(num string) (int64, bool) {
	neg := false
	if len(num) > 0 && (num[0] == '-' || num[0] == '+') {
		neg = num[0] == '-'
		num = num[1:]
	}
	intPart, fracPart := num, ""
	if i := strings.IndexByte(num, '.'); i >= 0 {
		intPart, fracPart = num[:i], num[i+1:]
	}
	var iv int64
	for _, r := range intPart {
		if r < '0' || r > '9' {
			return 0, false
		}
		iv = iv*10 + int64(r-'0')
	}
	var fv int64
	digits := 0
	for _, r := range fracPart {
		if r < '0' || r > '9' {
			return 0, false
		}
		if digits < 9 {
			fv = fv*10 + int64(r-'0')
			digits++
		}
	}
	for digits < 9 { // right-pad the fraction to full nanosecond precision
		fv *= 10
		digits++
	}
	nanos := iv*1_000_000_000 + fv
	if neg {
		nanos = -nanos
	}
	return nanos, true
}

// addTime accumulates an exact nanosecond amount into d's time part, carrying
// whole days into the Days component (Neo4j keeps |time| < one day).
func addTime(d *DurationValue, ns int64) {
	// The time part is kept whole in the (seconds, nanos) field and never carried into days: Neo4j's DurationValue
	// stores a raw seconds total that may exceed a day, so e.g. 'PT50H' stays 50 hours rather than becoming P2DT2H.
	d.Seconds += ns / 1_000_000_000
	d.Nanos += ns % 1_000_000_000
	d.normalize()
}

// durationParser is the stateful scanner for an ISO 8601 duration (P[nY][nM]...[T[nH][nM][nS]]). It accumulates each component's exact
// nanosecond amount and folds fractional date components into a running month count, so parseDuration can drive it as a thin character loop.
type durationParser struct {
	src     string // original input, for error messages
	d       DurationValue
	sign    int64
	num     strings.Builder
	inTime  bool
	datePos int // pre-T component position (Y, M, D) for '-'-separated form
	timePos int // post-T component position (H, M, S) for ':'-separated form

	pendingMonthsNanos int64 // fractional month count across date components, in ns-of-a-month (1e9 = one whole month)
}

// flushMonthFraction folds any accumulated fractional months into d.Months; the leftover fraction of a month becomes time at the average
// month length.
func (p *durationParser) flushMonthFraction() {
	if p.pendingMonthsNanos == 0 {
		return
	}
	p.d.Months += p.pendingMonthsNanos / 1_000_000_000
	rem := p.pendingMonthsNanos % 1_000_000_000
	if rem != 0 { // a fraction of a month becomes time at the average month length; whole days join D.
		addCalendarTime(&p.d, rem*avgSecsPerMonth)
	}
	p.pendingMonthsNanos = 0
}

// flush applies the accumulated number (in p.num) to the field named by unit, carrying its fraction into finer units exactly. A zero unit
// signals a dangling number at 'T' and is an error.
func (p *durationParser) flush(unit byte) error {
	if p.num.Len() == 0 {
		return nil
	}
	text := p.num.String()
	p.num.Reset()
	if unit == 'H' || unit == 'S' || unit == 'M' && p.inTime {
		whole, fractionalNanos, ok := parseDurationDecimalParts(text, p.sign)
		if !ok {
			return fmt.Errorf("cypher: invalid duration %q", p.src)
		}
		secondsPerUnit := int64(1)
		switch unit {
		case 'H':
			secondsPerUnit = 3600
		case 'M':
			secondsPerUnit = 60
		}
		wholeSeconds, ok := multiplyDurationInt64(whole, secondsPerUnit)
		if !ok {
			return fmt.Errorf("cypher: duration %q is outside the supported range", p.src)
		}
		fractionProduct := fractionalNanos * secondsPerUnit // strictly less than 3.6e12
		fractionSeconds := fractionProduct / 1_000_000_000
		fractionRemainder := fractionProduct % 1_000_000_000
		if !addDurationInt64(&wholeSeconds, fractionSeconds) || !addDurationInt64(&p.d.Seconds, wholeSeconds) {
			return fmt.Errorf("cypher: duration %q is outside the supported range", p.src)
		}
		p.d.Nanos += fractionRemainder
		if !addDurationInt64(&p.d.Seconds, p.d.Nanos/1_000_000_000) {
			return fmt.Errorf("cypher: duration %q is outside the supported range", p.src)
		}
		p.d.Nanos %= 1_000_000_000
		return nil
	}
	nanos, ok := decToNanos(text) // exact nanosecond amount (sign included), for this component's unit
	if !ok {
		return fmt.Errorf("cypher: invalid duration %q", p.src)
	}
	nanos, ok = multiplyDurationInt64(nanos, p.sign)
	if !ok {
		return fmt.Errorf("cypher: duration %q is outside the supported range", p.src)
	}
	iu := nanos / 1_000_000_000
	fracNanos := nanos - iu*1_000_000_000 // fractional part of this component, in nanoseconds (signed)
	switch unit {
	case 'Y': // year = 12 months; whole years and their fraction fold into the month count.
		p.pendingMonthsNanos += iu*12*1_000_000_000 + fracNanos*12
	case 'M': // calendar month (date part) or time minute.
		if p.inTime {
			addTime(&p.d, nanos*60)
		} else {
			p.pendingMonthsNanos += iu*1_000_000_000 + fracNanos
		}
	case 'D': // day: whole days stay in the field; a fractional day (always < one day) joins the time part.
		p.d.Days += iu
		addCalendarTime(&p.d, fracNanos*secsPerDay)
	case 'W': // week = 7 days; a fractional week's whole-day portion is carried into D (P2.5W -> P17DT12H).
		p.d.Days += 7 * iu
		addCalendarTime(&p.d, fracNanos*secsPerWeek)
	case 'H':
		addTime(&p.d, nanos*3600)
	case 'S':
		addTime(&p.d, nanos)
	default: // includes the flush(0) at 'T' with a dangling number
		return fmt.Errorf("cypher: invalid duration %q", p.src)
	}
	return nil
}

// parseDurationDecimalParts reads an ISO component without converting its
// whole-unit portion to nanoseconds. That distinction lets hour/second
// components represent the full int64 seconds range rather than overflowing
// at approximately 292 years during an intermediate multiplication.
func parseDurationDecimalParts(text string, overallSign int64) (whole, fractionalNanos int64, ok bool) {
	componentNegative := false
	if strings.HasPrefix(text, "-") || strings.HasPrefix(text, "+") {
		componentNegative = text[0] == '-'
		text = text[1:]
	}
	integerPart, fractionPart, hasFraction := strings.Cut(text, ".")
	if integerPart == "" {
		integerPart = "0"
	}
	negative := componentNegative != (overallSign < 0)
	if negative {
		integerPart = "-" + integerPart
	}
	whole, err := strconv.ParseInt(integerPart, 10, 64)
	if err != nil {
		return 0, 0, false
	}
	if hasFraction {
		var digits int
		for _, char := range fractionPart {
			if char < '0' || char > '9' {
				return 0, 0, false
			}
			if digits < 9 {
				fractionalNanos = fractionalNanos*10 + int64(char-'0')
				digits++
			}
		}
		for digits < 9 {
			fractionalNanos *= 10
			digits++
		}
	}
	if negative {
		fractionalNanos = -fractionalNanos
	}
	return whole, fractionalNanos, true
}

func multiplyDurationInt64(value, multiplier int64) (int64, bool) {
	maxInt64 := int64(^uint64(0) >> 1)
	minInt64 := -maxInt64 - 1
	switch {
	case value == 0 || multiplier == 0:
		return 0, true
	case value > 0 && multiplier > 0 && value > maxInt64/multiplier:
		return 0, false
	case value > 0 && multiplier < 0 && multiplier < minInt64/value:
		return 0, false
	case value < 0 && multiplier > 0 && value < minInt64/multiplier:
		return 0, false
	case value < 0 && multiplier < 0 && value < maxInt64/multiplier:
		return 0, false
	}
	return value * multiplier, true
}

func addDurationInt64(value *int64, addend int64) bool {
	maxInt64 := int64(^uint64(0) >> 1)
	minInt64 := -maxInt64 - 1
	if addend > 0 && *value > maxInt64-addend || addend < 0 && *value < minInt64-addend {
		return false
	}
	*value += addend
	return true
}

func parseDuration(s string) (DurationValue, error) {
	// ISO 8601 duration: P[nY][nM]...[T[nH][nM][nS]]. Components may carry a fraction or be '-'-separated
	// ('P2012-02-02T14:37:21.545'). Fractional values are carried into finer units exactly, matching Neo4j's
	// DurationValue.parse: fractional years/months first fold into a running month count (so P0.5Y is 6 months),
	// the leftover fraction of a month becomes time via the average month length, and whole days/weeks stay in the
	// day field while their fractions join the time part. The time part itself is never carried into days.
	// Neo4j accepts a sign before the complete ISO duration as well as signs
	// on individual components (for example -P2DT0.5S). Apply that outer sign
	// during component parsing so the negative int64 endpoint need not first be
	// represented as an overflowing positive magnitude.
	sign := int64(1)
	if len(s) > 0 && (s[0] == '-' || s[0] == '+') {
		if s[0] == '-' {
			sign = -1
		}
		s = s[1:]
	}
	if len(s) == 0 || s[0] != 'P' {
		return DurationValue{}, fmt.Errorf("cypher: invalid duration %q", s)
	}
	p := &durationParser{src: s, d: DurationValue{}, sign: sign}
	body := s[1:]
	for i := 0; i < len(body); i++ {
		ch := body[i]
		switch {
		case ch >= '0' && ch <= '9' || ch == '.' || ch == '+':
			p.num.WriteByte(ch)
		case ch == '-':
			if !p.inTime && p.num.Len() > 0 { // separator, not a sign
				u := byte('D')
				switch p.datePos {
				case 0:
					u = 'Y'
				case 1:
					u = 'M'
				}
				p.datePos++
				if err := p.flush(u); err != nil {
					return DurationValue{}, err
				}
			} else { // sign of a negative component
				p.num.WriteByte(ch)
			}
		case ch == 'T':
			p.flushMonthFraction()
			if !p.inTime && p.num.Len() > 0 { // trailing date component before T
				u := byte('D')
				switch p.datePos {
				case 0:
					u = 'Y'
				case 1:
					u = 'M'
				}
				p.datePos++
				if err := p.flush(u); err != nil {
					return DurationValue{}, err
				}
			} else if err := p.flush(0); err != nil {
				return DurationValue{}, err
			}
			p.inTime = true
			p.timePos = 0
		case ch == ':': // time separator with implicit H/M/S positions
			if p.inTime && p.num.Len() > 0 {
				u := byte('S')
				switch p.timePos {
				case 0:
					u = 'H'
				case 1:
					u = 'M'
				}
				p.timePos++
				if err := p.flush(u); err != nil {
					return DurationValue{}, err
				}
			} else if err := p.flush(ch); err != nil {
				return DurationValue{}, err
			}
		default:
			if err := p.flush(ch); err != nil {
				return DurationValue{}, err
			}
		}
	}
	p.flushMonthFraction() // date-only duration: fold any pending fractional months at the end.
	if p.num.Len() > 0 {   // trailing component without an explicit unit
		u := byte(0)
		switch {
		case !p.inTime:
			switch p.datePos {
			case 0:
				u = 'Y'
			case 1:
				u = 'M'
			default:
				u = 'D'
			}
		case p.timePos == 0:
			u = 'H'
		case p.timePos == 1:
			u = 'M'
		default:
			u = 'S'
		}
		if err := p.flush(u); err != nil {
			return DurationValue{}, err
		}
		p.flushMonthFraction()
		p.d.normalize()
		return p.d, nil
	}
	p.d.normalize()
	return p.d, nil
}
