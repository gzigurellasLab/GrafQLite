package cypher

import (
	"testing"
	"time"
)

func TestStoredTemporalValuesKeepTheirInstant(t *testing.T) {
	zone := func(name string) *time.Location {
		location, err := time.LoadLocation(name)
		if err != nil {
			t.Fatal(err)
		}
		return location
	}
	for _, at := range []time.Time{
		time.Unix(1603585800, 0).In(zone("Europe/Rome")), // 02:30 in summer time
		time.Unix(1603589400, 5).In(zone("Europe/Rome")), // 02:30 an hour later
		time.Date(1850, 1, 1, 0, 0, 0, 0, zone("Europe/Rome")),
		time.Date(-44, 3, 15, 12, 0, 0, 0, zone("Europe/Rome")),
		time.Date(12020, 3, 15, 12, 0, 0, 1, time.UTC),
		time.Date(2020, 1, 1, 0, 0, 0, 0, time.FixedZone("UTC", 0)),
		time.Date(2020, 1, 1, 0, 0, 0, 0, time.FixedZone("UTC+01:00", 3600)),
		time.Date(2020, 1, 1, 0, 0, 0, 0, time.FixedZone("", -5*3600-1800)),
		// Written by earlier versions, which accepted these names.
		time.Date(2020, 1, 1, 0, 0, 0, 0, zone("EST")),
		time.Date(2020, 1, 1, 0, 0, 0, 0, time.FixedZone("Local", 7200)),
	} {
		stored := DateTimeValue{t: at}
		value, err := RehydrateTemporal(stored.TemporalString())
		if err != nil {
			t.Errorf("%s: %v", stored, err)
			continue
		}
		read, ok := value.(DateTimeValue)
		if !ok || !read.t.Equal(at) || read.String() != stored.String() {
			t.Errorf("%s: read as %T %v", stored, value, value)
		}
	}
	for _, stored := range []interface{ TemporalString() string }{
		dateValue(time.Date(-999_999_999, 1, 1, 0, 0, 0, 0, time.UTC)),
		dateValue(time.Date(999_999_999, 12, 31, 0, 0, 0, 0, time.UTC)),
		localDateTimeValue(time.Date(-1, 12, 31, 23, 59, 59, 999_999_999, time.UTC)),
		localTimeValue(time.Date(0, 1, 1, 1, 2, 3, 4, time.UTC)),
		TimeValue{t: time.Date(0, 1, 1, 1, 2, 3, 0, time.FixedZone("", 2996))},
	} {
		value, err := RehydrateTemporal(stored.TemporalString())
		if err != nil || value.(interface{ TemporalString() string }).TemporalString() != stored.TemporalString() {
			t.Errorf("%T %s: read as %T %v, %v", stored, stored.TemporalString(), value, value, err)
		}
	}
}
