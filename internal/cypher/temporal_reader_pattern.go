package cypher

import (
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	gointl "github.com/agentable/go-intl"
)

// temporalPartList collects the parts of a pattern or of an optional section.
type temporalPartList struct {
	parts []temporalPart
	// adjacent is the index of the number that the digits which follow it
	// directly belong to, or -1.
	adjacent int
	padding  int
}

// add adds a part that is not a number.
func (list *temporalPartList) add(part temporalPart) {
	if list.padding > 0 {
		part = paddedPart{width: list.padding, part: part}
		list.padding = 0
	}
	list.parts = append(list.parts, part)
	list.adjacent = -1
}

// addNumber adds a number. A number directly after another one takes its
// digits from the end of the common digits, if it has a fixed width.
func (list *temporalPartList) addNumber(part numberPart) {
	before, padded := list.adjacent, list.padding > 0
	list.add(part)
	switch {
	case padded:
	case before >= 0 && part.min == part.max && part.sign == signNever:
		first := list.parts[before].(numberPart)
		first.followers += part.max
		list.parts[before] = first
		list.adjacent = before
	default:
		list.adjacent = len(list.parts) - 1
	}
}

func compileTemporalPattern(pattern string) ([]temporalPart, error) {
	stack := []*temporalPartList{{adjacent: -1}}
	closeSection := func() {
		section := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if len(section.parts) > 0 {
			stack[len(stack)-1].add(optionalPart(section.parts))
		}
	}
	for index := 0; index < len(pattern); {
		list := stack[len(stack)-1]
		char := pattern[index]
		switch {
		case char == '\'':
			literal, next, closed := quotedText(pattern, index)
			if !closed {
				return nil, errTemporalPattern
			}
			if literal == "" {
				literal = "'"
			}
			list.add(literalPart(literal))
			index = next
		case char == '[':
			list.adjacent = -1
			stack = append(stack, &temporalPartList{adjacent: -1})
			index++
		case char == ']':
			if len(stack) == 1 {
				return nil, errTemporalPattern
			}
			closeSection()
			index++
		case strings.IndexByte("{}#", char) >= 0:
			return nil, errTemporalPattern
		case !isASCIIAlpha(char):
			list.add(literalPart(pattern[index : index+1]))
			index++
		default:
			end := index + 1
			for end < len(pattern) && pattern[end] == char {
				end++
			}
			if char == 'p' {
				if end == len(pattern) || !isASCIIAlpha(pattern[end]) {
					return nil, errTemporalPattern
				}
				list.padding = end - index
			} else if !list.addField(char, end-index) {
				return nil, errTemporalPattern
			}
			index = end
		}
	}
	for len(stack) > 1 {
		closeSection()
	}
	return stack[0].parts, nil
}

var temporalPatternFields = map[byte]temporalField{
	'y': fieldYearOfEra, 'u': fieldYear, 'Y': fieldWeekYear, 'M': fieldMonth, 'L': fieldMonth, 'Q': fieldQuarter, 'q': fieldQuarter,
	'w': fieldWeekOfYear, 'W': fieldWeekOfMonth, 'F': fieldAlignedWeek, 'D': fieldDayOfYear, 'd': fieldDay, 'g': fieldModifiedJulianDay,
	'E': fieldDayOfWeek, 'e': fieldLocalDayOfWeek, 'c': fieldLocalDayOfWeek, 'G': fieldEra, 'a': fieldHalfDay, 'B': fieldDayPeriod,
	'H': fieldHour, 'k': fieldClockHour, 'K': fieldHourOfHalfDay, 'h': fieldClockHourOfHalfDay, 'm': fieldMinute, 's': fieldSecond,
	'S': fieldNanosecond, 'n': fieldNanosecond, 'A': fieldMillisecondOfDay, 'N': fieldNanosecondOfDay,
}

// addField adds the part of a letter that stands count times. It returns false
// if the letter has no meaning, or not with this width.
func (list *temporalPartList) addField(letter byte, count int) bool {
	field := temporalPatternFields[letter]
	number := numberPart{field: field, min: count, max: 19}
	short := func() bool { // one digit or more, or exactly two
		if count == 2 {
			number.max, number.sign = 2, signNever
		}
		list.addNumber(number)
		return count <= 2
	}
	names := func(all ...map[string]int64) bool { // for 3, 4, and 5 letters
		if count < 3 || count > 5 {
			return false
		}
		list.add(textPart{field: field, names: all[count-3]})
		return true
	}
	switch letter {
	case 'y', 'u', 'Y':
		switch {
		case count == 2:
			number.max, number.sign, number.twoDigits = 2, signNever, true
		case count >= 4:
			number.sign = signOverWidth
		}
		list.addNumber(number)
		return count <= 19
	case 'M', 'L':
		if count <= 2 {
			return short()
		}
		return names(monthShortNames, monthNames, monthLetters)
	case 'Q', 'q':
		if count <= 2 {
			return short()
		}
		return names(quarterShortNames, quarterNames, quarterDigits)
	case 'E':
		count = max(count, 3)
		return names(weekdayShortNames, weekdayNames, weekdayLetters)
	case 'e', 'c':
		if count > 2 {
			field = fieldDayOfWeek
			return names(weekdayShortNames, weekdayNames, weekdayLetters)
		}
		number.max, number.sign = count, signNever
		list.addNumber(number)
		return letter == 'e' || count == 1
	case 'w':
		number.max, number.sign = 2, signNever
		list.addNumber(number)
		return count <= 2
	case 'W':
		number.max, number.sign = 1, signNever
		list.addNumber(number)
		return count == 1
	case 'F':
		list.addNumber(number)
		return count == 1
	case 'D':
		if count > 1 {
			number.max, number.sign = 3, signNever
		}
		list.addNumber(number)
		return count <= 3
	case 'd', 'H', 'k', 'K', 'h', 'm', 's':
		return short()
	case 'g':
		list.addNumber(number)
		return count <= 19
	case 'A', 'n', 'N':
		number.sign = signNever
		list.addNumber(number)
		return count <= 19
	case 'S':
		number.max, number.sign, number.fraction = count, signNever, true
		list.addNumber(number)
		return count <= 9
	case 'G':
		count = max(count, 3)
		return names(eraShortNames, eraNames, eraLetters)
	case 'a':
		list.add(textPart{field: field, names: halfDayNames})
		return count == 1
	case 'B':
		labels, err := dayPeriodNames(count)
		list.add(textPart{field: field, names: labels})
		return err == nil
	case 'V':
		list.add(zonePart{names: zoneByID})
		return count == 2
	case 'z', 'v':
		list.add(zonePart{names: zoneByName(count)})
		return letter == 'z' && count <= 4 || count == 1 || count == 4
	case 'O':
		list.add(localizedOffsetPart{long: count == 4})
		return count == 1 || count == 4
	case 'X', 'x', 'Z':
		if letter == 'Z' && count == 4 {
			list.add(localizedOffsetPart{long: true})
			return true
		}
		list.add(offsetPartOf(letter, count))
		return count <= 5
	}
	return false
}

func offsetPartOf(letter byte, count int) offsetPart {
	if letter == 'Z' {
		if count == 5 {
			return offsetPart{zero: "Z", colon: true, minutes: partRequired, seconds: partOptional}
		}
		return offsetPart{zero: "+0000", minutes: partRequired}
	}
	zero := "Z"
	if letter == 'x' {
		zero = "+00"
		if count > 1 {
			zero = [2]string{"+0000", "+00:00"}[count%2]
		}
	}
	part := offsetPart{zero: zero, colon: count == 3 || count == 5, minutes: partRequired}
	if count == 1 {
		part.minutes = partOptional
	}
	if count > 3 {
		part.seconds = partOptional
	}
	return part
}

func numberedNames(names ...string) map[string]int64 {
	numbers := make(map[string]int64, len(names))
	for index, name := range names {
		numbers[name] = int64(index + 1)
	}
	return numbers
}

// Of names that stand twice, such as the J of January, June, and July, the last
// one counts.
var (
	monthNames        = numberedNames("January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December")
	monthShortNames   = numberedNames("Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec")
	monthLetters      = numberedNames(strings.Split("JFMAMJJASOND", "")...)
	weekdayNames      = numberedNames("Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday")
	weekdayShortNames = numberedNames("Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun")
	weekdayLetters    = numberedNames(strings.Split("MTWTFSS", "")...)
	quarterNames      = numberedNames("1st quarter", "2nd quarter", "3rd quarter", "4th quarter")
	quarterShortNames = numberedNames("Q1", "Q2", "Q3", "Q4")
	quarterDigits     = numberedNames("1", "2", "3", "4")
	eraNames          = map[string]int64{"Before Christ": 0, "Anno Domini": 1}
	eraShortNames     = map[string]int64{"BC": 0, "AD": 1}
	eraLetters        = map[string]int64{"B": 0, "A": 1}
	halfDayNames      = map[string]int64{"AM": 0, "PM": 1}
)

// dayPeriods are the minutes of the day at which the periods start and end.
// Midnight and noon are one minute.
var dayPeriods = [][2]int64{{0, 0}, {0, 12 * 60}, {12 * 60, 12 * 60}, {12 * 60, 18 * 60}, {18 * 60, 21 * 60}, {21 * 60, 24 * 60}}

// dayPeriodNames returns the names of the dayPeriods.
func dayPeriodNames(width int) (map[string]int64, error) {
	names := map[string]int64{}
	for period, hour := range []int{0, 1, 12, 13, 18, 21} {
		name, err := formatFlexibleDayPeriod(time.Date(2000, 1, 1, hour, 0, 0, 0, time.UTC), width)
		if err != nil {
			return nil, err
		}
		names[name] = int64(period)
	}
	return names, nil
}

// zoneByName returns a function that finds a zone by its ID or by a name that
// format() writes for the letters z and v, such as CEST or Pacific Time.
func zoneByName(count int) func(string) (*time.Location, bool) {
	ids := zoneShortNames
	if count == 4 {
		ids = zoneLongNames
	}
	return func(text string) (*time.Location, bool) {
		id, ok := ids()[text]
		if !ok {
			return zoneByID(text)
		}
		zone, err := time.LoadLocation(id)
		return zone, err == nil
	}
}

func zoneByID(text string) (*time.Location, bool) {
	if zoneNames[strings.ToLower(text)] != text {
		return nil, false
	}
	zone, err := loadTemporalPatternLocation(text)
	return zone, err == nil
}

var (
	zoneShortNames = sync.OnceValue(func() map[string]string {
		return zoneIDsByName(3, map[string]string{"BST": "Africa/Abidjan", "IST": "Africa/Abidjan", "EET": "Asia/Famagusta", "EEST": "Asia/Famagusta", "MSK": "Europe/Kirov"})
	})
	zoneLongNames = sync.OnceValue(func() map[string]string {
		return zoneIDsByName(4, map[string]string{
			"British Summer Time": "Africa/Abidjan", "Irish Standard Time": "Africa/Abidjan", "Coordinated Universal Time": "Etc/UTC",
		})
	})
)

// mainZones are the zones that Neo4j takes for a name that several zones have.
var mainZones = strings.Fields(`Africa/Abidjan Africa/Johannesburg Africa/Lagos Africa/Maputo Africa/Nairobi America/Chicago
	America/Denver America/Halifax America/Juneau America/Los_Angeles America/New_York America/Sao_Paulo America/St_Johns
	Asia/Dubai Asia/Jerusalem Asia/Kolkata Asia/Seoul Asia/Shanghai Asia/Singapore Asia/Tokyo Australia/Sydney
	Europe/Bucharest Europe/Moscow Europe/Paris Pacific/Auckland Pacific/Honolulu`)

// zoneIDsByName adds to ids the names of all zones in winter and in summer. The
// width is 3 for short names and 4 for long ones.
func zoneIDsByName(width int, ids map[string]string) map[string]string {
	zones := gointl.SupportedTimeZones()
	sort.Strings(zones)
	for _, id := range append(slices.Clone(mainZones), zones...) {
		zone, err := time.LoadLocation(id)
		if err != nil {
			continue
		}
		for _, letter := range []byte("zv") {
			for _, month := range []time.Month{time.January, time.July} {
				name := formatTemporalZoneName(time.Date(2020, month, 15, 12, 0, 0, 0, zone), letter, max(1, width/4*4))
				if _, found := ids[name]; !found && name[0] != '+' && name[0] != '-' {
					ids[name] = id
				}
			}
		}
	}
	return ids
}
