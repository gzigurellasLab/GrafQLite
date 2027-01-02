package cypher

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	retentionSetting = "db.tx_log.rotation.retention_policy"
	logSizeSetting   = "db.tx_log.rotation.size"
)

var retentionRE = regexp.MustCompile(`(?i)^(?:(true|keep_all|backup(?: \d+[kmg]?){0,2})|(false|keep_none)|(\d+)([kmg]?) (?:(files|size|txs|entries)|(hours|days)(?: (\d+[kmg]?))?))$`)

var retentionSettings = []setting{
	{name: retentionSetting, value: "2 days 2G", dynamic: true, used: true,
		valid:       validValues{"`true` or `keep_all`, `false` or `keep_none`, or `<number><optional unit> <type> <optional space restriction>`, with the units `K`, `M`, and `G`, and the types `files`, `size`, `txs`, `entries`, `hours`, and `days`.", retentionRE.MatchString},
		description: "Which captured changes stay in the file of a database, and which transactions stay in its log for differential backups. Checkpoints remove the others, but never the last transaction."},
	{name: logSizeSetting, value: "256.00MiB", dynamic: true, used: true, valid: aByteSize("128.00KiB", 128<<10),
		description: "The size at which the log for differential backups begins another file. It is also the space that the setting `" + retentionSetting + "` counts as one file."},
}

// ChangeRetention says which captured changes to keep: those within all limits.
type ChangeRetention struct {
	Transactions, Bytes int64
	Age                 time.Duration
}

// CurrentChangeRetention returns what the settings say now.
func CurrentChangeRetention() ChangeRetention {
	keep := ChangeRetention{math.MaxInt64, math.MaxInt64, math.MaxInt64}
	parts := retentionRE.FindStringSubmatch(strings.ToLower(strings.TrimSpace(settingNamed(retentionSetting).current())))
	if parts == nil || parts[1] != "" {
		return keep
	}
	if parts[2] != "" {
		keep.Transactions = 1
		return keep
	}
	amount, unit := parts[3], parts[4]
	switch parts[5] + parts[6] {
	case "files":
		keep.Bytes = saturatingProduct(scaledNumber(amount, unit, 1000), LogFileSize())
	case "size":
		keep.Bytes = scaledNumber(amount, unit, 1024)
	case "hours":
		keep.Age = time.Duration(saturatingProduct(scaledNumber(amount, unit, 1000), int64(time.Hour)))
	case "days":
		keep.Age = time.Duration(saturatingProduct(scaledNumber(amount, unit, 1000), int64(24*time.Hour)))
	default:
		keep.Transactions = scaledNumber(amount, unit, 1000)
	}
	if space := parts[7]; space != "" {
		digits := strings.TrimRight(space, "kmg")
		keep.Bytes = scaledNumber(digits, space[len(digits):], 1024)
	}
	return keep
}

// LogFileSize returns the size at which a log begins another file.
func LogFileSize() int64 {
	size, _ := parseConfigByteSize(settingNamed(logSizeSetting).current())
	return int64(min(size, math.MaxInt32<<20))
}

// scaledNumber reads digits with a unit. A number that is too large becomes the
// largest one.
func scaledNumber(digits, unit string, kilo int64) int64 {
	number, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return math.MaxInt64
	}
	for range strings.Index("kmg", unit) + min(len(unit), 1) {
		number = saturatingProduct(number, kilo)
	}
	return number
}

// saturatingProduct multiplies numbers that are not negative.
func saturatingProduct(a, b int64) int64 {
	if b != 0 && a > math.MaxInt64/b {
		return math.MaxInt64
	}
	return a * b
}
