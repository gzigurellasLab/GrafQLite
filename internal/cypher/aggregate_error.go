package cypher

import "strings"

// nameInErrors is how the errors of an aggregate spell its name.
func nameInErrors(function string) string {
	switch function {
	case "percentilecont":
		return "PERCENTILE_CONT"
	case "percentiledisc":
		return "PERCENTILE_DISC"
	case "stdev_samp", "stddev_samp":
		return "STDEV"
	case "stdev_pop", "stddev_pop":
		return "STDEVP"
	}
	return strings.ToUpper(function)
}

// notSummable is the error of a value that an aggregate of numbers does not
// take. afterDuration says that the values before it are durations.
func notSummable(function string, value any, afterDuration bool) error {
	addsDurations := function == "sum" || function == "avg"
	_, isDuration := value.(DurationValue)
	_, isNumber := toFloat(value)
	expected, format := "INTEGER or FLOAT", "%s() can only handle numerical values or null, but received: "+classOf(value)+"%.0s"
	switch {
	case addsDurations && (isDuration || afterDuration && isNumber):
		format = "%s() cannot mix number and duration%.0s"
		if afterDuration {
			expected = "DURATION"
		}
	case addsDurations:
		expected, format = "INTEGER, FLOAT or DURATION", "%s() can only handle numerical values, duration, or null, but received: "+classOf(value)+"%.0s"
	}
	return wrongArgument(value, expected, format).(argumentMistake)(nameInErrors(function))
}
