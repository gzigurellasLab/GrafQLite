package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results are those of Neo4j 2026.11.
func TestFormatsNamesOfZones(t *testing.T) {
	for _, test := range []struct {
		value string
		want  [4]string
	}{
		{"2020-07-15T12:00[Europe/Rome]", [4]string{"CEST", "Central European Summer Time", "CET", "Central European Time"}},
		{"2020-01-15T12:00[Europe/London]", [4]string{"GMT", "Greenwich Mean Time", "GMT", "London Time"}},
		{"2020-07-15T12:00[Europe/London]", [4]string{"BST", "British Summer Time", "GMT", "London Time"}},
		{"2020-07-15T12:00[Europe/Dublin]", [4]string{"IST", "Irish Standard Time", "GMT", "Dublin Time"}},
		{"2020-07-15T12:00[America/New_York]", [4]string{"EDT", "Eastern Daylight Time", "ET", "Eastern Time"}},
		{"2020-07-15T12:00[America/Phoenix]", [4]string{"MST", "Mountain Standard Time", "MT", "Mountain Time"}},
		{"2020-01-15T12:00[Australia/Sydney]", [4]string{"AEDT", "Australian Eastern Daylight Time", "AET", "Australian Eastern Time"}},
		{"2020-07-15T12:00[Asia/Kolkata]", [4]string{"IST", "India Standard Time", "IST", "Kolkata Time"}},
		{"2020-07-15T12:00[America/Sao_Paulo]", [4]string{"GMT-03:00", "Brasilia Standard Time", "GMT-03:00", "Brasilia Time"}},
		{"1995-01-15T12:00[America/Sao_Paulo]", [4]string{"GMT-02:00", "Brasilia Summer Time", "GMT-03:00", "Brasilia Time"}},
		{"1970-01-15T12:00[Europe/Istanbul]", [4]string{"GMT+03:00", "Istanbul Standard Time", "GMT+03:00", "Istanbul Time"}},
		{"1975-07-15T12:00[Europe/Istanbul]", [4]string{"GMT+04:00", "Istanbul Daylight Time", "GMT+03:00", "Istanbul Time"}},
		{"1500-01-15T12:00[Europe/Rome]", [4]string{"CET", "Central European Standard Time", "CET", "Central European Time"}},
		{"2020-07-15T12:00[Africa/Casablanca]", [4]string{"WEST", "Western European Summer Time", "WET", "Western European Time"}},
		{"2020-07-15T12:00[Asia/Saigon]", [4]string{"GMT+07:00", "Indochina Time", "GMT+07:00", "Ho Chi Minh City Time"}},
		{"2020-07-15T12:00[Pacific/Kiritimati]", [4]string{"GMT+14:00", "Line Islands Time", "GMT+14:00", "Kiritimati Time"}},
		{"2020-07-15T12:00[UTC]", [4]string{"UTC", "Coordinated Universal Time", "UTC", "Coordinated Universal Time"}},
		{"2020-07-15T12:00[Etc/UTC]", [4]string{"UTC", "Coordinated Universal Time", "UTC", "Coordinated Universal Time"}},
		{"2020-07-15T12:00[GMT]", [4]string{"GMT", "Greenwich Mean Time", "GMT", "Greenwich Mean Time"}},
		{"2020-07-15T12:00[Etc/GMT+5]", [4]string{"GMT-05:00", "GMT-05:00", "GMT-05:00", "GMT-05:00"}},
	} {
		for index, pattern := range []string{"z", "zzzz", "v", "vvvv"} {
			call := "format(datetime('" + test.value + "'), '" + pattern + "')"
			result, err := Exec(graph.New(), mustParse(t, "CYPHER 25 RETURN "+call))
			if err != nil {
				t.Errorf("%s: %v", call, err)
			} else if result.Rows[0][0] != test.want[index] {
				t.Errorf("%s = %v, want %s", call, result.Rows[0][0], test.want[index])
			}
		}
	}
}

// Every name of the table is one that a zone of this program can have.
func TestZoneDisplayNamesHaveKnownZones(t *testing.T) {
	for _, zone := range zoneDisplayNameList() {
		_, known := zoneByID(zone.id)
		if _, etc := zoneByID("Etc/" + zone.id); !known && !etc {
			t.Errorf("unknown zone %s", zone.id)
		}
	}
	for _, id := range mainZones {
		if _, known := displayNamesOfZone(id); !known {
			t.Errorf("no names for the zone %s", id)
		}
	}
}
