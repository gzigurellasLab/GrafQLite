package cypher

import (
	_ "embed"
	"slices"
	"strings"
	"sync"
	"time"
)

// zoneDisplayNameTable has one line for each group of zones with common names:
//
//	short|short in summer|short generic|long|long in summer|long generic|zones
//
// An empty short name stands for the offset, such as GMT+03:00. Without the
// other short names, the first one counts. An empty long name has the name of
// the city, such as Rome Time. The city follows from the ID, or the table has
// it, as in Asia/Saigon=Ho_Chi_Minh_City.
//
//go:embed zone_display_names.txt
var zoneDisplayNameTable string

// zoneDisplayNames are the names of a zone for people, such as CET or Central
// European Time.
type zoneDisplayNames struct {
	short, summerShort, genericShort string
	long, summerLong, genericLong    string
}

type zoneDisplayNamesOf struct {
	id string
	zoneDisplayNames
}

// zoneDisplayNameList is sorted by the ID of the zone.
var zoneDisplayNameList = sync.OnceValue(func() []zoneDisplayNamesOf {
	var list []zoneDisplayNamesOf
	for line := range strings.Lines(zoneDisplayNameTable) {
		column := strings.Split(strings.TrimSpace(line), "|")
		names := zoneDisplayNames{column[0], column[1], column[2], column[3], column[4], column[5]}
		for _, zone := range strings.Fields(column[6]) {
			id, city, _ := strings.Cut(zone, "=")
			entry := zoneDisplayNamesOf{id, names}
			ownCity := city != ""
			if !ownCity {
				city = id[strings.LastIndexByte(id, '/')+1:]
			}
			city = strings.ReplaceAll(city, "_", " ")
			if ownCity || names.genericLong == "" {
				entry.genericLong = city + " Time"
			}
			if names.summerLong == "" {
				entry.summerLong = city + " Daylight Time"
			}
			list = append(list, entry)
		}
	}
	slices.SortFunc(list, func(a, b zoneDisplayNamesOf) int { return strings.Compare(a.id, b.id) })
	return list
})

// displayNamesOfZone returns the names of the zone with an ID.
func displayNamesOfZone(id string) (zoneDisplayNames, bool) {
	list := zoneDisplayNameList()
	index, found := slices.BinarySearchFunc(list, id, func(entry zoneDisplayNamesOf, id string) int { return strings.Compare(entry.id, id) })
	if !found {
		return zoneDisplayNames{}, false
	}
	return list[index].zoneDisplayNames, true
}

// formatTemporalZoneName writes the name of the zone for the letters z and v.
// An offset has no name.
func formatTemporalZoneName(value time.Time, field byte, width int) string {
	id := formatTemporalZoneID(value)
	names, found := displayNamesOfZone(strings.TrimPrefix(id, "Etc/"))
	summer := field == 'z' && isSummerTime(value, id)
	switch {
	case !found && strings.HasPrefix(id, "Etc/"):
		return formatOffsetField('O', 4, presentOffset(value.Location(), false))
	case !found:
		return id
	case field == 'v' && width == 4:
		return names.genericLong
	case width == 4 && summer:
		return names.summerLong
	case width == 4:
		return names.long
	case field == 'v' && names.genericShort != "":
		return names.genericShort
	case names.short == "":
		return formatOffsetField('O', 4, presentOffset(value.Location(), summer))
	case summer && names.summerShort != "":
		return names.summerShort
	}
	return names.short
}

// presentOffset returns the offset that a zone has now. Neo4j writes it for
// zones without a short name, also with a date at which the zone had another one.
func presentOffset(zone *time.Location, summer bool) int {
	_, january := time.Date(2026, 1, 15, 12, 0, 0, 0, zone).Zone()
	_, july := time.Date(2026, 7, 15, 12, 0, 0, 0, zone).Zone()
	switch {
	case !summer:
		return min(january, july)
	case january != july:
		return max(january, july)
	}
	return january + 3600
}

// isSummerTime reports whether the clocks of a zone are ahead at an instant.
// For Ireland and Morocco the database of zones says it the other way round:
// their standard time is the one of the summer.
func isSummerTime(value time.Time, id string) bool {
	switch id {
	case "Europe/Dublin", "Eire", "Africa/Casablanca", "Africa/El_Aaiun":
		_, offset := value.Zone()
		return offset >= 3600
	}
	return value.IsDST()
}
