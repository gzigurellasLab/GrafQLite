// cypher25_temporal_parity compares newer temporal-pattern behavior with Neo4j
// while GrafQLite is backed by a standalone single-file database.
package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

type result struct {
	values [][]any
	code   string
	status string
	detail string
}

type temporalCase struct {
	name  string
	query string
}

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	tmp, err := os.MkdirTemp("", "gqlite-cypher25-temporal-")
	check("create temp dir: %v", err)
	defer os.RemoveAll(tmp)
	database, err := db.OpenSingleFile(filepath.Join(tmp, "temporal.gqlite"))
	check("open single-file DB: %v", err)
	defer database.Close()

	const password = "password"
	server := boltserver.NewServerWithAuth(database, "GrafQLite 1.0", "neo4j", password)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	check("listen: %v", err)
	defer listener.Close()
	go func() { _ = server.Serve(listener) }()

	neoDriver, err := neo4j.NewDriverWithContext(env("NEO4J_URI", "bolt://127.0.0.1:17688"), neo4j.BasicAuth("neo4j", password, ""))
	check("connect Neo4j: %v", err)
	defer neoDriver.Close(ctx)
	gqlDriver, err := neo4j.NewDriverWithContext("bolt://"+listener.Addr().String(), neo4j.BasicAuth("neo4j", password, ""))
	check("connect GrafQLite: %v", err)
	defer gqlDriver.Close(ctx)

	cases := []temporalCase{
		{"IS :: type aliases in extended simple CASE", `CYPHER 25 RETURN CASE 42 WHEN IS :: INTEGER THEN "typed-alias" ELSE "other" END, CASE "word" WHEN IS NOT :: INTEGER THEN "not-typed-alias" ELSE "integer" END, CASE [1, 2] WHEN IS :: LIST<INTEGER NOT NULL> THEN "typed-list" ELSE "other" END`},
		{"extended simple CASE comparators", `CYPHER 25 RETURN CASE 25 WHEN <= 13 THEN "child" WHEN < 30 THEN "young" ELSE "adult" END, CASE null WHEN IS NULL, IS NOT TYPED INTEGER | FLOAT THEN "unknown" ELSE "known" END, CASE 2 WHEN = 0, = 1, = 2 THEN "small" ELSE "large" END, CASE "alphabet" WHEN STARTS WITH "alpha" THEN "prefix" WHEN ENDS WITH "bet" THEN "suffix" ELSE "other" END, CASE "abc" WHEN =~ "a.*" THEN "regex" ELSE "other" END, CASE 42 WHEN IS TYPED INTEGER THEN "typed" ELSE "other" END, CASE null WHEN IS LABELED Person THEN "labeled" ELSE "not-labeled" END, CASE 42 WHEN IS :: INTEGER THEN "typed-alias" ELSE "other" END, CASE "word" WHEN IS NOT :: INTEGER THEN "not-typed-alias" ELSE "integer" END, CASE [1, 2] WHEN IS :: LIST<INTEGER NOT NULL> THEN "typed-list" ELSE "other" END`},
		{"normalization predicates in extended simple CASE", `CYPHER 25 RETURN CASE "é" WHEN IS NORMALIZED THEN "nfc" WHEN IS NFD NORMALIZED THEN "nfd" ELSE "other" END, CASE "é" WHEN IS NOT NORMALIZED THEN "decomposed" ELSE "other" END, CASE "é" WHEN IS NFD NORMALIZED THEN "nfd" WHEN IS NFC NORMALIZED THEN "nfc" END`},
		{"allReduce with null list", `CYPHER 25 RETURN allReduce(acc = 0, x IN null | acc + x, true)`},
		{"allReduce null initial accumulator adopts reducer type", `CYPHER 25 RETURN allReduce(acc = null, x IN [1, 2] | x, acc > 0)`},
		{"allReduce map accumulator compares adjacent values", `CYPHER 25 RETURN allReduce(span = {}, value IN [2, 3, 4] | {previous: span.current, current: value}, span.previous IS NULL OR span.previous < span.current), allReduce(span = {}, value IN [2, 1] | {previous: span.current, current: value}, span.previous IS NULL OR span.previous < span.current)`},
		{"allReduce step scope, three-valued logic, list accumulator, and short-circuit", `CYPHER 25 RETURN allReduce(acc = 0, x IN [1, 2] | acc + x, x > 0), allReduce(acc = 0, x IN [1, 2] | acc + x, x = 2), allReduce(acc = 0, x IN [1, 2] | acc + x, CASE WHEN x = 1 THEN null ELSE false END), allReduce(acc = [], x IN [1, 2] | acc + [x], size(acc) >= 0), allReduce(acc = 0.0, x IN [1, 2] | CASE WHEN x = 1 THEN acc + 1 ELSE 1 / 0 END, false)`},
		{"Cypher 5 simple CASE comparators", `CYPHER 5 RETURN CASE 2 WHEN < 3 THEN "operator" ELSE "other" END, CASE "alphabet" WHEN STARTS WITH "alpha" THEN "prefix" ELSE "other" END, CASE 2 WHEN IS TYPED INTEGER THEN "typed" ELSE "other" END, CASE "x" WHEN IS NORMALIZED THEN "normalized" ELSE "other" END`},
		{"integer division by zero GQL status", `CYPHER 25 RETURN CASE 1 WHEN = 1 / 0 THEN true ELSE false END`},
		{"named timezone patterns", `CYPHER 25 RETURN toString(datetime('2024-01-15 12:00:00 PST', 'yyyy-MM-dd HH:mm:ss z')), toString(datetime('2024-01-15 12:00:00 Pacific Standard Time', 'yyyy-MM-dd HH:mm:ss zzzz')), toString(datetime('2024-01-15 12:00:00 PT', 'yyyy-MM-dd HH:mm:ss v')), toString(datetime('2024-01-15 12:00:00 Pacific Time', 'yyyy-MM-dd HH:mm:ss vvvv'))`},
		{"timezone names across regions and seasons", `CYPHER 25 RETURN format(datetime('2024-01-15T12:00:00+01:00[Europe/Rome]'), 'zzzz'), format(datetime('2024-01-15T12:00:00+01:00[Europe/Rome]'), 'vvvv'), format(datetime('2024-07-15T12:00:00+02:00[Europe/Rome]'), 'zzzz'), format(datetime('2024-01-15T12:00:00+11:00[Australia/Sydney]'), 'zzzz'), format(datetime('2024-07-15T12:00:00+10:00[Australia/Sydney]'), 'zzzz'), format(datetime('2024-01-15T12:00:00+05:30[Asia/Kolkata]'), 'zzzz'), format(datetime('2024-01-15T12:00:00+05:30[Asia/Kolkata]'), 'vvvv'), format(datetime('2024-01-15T12:00:00-07:00[America/Phoenix]'), 'zzzz'), format(datetime('2024-01-15T12:00:00-07:00[America/Phoenix]'), 'vvvv')`},
		{"narrow timezone-name fallback across region and fixed-offset zones", `CYPHER 25 RETURN format(datetime('2024-01-15T12:00:00+01:00[Europe/Rome]'), 'zzzzz'), format(datetime('2024-01-15T12:00:00+11:00[Australia/Sydney]'), 'zzzzz'), format(datetime('2024-01-15T12:00:00+05:30[Asia/Kolkata]'), 'zzzzz'), format(datetime('2024-01-15T12:00:00+05:30'), 'zzzzz')`},
		{"India timezone name parsing", `CYPHER 25 RETURN toString(datetime('2024-01-15 12:00 India Standard Time', 'yyyy-MM-dd HH:mm zzzz'))`},
		{"Kolkata generic timezone name parsing", `CYPHER 25 RETURN toString(datetime('2024-01-15 12:00 Kolkata Time', 'yyyy-MM-dd HH:mm vvvv'))`},
		{"time zone names", `CYPHER 25 RETURN toString(time('12:34:56 PST', 'HH:mm:ss z')), toString(time('12:34:56 Pacific Time', 'HH:mm:ss vvvv')), toString(localtime('12:34:56 PST', 'HH:mm:ss z')), toString(localtime('12:34:56 Pacific Time', 'HH:mm:ss vvvv'))`},
		{"subsecond and day fields", `CYPHER 25 RETURN toString(datetime('2024-01-02 45296123456789', 'yyyy-MM-dd N')), toString(localdatetime('2024-01-02 45296123', 'yyyy-MM-dd A')), toString(time('45296123', 'A')), toString(localtime('45296123456789', 'N')), toString(time('12:34:56 123456789', 'HH:mm:ss n'))`},
		{"subsecond and day fields accept their upper bounds", `CYPHER 25 RETURN toString(time('86399999', 'A')), toString(localtime('86399999999999', 'N')), toString(time('12:34:56 999999999', 'HH:mm:ss n'))`},
		{"millisecond-of-day rejects the first value beyond one day", `CYPHER 25 RETURN time('86400000', 'A')`},
		{"nanosecond-of-day rejects the first value beyond one day", `CYPHER 25 RETURN localtime('86400000000000', 'N')`},
		{"nanosecond-of-second rejects the first value beyond one second", `CYPHER 25 RETURN time('12:34:56 1000000000', 'HH:mm:ss n')`},
		{"millisecond-of-day overrides less precise explicit clock fields", `CYPHER 25 RETURN toString(time('12:34:56 45296001', 'HH:mm:ss A'))`},
		{"nanosecond-of-day must agree with explicit datetime fields", `CYPHER 25 RETURN localdatetime('2024-01-02 12:34:56 0', 'yyyy-MM-dd HH:mm:ss N')`},
		{"nanosecond-of-second must agree with explicit fraction", `CYPHER 25 RETURN time('12:34:56.123 124', 'HH:mm:ss.SSS n')`},
		{"day-of-year output widths", `CYPHER 25 RETURN format(date('2024-01-04'), 'D'), format(date('2024-01-04'), 'DD'), format(date('2024-01-04'), 'DDD')`},
		{"proleptic and year-of-era signs and widths", `CYPHER 25 RETURN format(date({year: -1, month: 1, day: 4}), 'uuuu'), format(date({year: -1, month: 1, day: 4}), 'uuu'), format(date({year: 0, month: 1, day: 4}), 'yyyy'), format(date('+10000-01-04'), 'uuuu'), format(date('+10000-01-04'), 'uuu')`},
		{"format pad modifier", `CYPHER 25 RETURN format(datetime('1986-11-18T06:04:45.123456789+01:00[Europe/Berlin]'), 'pppYY'), format(date('2024-01-02'), 'ppppM')`},
		{"format pad modifier rejects field wider than pad", `CYPHER 25 RETURN format(time('15:00'), 'pH')`},
		{"format pad modifier rejects pattern field wider than pad", `CYPHER 25 RETURN format(date('2024-01-02'), 'pMM')`},
		{"negative duration field padding", `CYPHER 25 RETURN format(duration({seconds: -1}), 's'), format(duration({seconds: -1}), 'ss'), format(duration({nanoseconds: -8}), 'NNN')`},
		{"pad modifier", `CYPHER 25 RETURN toString(date('  24-01-02', 'ppppyy-MM-dd')), toString(time(' 6:04', 'ppH:mm')), toString(localdatetime('2024-01-02   6:04', 'yyyy-MM-dd pppH:mm')), toString(datetime('2024-01-02 12:34  UTC', 'yyyy-MM-dd HH:mm ppppVV'))`},
		{"localized offset input patterns", `CYPHER 25 RETURN toString(datetime('2024-01-02 12:34 GMT+8', 'yyyy-MM-dd HH:mm O')), toString(datetime('2024-01-02 12:34 GMT+08:00', 'yyyy-MM-dd HH:mm OOOO'))`},
		{"localized offset output patterns", `CYPHER 25 RETURN format(datetime('2024-01-02T12:34:00Z'), 'O'), format(datetime('2024-01-02T12:34:00+08:00'), 'O'), format(datetime('2024-01-02T12:34:00+08:00'), 'OOOO')`},
		{"UTC zone-name patterns", `CYPHER 25 RETURN format(datetime('2024-01-02T12:34:00Z'), 'z'), format(datetime('2024-01-02T12:34:00Z'), 'zzzz'), format(datetime('2024-01-02T12:34:00Z'), 'v'), format(datetime('2024-01-02T12:34:00Z'), 'vvvv')`},
		{"fixed-offset zone-name widths", `CYPHER 25 RETURN format(datetime('2024-01-02T12:34:00+01:00'), 'z'), format(datetime('2024-01-02T12:34:00+01:00'), 'zz'), format(datetime('2024-01-02T12:34:00+01:00'), 'zzz'), format(datetime('2024-01-02T12:34:00+01:00'), 'zzzz'), format(datetime('2024-01-02T12:34:00+01:00'), 'v'), format(datetime('2024-01-02T12:34:00+01:00'), 'vvvv')`},
		{"UTC alias in localized offset input", `CYPHER 25 RETURN toString(datetime('2024-01-02 12:34 UTC', 'yyyy-MM-dd HH:mm O'))`},
		{"duration pattern bracket literals", `CYPHER 25 RETURN format(duration({years: 1, months: 4}), "y['-'[M]]"), format(duration({years: 1, months: 4}), "y['['M']']")`},
		{"modified Julian day", `CYPHER 25 RETURN toString(date('40587', 'g')), toString(datetime('40587 12:34:56Z', 'g HH:mm:ssX')), toString(datetime('40587 12:34 Europe/Rome', 'g HH:mm VV')), toString(localdatetime('40587 12:34', 'g HH:mm')), format(date('9999-12-31'), 'g')`},
		{"extended locale week-year widths", `CYPHER 25 RETURN toString(date('01996-W01-2', "YYYYY-'W'ww-e")), format(date('1996-01-02'), 'YYYYY'), toString(date('+100000-W01-1', "YYYYY-'W'ww-e")), format(date('+100000-01-02'), 'YYYYY'), toString(date('-00001-W01-1', "YYYYY-'W'ww-e")), format(date({year: -1, month: 1, day: 2}), 'YYYYY'), toString(date('0000000000000002020-W01-2', "YYYYYYYYYYYYYYYYYYY-'W'ww-e")), format(date('2020-01-07'), 'YYYYYYYYYYYYYYYYYYY')`},
		{"extended locale week-year rejects invalid padding and signs", `CYPHER 25 RETURN date('+02024-W01-2', "YYYYY-'W'ww-e")`},
		{"extended locale week-year rejects under-width input", `CYPHER 25 RETURN date('1000-W01-2', "YYYYY-'W'ww-e")`},
		{"extended locale week-year rejects unsigned over-width input", `CYPHER 25 RETURN date('1000000000-W01-2', "YYYY-'W'ww-e")`},
		{"modified Julian day outside supported date range", `CYPHER 25 RETURN date('9223372036854775807', 'g')`},
		{"modified Julian day conflicts with calendar fields", `CYPHER 25 RETURN date('40587 2024', 'g yyyy')`},
		{"malformed modified Julian day", `CYPHER 25 RETURN date('not-a-day', 'g')`},
		{"repeated modified Julian day field", `CYPHER 25 RETURN toString(date('40587 40588', 'g g'))`},
		{"era and aligned week fields", `CYPHER 25 RETURN toString(date('2024 AD 01-03 1 1', 'yyyy G MM-dd W F')), toString(date('2024-01-03', 'yyyy-MM-dd'))`},
		{"era, aligned-week, and localized weekday formatting", `CYPHER 25 RETURN format(date('2024-01-03'), 'G|GGGG|GGGGG|W|F|E|EEEE|EEEEE|e|ee|eee|eeee|eeeee|c|ccc|cccc|ccccc')`},
		{"era mismatch with proleptic year", `CYPHER 25 RETURN date('2024 BC 01-03', 'uuuu G MM-dd')`},
		{"localized weekday c width two rejected", `CYPHER 25 RETURN format(date('2024-02-29'), 'cc')`},
		{"localized weekday c width two constructor rejected", `CYPHER 25 RETURN toString(date('2024-02-29 04', 'yyyy-MM-dd cc'))`},
		{"duration nano field precision", `CYPHER 25 RETURN format(duration({nanoseconds: 123456789}), 'n|nn|nnn|nnnnnnnnn|N')`},
		{"negative duration nano field precision", `CYPHER 25 RETURN format(duration({nanoseconds: -123456789}), 'n|nn|nnn|nnnnnnnnn|N')`},
		{"week-of-month mismatch", `CYPHER 25 RETURN date('2024-01-03 2', 'yyyy-MM-dd W')`},
		{"aligned day-of-week-in-month mismatch", `CYPHER 25 RETURN date('2024-01-03 2', 'yyyy-MM-dd F')`},
		{"quarter formatted widths", `CYPHER 25 RETURN format(date('2024-10-15'), 'Q|QQ|QQQ|QQQQ|QQQQQ|q|qq|qqq|qqqq|qqqqq')`},
		{"quarter mismatch with calendar date", `CYPHER 25 RETURN date('2024-01-03 4', 'yyyy-MM-dd Q')`},
		{"date constructor rejects Q quarter field", `CYPHER 25 RETURN date('2024 Q3', 'yyyy QQQ')`},
		{"date constructor rejects q quarter field", `CYPHER 25 RETURN date('2024 3rd quarter', 'yyyy qqqq')`},
		{"datetime constructor rejects quarter field", `CYPHER 25 RETURN datetime('2024 Q2 12:34Z', 'yyyy QQQ HH:mmX')`},
		{"localdatetime constructor rejects quarter field", `CYPHER 25 RETURN localdatetime('2024 1 03:04', 'yyyy q HH:mm')`},
		{"flexible day-period boundaries", `CYPHER 25 RETURN [hour IN range(0, 23) | [hour, format(time({hour: hour}), 'B')]]`},
		{"flexible day-period temporal patterns", `CYPHER 25 RETURN toString(time('12 at night', 'h B')), toString(time('1 at night', 'h B')), toString(time('4 at night', 'h B')), toString(time('5 at night', 'h B')), toString(time('6 at night', 'h B')), toString(time('7 at night', 'h B')), toString(time('5 in the morning', 'h B')), toString(time('6 in the morning', 'h B')), toString(time('12 in the morning', 'h B')), toString(time('12 noon', 'h B')), toString(time('12 in the afternoon', 'h B')), toString(time('5 in the afternoon', 'h B')), toString(time('6 in the evening', 'h B')), toString(time('9 in the evening', 'h B')), toString(time('9 at night', 'h B')), format(time('15:04'), 'B')`},
		{"flexible day-period minute boundaries", `CYPHER 25 RETURN toString(time('5:59 in the afternoon', 'h:mm B')), toString(time('6:00 in the afternoon', 'h:mm B')), toString(time('6:00 in the evening', 'h:mm B')), toString(time('8:59 in the evening', 'h:mm B')), toString(time('9:00 in the evening', 'h:mm B')), toString(time('6:59 at night', 'h:mm B')), toString(time('7:00 at night', 'h:mm B'))`},
		{"flexible day-period 24-hour patterns", `CYPHER 25 RETURN toString(time('15 in the afternoon', 'HH B'))`},
		{"flexible day-period width 1", `CYPHER 25 RETURN format(time('05:00'), 'B'), toString(time('5 ' + format(time('17:00'), 'B'), 'h B'))`},
		{"flexible day-period width 4", `CYPHER 25 RETURN format(time('05:00'), 'BBBB'), toString(time('5 ' + format(time('17:00'), 'BBBB'), 'h BBBB'))`},
		{"flexible day-period width 5", `CYPHER 25 RETURN format(time('05:00'), 'BBBBB'), toString(time('5 ' + format(time('17:00'), 'BBBBB'), 'h BBBBB'))`},
		{"flexible day-period width 2 rejected", `CYPHER 25 RETURN format(time('05:00'), 'BB')`},
		{"flexible day-period width 3 rejected", `CYPHER 25 RETURN format(time('05:00'), 'BBB')`},
		{"unsupported day-period b format token", `CYPHER 25 RETURN format(time('05:00'), 'b')`},
		{"unsupported day-period b constructor token", `CYPHER 25 RETURN time('12 midnight', 'h b')`},
		{"reserved temporal pattern characters quoted", `CYPHER 25 RETURN toString(date('2024#01-02', "yyyy'#'MM-dd")), toString(date('2024{01}02', "yyyy'{'MM'}'dd")), toString(date('2024}01{02', "yyyy'}'MM'{'dd")), format(date('2024-01-02'), "yyyy'#'MM-dd"), format(date('2024-01-02'), "yyyy'{'MM'}'dd"), format(date('2024-01-02'), "yyyy'}'MM'{'dd")`},
		{"unquoted reserved hash rejected", `CYPHER 25 RETURN date('2024#01-02', 'yyyy#MM-dd')`},
		{"unquoted reserved opening brace rejected", `CYPHER 25 RETURN date('2024{01}02', 'yyyy{MM}dd')`},
		{"unquoted reserved closing brace rejected", `CYPHER 25 RETURN date('2024}01{02', 'yyyy}MM{dd')`},
		{"unquoted reserved hash rejected by format", `CYPHER 25 RETURN format(date('2024-01-02'), 'yyyy#MM-dd')`},
		{"unquoted reserved opening brace rejected by format", `CYPHER 25 RETURN format(date('2024-01-02'), 'yyyy{MM}dd')`},
		{"unquoted reserved closing brace rejected by format", `CYPHER 25 RETURN format(date('2024-01-02'), 'yyyy}MM{dd')`},
		{"optional temporal pattern section formatting", `CYPHER 25 RETURN format(date('2024-01-02'), 'yyyy[-MM]')`},
		{"nested optional temporal pattern sections", `CYPHER 25 RETURN toString(time('12:34', 'HH:mm[:ss[.SSS]]')), toString(time('12:34:56', 'HH:mm[:ss[.SSS]]')), toString(time('12:34:56.123', 'HH:mm[:ss[.SSS]]')), format(time('12:34:56.123'), 'HH:mm[:ss[.SSS]]')`},
		{"duration pattern preserves large integral seconds", `CYPHER 25 RETURN toString(duration('9007199254740993', 's'))`},
		{"duration pattern rejects overflowing components", `CYPHER 25 RETURN duration('9007199254740993', 'd')`},
	}
	cases = append(cases, temporalPatternFieldCases()...)
	for _, tc := range cases {
		want := run(ctx, neoDriver, "neo4j", tc.query)
		got := run(ctx, gqlDriver, "gql", tc.query)
		if want.code != got.code || want.status != got.status || !reflect.DeepEqual(want.values, got.values) {
			panic(fmt.Sprintf("%s mismatch\n Neo4j: %#v\n GrafQLite: %#v", tc.name, want, got))
		}
		fmt.Printf("PASS %s: %#v\n", tc.name, got.values)
	}
	fmt.Println("CYPHER 25 TEMPORAL PATTERN DIFFERENTIAL: PASS (GrafQLite OpenSingleFile)")
}

func temporalPatternFieldCases() []temporalCase {
	format := func(name, temporal string, fields []string) temporalCase {
		return temporalCase{
			name:  name,
			query: "CYPHER 25 RETURN format(" + temporal + ", '" + strings.Join(fields, "|") + "')",
		}
	}
	return []temporalCase{
		format("Java calendar field families and widths", "date('2024-02-29')", []string{
			"G", "GG", "GGG", "GGGG", "GGGGG",
			"u", "uu", "uuu", "uuuu", "uuuuu", "y", "yy", "yyy", "yyyy", "yyyyy",
			"M", "MM", "MMM", "MMMM", "MMMMM", "L", "LL", "LLL", "LLLL", "LLLLL",
			"d", "dd", "D", "DD", "DDD", "g",
			"Q", "QQ", "QQQ", "QQQQ", "QQQQQ", "q", "qq", "qqq", "qqqq", "qqqqq",
			"Y", "YY", "YYYY", "YYYYY", "w", "ww", "W", "F",
		}),
		format("Java weekday field families and widths", "date('2024-02-29')", []string{
			"E", "EE", "EEE", "EEEE", "EEEEE",
			"e", "ee", "eee", "eeee", "eeeee",
			"c", "ccc", "cccc", "ccccc",
		}),
		format("Java clock field families and widths", "time('15:04:05.123456789')", []string{
			"H", "HH", "k", "kk", "h", "hh", "K", "KK", "m", "mm", "s", "ss", "a",
			"S", "SS", "SSS", "SSSS", "SSSSS", "SSSSSS", "SSSSSSS", "SSSSSSSS", "SSSSSSSSS",
			"n", "nnnnnnnnn", "A", "AAAA", "N", "NNNNNNNNNNNNNNNNNNN", "B", "BBBB", "BBBBB",
		}),
		format("Java offset and zone field families", "datetime('2024-02-29T15:04:05.123456789+01:00[Europe/Paris]')", []string{
			"X", "XX", "XXX", "XXXX", "XXXXX",
			"x", "xx", "xxx", "xxxx", "xxxxx",
			"Z", "ZZ", "ZZZ", "ZZZZ", "ZZZZZ", "O", "OOOO",
			"z", "zz", "zzz", "zzzz", "v", "vvvv", "VV",
		}),
		format("duration pattern field families", "duration({years: 1, months: 2, weeks: 3, days: 4, hours: 5, minutes: 6, seconds: 7, nanoseconds: 8})", []string{
			"y", "Y", "u", "q", "Q", "M", "L", "w", "W", "d", "D", "h", "H", "k", "K", "m", "s", "S", "n", "N", "A",
		}),
	}
}

func run(ctx context.Context, driver neo4j.DriverWithContext, database, query string) result {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database, AccessMode: neo4j.AccessModeRead})
	defer session.Close(ctx)
	rows, err := session.Run(ctx, query, nil)
	if err != nil {
		return errorResult(err)
	}
	var values [][]any
	for rows.Next(ctx) {
		values = append(values, append([]any(nil), rows.Record().Values...))
	}
	if err := rows.Err(); err != nil {
		return errorResult(err)
	}
	return result{values: values}
}

func errorResult(err error) result {
	output := result{code: errorCode(err), detail: err.Error()}
	if neoErr, ok := err.(*neo4j.Neo4jError); ok {
		output.status = neoErr.GqlStatus
	}
	return output
}

func errorCode(err error) string {
	if neoErr, ok := err.(*neo4j.Neo4jError); ok {
		return neoErr.Code
	}
	return strings.TrimSpace(err.Error())
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func check(format string, err error) {
	if err != nil {
		panic(fmt.Sprintf(format, err))
	}
}
