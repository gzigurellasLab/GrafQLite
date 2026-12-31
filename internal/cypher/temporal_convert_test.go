package cypher

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestTemporalConversionKeepsLocalValues(t *testing.T) {
	const (
		zoned = "datetime('2020-01-01T00:30:01.5+02:00')"
		named = "datetime('2020-07-01T23:30[America/New_York]')"
		local = "localdatetime('2020-01-01T10:00')"
	)
	for expression, want := range map[string]string{
		"date(" + zoned + ")":                      "2020-01-01T00:00:00Z",
		"date(" + named + ")":                      "2020-07-01T00:00:00Z",
		"date(" + local + ")":                      "2020-01-01T00:00:00Z",
		"localdatetime(" + zoned + ")":             "2020-01-01T00:30:01.5Z",
		"localdatetime(" + named + ")":             "2020-07-01T23:30:00Z",
		"localdatetime({datetime: " + zoned + "})": "2020-01-01T00:30:01.5Z",
		"localdatetime({date: " + named + "})":     "2020-07-01T00:00:00Z",
		"datetime(" + local + ")":                  "2020-01-01T10:00:00Z",
	} {
		result, err := Exec(graph.New(), mustParse(t, "RETURN "+expression))
		if err != nil {
			t.Errorf("%s: %v", expression, err)
			continue
		}
		// The time inside the value goes to the drivers.
		value := temporalTime(result.RawRows[0][0])
		if value == nil || value.Format("2006-01-02T15:04:05.999999999Z07:00") != want || value.Location().String() != "UTC" {
			t.Errorf("%s: %v, want %s", expression, value, want)
		}
	}
	for expression, want := range map[string]string{
		"localtime(" + zoned + ")":                                              "00:30:01.5",
		"localtime(time('10:00+02:00'))":                                        "10:00:00",
		"localtime({time: time('10:00+02:00')})":                                "10:00:00",
		"time(" + zoned + ")":                                                   "00:30:01.5+02:00",
		"time(localtime('10:00'))":                                              "10:00:00Z",
		"localtime(" + zoned + ") = localtime('00:30:01.5')":                    "true",
		"localdatetime(" + zoned + ") = localdatetime('2020-01-01T00:30:01.5')": "true",
		"localdatetime(" + zoned + ") < localdatetime('2020-01-01T00:30')":      "false",
		"date(" + zoned + ") = date('2020-01-01')":                              "true",
	} {
		result, err := Exec(graph.New(), mustParse(t, "RETURN "+expression))
		if err != nil {
			t.Errorf("%s: %v", expression, err)
		} else if got := fmt.Sprint(result.RawRows[0][0]); got != want {
			t.Errorf("%s: got %s, want %s", expression, got, want)
		}
	}
}

func TestTemporalConversionWithoutTheNeededPart(t *testing.T) {
	for expression, message := range map[string]string{
		"date(time('10:00Z'))":              "Cannot get the date of: ",
		"date(localtime('10:00'))":          "Cannot get the date of: ",
		"datetime(time('10:00Z'))":          "Cannot select datetime from: ",
		"localdatetime(localtime('10:00'))": "Cannot get the date of: ",
		"datetime(date('2020-01-01'))":      "Cannot select datetime from: ",
		"localdatetime(date('2020-01-01'))": "Cannot get the time of: ",
		"time(date('2020-01-01'))":          "Cannot get the time of: ",
		"localtime(date('2020-01-01'))":     "Cannot get the time of: ",
	} {
		_, err := Exec(graph.New(), mustParse(t, "RETURN "+expression))
		var wrongType *TypeError
		if !errors.As(err, &wrongType) || !strings.Contains(err.Error(), message) {
			t.Errorf("%s: %v", expression, err)
		}
	}
	for _, function := range []string{"date", "datetime", "localdatetime", "time", "localtime"} {
		for _, argument := range []string{"1", "1.5", "true", "[1]", "duration('P1D')", "point({x: 1, y: 2})"} {
			_, err := Exec(graph.New(), mustParse(t, "RETURN "+function+"("+argument+")"))
			var call *CallError
			if !errors.As(err, &call) {
				t.Errorf("%s(%s): %v", function, argument, err)
			}
		}
	}
}
