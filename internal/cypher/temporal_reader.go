package cypher

import (
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// This file reads a text with a pattern such as yyyy-MM-dd, for the functions
// date(text, pattern) and so on. The letters are those of the class
// DateTimeFormatter of Java, which Neo4j uses.
//
//	compileTemporalPattern  pattern -> parts
//	temporalReader          parts + text -> values of the fields
//	temporalFieldValues     values -> date, time, and zone

var errTemporalPattern = errors.New("the pattern is not valid")

// temporalReader has the state of one reading.
type temporalReader struct {
	text   string
	fields temporalFieldValues
}

// temporalPart reads its text at a position and returns the position after it,
// or -1 if the text does not match.
type temporalPart interface {
	read(reader *temporalReader, at int) int
}

type (
	literalPart  string
	optionalPart []temporalPart
	paddedPart   struct {
		width int
		part  temporalPart
	}
	// textPart reads one of the names of a field, such as those of the months.
	textPart struct {
		field temporalField
		names map[string]int64
	}
	// offsetPart reads +hh and so on. The minutes and the seconds can be
	// optional, and a colon can stand before them.
	offsetPart struct {
		zero             string
		colon            bool
		minutes, seconds partPresence
	}
	// localizedOffsetPart reads GMT+2, or GMT+02:00 if it is long.
	localizedOffsetPart struct{ long bool }
	// zonePart reads the ID of a zone, or one of the names.
	zonePart struct {
		names func(text string) (*time.Location, bool)
	}
	// numberPart reads the digits of a field.
	numberPart struct {
		field    temporalField
		min, max int
		sign     signRule
		// followers is the number of digits that the fields directly after
		// this one need.
		followers int
		twoDigits bool // the number is a year of 2000 to 2099
		fraction  bool // the digits are the first ones of nine
	}
)

type partPresence int

const (
	partAbsent partPresence = iota
	partOptional
	partRequired
)

type signRule int

const (
	signMinus     signRule = iota // a minus sign can stand before the number
	signNever                     //
	signOverWidth                 // and a plus sign must, if it has more digits than the pattern
)

func (part literalPart) read(reader *temporalReader, at int) int {
	if !strings.HasPrefix(reader.text[at:], string(part)) {
		return -1
	}
	return at + len(part)
}

func (parts optionalPart) read(reader *temporalReader, at int) int {
	before := maps.Clone(reader.fields.numbers)
	offset, zone := reader.fields.offset, reader.fields.zone
	next := at
	for _, part := range parts {
		if next = part.read(reader, next); next < 0 {
			reader.fields = temporalFieldValues{numbers: before, offset: offset, zone: zone}
			return at
		}
	}
	return next
}

func (part paddedPart) read(reader *temporalReader, at int) int {
	end := at + part.width
	if end > len(reader.text) {
		return -1
	}
	for at < end && reader.text[at] == ' ' {
		at++
	}
	whole := reader.text
	reader.text = whole[:end]
	next := part.part.read(reader, at)
	reader.text = whole
	if next != end {
		return -1
	}
	return next
}

func (part textPart) read(reader *temporalReader, at int) int {
	found := "" // the longest name
	for name := range part.names {
		if len(name) > len(found) && strings.HasPrefix(reader.text[at:], name) {
			found = name
		}
	}
	if found == "" || !reader.fields.set(part.field, part.names[found]) {
		return -1
	}
	return at + len(found)
}

func (part numberPart) read(reader *temporalReader, at int) int {
	text := reader.text
	if at == len(text) {
		return -1
	}
	sign := text[at]
	switch {
	case sign == '+' && part.sign == signOverWidth, sign == '-' && part.sign != signNever:
		at++
	default:
		sign = 0
	}
	digits := 0
	for at+digits < len(text) && digits < part.max+part.followers && isASCIIDigit(text[at+digits]) {
		digits++
	}
	if part.followers > 0 {
		digits = max(part.min, min(digits, part.max+part.followers)-part.followers)
	}
	if digits < part.min || at+digits > len(text) {
		return -1
	}
	number, err := strconv.ParseInt(text[at:at+digits], 10, 64)
	if err != nil {
		return -1
	}
	switch {
	case sign == '-' && number == 0:
		return -1
	case sign == '-':
		number = -number
	case part.sign == signOverWidth && (sign == '+') != (digits > part.min):
		return -1
	}
	if part.twoDigits {
		number += 2000
	}
	if part.fraction {
		for range 9 - digits {
			number *= 10
		}
	}
	if !reader.fields.set(part.field, number) {
		return -1
	}
	return at + digits
}

func (part offsetPart) read(reader *temporalReader, at int) int {
	if part.zero != "" && strings.HasPrefix(reader.text[at:], part.zero) {
		return reader.fields.setOffset(0, at+len(part.zero))
	}
	if offset, next, ok := part.offset(reader.text, at); ok {
		return reader.fields.setOffset(offset, next)
	}
	return -1
}

func (part offsetPart) offset(text string, at int) (offset, next int, ok bool) {
	if at == len(text) || text[at] != '+' && text[at] != '-' {
		return 0, at, false
	}
	hours, next, ok := twoDigits(text, at+1)
	if !ok {
		return 0, at, false
	}
	offset = hours * 3600
	for index, presence := range []partPresence{part.minutes, part.seconds} {
		if presence == partAbsent {
			break
		}
		start, separated := next, true
		if part.colon {
			separated = strings.HasPrefix(text[start:], ":")
			start++
		}
		number, end, found := 0, 0, false
		if separated {
			number, end, found = twoDigits(text, start)
		}
		if !found || number > 59 {
			if presence == partRequired {
				return 0, at, false
			}
			break
		}
		offset += number * []int{60, 1}[index]
		next = end
	}
	if text[at] == '-' {
		offset = -offset
	}
	return offset, next, true
}

func (part localizedOffsetPart) read(reader *temporalReader, at int) int {
	text := reader.text
	if !strings.HasPrefix(text[at:], "GMT") {
		return -1
	}
	at += len("GMT")
	if at == len(text) || text[at] != '+' && text[at] != '-' {
		return reader.fields.setOffset(0, at)
	}
	if part.long {
		return offsetPart{colon: true, minutes: partRequired, seconds: partOptional}.read(reader, at)
	}
	// The hours have one digit or two.
	padded := text
	if at+1 < len(text) && isASCIIDigit(text[at+1]) && (at+2 == len(text) || !isASCIIDigit(text[at+2])) {
		padded = text[:at+1] + "0" + text[at+1:]
	}
	offset, next, ok := offsetPart{colon: true, minutes: partOptional, seconds: partOptional}.offset(padded, at)
	if !ok {
		return -1
	}
	return reader.fields.setOffset(offset, next-(len(padded)-len(text)))
}

func (part zonePart) read(reader *temporalReader, at int) int {
	text := reader.text
	prefix := ""
	for _, name := range []string{"UTC", "GMT", "UT"} {
		if prefix == "" && strings.HasPrefix(text[at:], name) {
			prefix = name
		}
	}
	idOffset := offsetPart{colon: true, minutes: partRequired, seconds: partOptional}
	if offset, next, ok := idOffset.offset(text, at+len(prefix)); ok {
		if offset < -maxOffset || offset > maxOffset {
			return -1
		}
		if prefix == "" {
			return reader.fields.setZone(fixedZone(offset), next)
		}
		return reader.fields.setZone(time.FixedZone(text[at:next], offset), next)
	}
	if prefix != "" {
		zone, err := temporalZone(prefix)
		if err != nil {
			return -1
		}
		return reader.fields.setZone(zone, at+len(prefix))
	}
	// The longest name wins.
	for next := len(text); next > at; next-- {
		if zone, ok := part.names(text[at:next]); ok {
			return reader.fields.setZone(zone, next)
		}
	}
	if strings.HasPrefix(text[at:], "Z") {
		return reader.fields.setZone(time.UTC, at+1)
	}
	return -1
}

func twoDigits(text string, at int) (number, next int, ok bool) {
	if at+2 > len(text) || !isASCIIDigit(text[at]) || !isASCIIDigit(text[at+1]) {
		return 0, at, false
	}
	return int(text[at]-'0')*10 + int(text[at+1]-'0'), at + 2, true
}

// readTemporalPattern reads the whole text.
func readTemporalPattern(text, pattern string) (temporalMoment, error) {
	parts, err := compileTemporalPattern(pattern)
	if err != nil {
		return temporalMoment{}, err
	}
	reader := temporalReader{text: text, fields: temporalFieldValues{numbers: map[temporalField]int64{}}}
	at := 0
	for _, part := range parts {
		if at = part.read(&reader, at); at < 0 {
			return temporalMoment{}, errTemporalPattern
		}
	}
	if at != len(text) {
		return temporalMoment{}, errTemporalPattern
	}
	return reader.fields.resolve()
}

func isASCIIDigit(char byte) bool { return char >= '0' && char <= '9' }

// temporalFromPattern returns the value of a function such as
// date('09/08/2020', 'dd/MM/yyyy').
func temporalFromPattern(function, text, pattern string) (any, error) {
	moment, err := readTemporalPattern(text, pattern)
	if !moment.hasTime { // then the zone does not count
		moment.offset, moment.zone = nil, nil
	}
	needsTime := function == "time" || function == "localtime"
	if err != nil || needsTime && !moment.hasTime || !needsTime && !moment.hasDate {
		return nil, syntaxError(&patternError{text, pattern, temporalTypeNames[function]})
	}
	if needsTime {
		moment.date = time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	wall := moment.date.Add(time.Duration(moment.time))
	switch function {
	case "date":
		return DateValue{t: moment.date}, nil
	case "localdatetime":
		return LocalDateTimeValue{t: wall}, nil
	case "localtime":
		return LocalTimeValue{t: wall}, nil
	}
	zone := moment.zone
	if zone == nil {
		zone = defaultZone(function)
	}
	switch {
	case function == "time" && moment.offset != nil:
		zone = fixedZone(*moment.offset)
	case function == "time" && zone.String() != "": // a name has no offset without a date
		zone = time.UTC
	case moment.offset != nil && moment.zone != nil:
		return DateTimeValue{t: atOffset(wall, fixedZone(*moment.offset)).In(zone)}, nil
	case moment.offset != nil:
		zone = fixedZone(*moment.offset)
	}
	if function == "time" {
		return TimeValue{t: atOffset(wall, zone)}, nil
	}
	return DateTimeValue{t: reinterpretWallClock(wall, zone)}, nil
}

var temporalTypeNames = map[string]string{
	"date": "DATE", "datetime": "ZONED DATETIME", "localdatetime": "LOCAL DATETIME", "time": "ZONED TIME", "localtime": "LOCAL TIME",
}

// patternError says that a text and a pattern do not fit together.
type patternError struct{ text, pattern, wanted string }

func (e *patternError) Error() string {
	return fmt.Sprintf("cypher: Pattern, `%s`, does not match input, `%s`. Verify that the pattern is valid for constructing `%s`.", e.pattern, e.text, e.wanted)
}

func (e *patternError) GQLStatus() *gqlstatus.Status {
	return gqlstatus.New("22007").Because("42I68", e.pattern, e.text, e.wanted)
}
