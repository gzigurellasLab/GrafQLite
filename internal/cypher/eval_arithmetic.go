package cypher

import (
	"errors"
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"math"
	"math/big"
	"time"
)

func arith(op string, a, b any) (any, error) {
	if a == nil || b == nil {
		return nil, nil
	}
	// Temporal + duration arithmetic.
	if op == "+" || op == "-" {
		if first, ok := a.(DurationValue); ok {
			if second, ok := b.(DurationValue); ok {
				sum, err := addDurations(first, second, op == "-")
				if err != nil {
					return nil, err
				}
				return sum, nil
			}
		}
		if r, ok := temporalAddDuration(a, b, op == "-"); ok {
			return r, nil
		}
	}
	// duration * number / duration / number.
	if op == "*" || op == "/" {
		if _, ok := b.(DurationValue); ok && op == "*" {
			a, b = b, a
		}
		if r, ok, err := durationScale(a, b, op == "/"); ok {
			return r, err
		}
	}
	if op == "+" || op == "||" {
		if as, aok := a.(string); aok {
			if bs, bok := b.(string); bok {
				return as + bs, nil
			}
			if op == "+" {
				if _, isMap := b.(map[string]any); isMap {
					return nil, fmt.Errorf("cypher: Type mismatch: expected Boolean, Float, Integer, Point, String, Duration, Date, Time, LocalTime, LocalDateTime, DateTime, Vector or List<T> but was Map")
				}
				if _, isList := b.([]any); !isList {
					return as + neo4jStringify(b), nil
				}
			}
		} else if bs, bok := b.(string); bok && op == "+" {
			if _, isMap := a.(map[string]any); isMap {
				return nil, fmt.Errorf("cypher: Type mismatch: expected Boolean, Float, Integer, Point, String, Duration, Date, Time, LocalTime, LocalDateTime, DateTime, Vector or List<T> but was Map")
			}
			if _, isList := a.([]any); !isList {
				return neo4jStringify(a) + bs, nil
			}
		}
		if al, aok := a.([]any); aok {
			if bl, bok := b.([]any); bok {
				out := make([]any, 0, len(al)+len(bl))
				out = append(out, al...)
				out = append(out, bl...)
				return out, nil
			}
			if op == "||" {
				return nil, fmt.Errorf("cypher: type mismatch for operator ||: expected two strings or lists")
			}
			// list + scalar appends.
			out := make([]any, 0, len(al)+1)
			out = append(out, al...)
			out = append(out, b)
			return out, nil
		}
		if bl, bok := b.([]any); bok {
			if op == "||" {
				return nil, fmt.Errorf("cypher: type mismatch for operator ||: expected two strings or lists")
			}
			// scalar + list prepends.
			out := make([]any, 0, len(bl)+1)
			out = append(out, a)
			out = append(out, bl...)
			return out, nil
		}
		if op == "||" {
			return nil, fmt.Errorf("cypher: type mismatch for operator ||: expected two strings or lists")
		}
	}
	if op == "+" {
		if _, leftIsMap := a.(map[string]any); leftIsMap {
			if _, rightIsMap := b.(map[string]any); rightIsMap {
				return nil, fmt.Errorf("cypher: Type mismatch: expected List<T> but was Map")
			}
		}
	}
	an, aok := toFloat(a)
	bn, bok := toFloat(b)
	if !aok || !bok {
		return nil, fmt.Errorf("cypher: operator %s requires numeric operands, got %s and %s",
			op, describe(a), describe(b))
	}
	if ai, aIsInt := a.(int64); aIsInt && op != "^" {
		if bi, bIsInt := b.(int64); bIsInt {
			return integerArith(op, ai, bi)
		}
	}
	var res float64
	switch op {
	case "+":
		res = an + bn
	case "-":
		res = an - bn
	case "*":
		res = an * bn
	case "/":
		// Float division by zero yields Inf/NaN (like Neo4j); only integer
		// division by zero is an error (handled above for int64 operands).
		res = an / bn
	case "%":
		if bn == 0 {
			return nil, fmt.Errorf("cypher: division by zero")
		}
		res = math.Mod(an, bn)
	case "^":
		// Exponentiation always yields a float, matching Neo4j.
		return math.Pow(an, bn), nil
	default:
		return nil, fmt.Errorf("cypher: unknown arithmetic operator %q", op)
	}
	return res, nil
}

// integerArith calculates with integers only, because a FLOAT is not exact
// above 2^53. Division truncates, like Neo4j.
func integerArith(op string, a, b int64) (any, error) {
	result, fits := int64(0), true
	switch op {
	case "+":
		result, fits = addIntegers(a, b)
	case "-":
		result = a - b
		fits = (result < a) == (b > 0)
	case "*":
		result, fits = multiplyIntegers(a, b)
	case "/", "%":
		if b == 0 {
			return nil, fmt.Errorf("cypher: division by zero")
		}
		if op == "/" {
			return a / b, nil
		}
		return a % b, nil
	default:
		return nil, fmt.Errorf("cypher: unknown arithmetic operator %q", op)
	}
	if !fits {
		return nil, errIntegerOverflow
	}
	return result, nil
}

var errIntegerOverflow = errors.New("cypher: integer overflow")

// addIntegers reports false if the sum does not fit an INTEGER.
func addIntegers(a, b int64) (int64, bool) {
	sum := a + b
	return sum, (sum < a) == (b < 0)
}

// multiplyIntegers reports false if the product does not fit an INTEGER.
func multiplyIntegers(a, b int64) (int64, bool) {
	if a == 0 || b == 0 {
		return 0, true
	}
	if a == -1 && b == math.MinInt64 || b == -1 && a == math.MinInt64 {
		return 0, false
	}
	product := a * b
	return product, product/b == a
}

// temporalAddDuration applies a duration to a temporal value (t + d / t - d),
// or combines two durations. Returns ok=false when the operands are not a
// temporal/duration pair.
// addMonthsClamped adds whole months to t using Neo4j/Java semantics: the day of
// month is clamped to the last valid day of the target month, so Jan 31 plus one
// month yields Feb 29 (or Feb 28) rather than overflowing into March.
func addMonthsClamped(t time.Time, months int) time.Time {
	y, m, d := t.Date()
	abs := y*12 + int(m-1) + months
	if abs < 0 {
		abs = 0 // defensive: keep within representable range
	}
	ny := abs / 12
	nm := time.Month(abs%12) + 1
	dim := daysInMonth(ny, nm)
	if d > dim {
		d = dim
	}
	return time.Date(ny, nm, d, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
}

func temporalAddDuration(a, b any, subtract bool) (any, bool) {
	// temporal ± duration.
	ta := temporalTime(a)
	if ta == nil {
		return nil, false
	}
	db, ok := b.(DurationValue)
	if !ok {
		return nil, false
	}
	t := *ta
	if subtract {
		db.Months = -db.Months
		db.Days = -db.Days
		db.Seconds = -db.Seconds
		db.Nanos = -db.Nanos
	}
	if _, isDate := a.(DateValue); isDate {
		// Neo4j DateValue.add: value.plusMonths(totalMonths()).plusDays(totalDays())
		// where totalDays() = days + seconds/SECONDS_PER_DAY. The sub-day part
		// (seconds within a day and nanos) is dropped.
		t = addMonthsClamped(t, int(db.Months))
		t = t.AddDate(0, 0, int(db.Days+db.Seconds/86400))
	} else {
		t = addMonthsClamped(t, int(db.Months))
		t = t.AddDate(0, 0, int(db.Days))
		t = t.Add(time.Duration(db.Seconds*1e9 + db.Nanos))
	}
	switch a.(type) {
	case DateValue:
		return DateValue{t: t}, true
	case LocalDateTimeValue:
		return LocalDateTimeValue{t: t}, true
	case DateTimeValue:
		return DateTimeValue{t: t}, true
	case TimeValue:
		return TimeValue{t: t}, true
	case LocalTimeValue:
		return LocalTimeValue{t: t}, true
	}
	return nil, false
}

// addDurations adds each part, or subtracts it.
func addDurations(a, b DurationValue, subtract bool) (DurationValue, error) {
	parts := [][2]int64{{a.Months, b.Months}, {a.Days, b.Days}, {a.Seconds, b.Seconds}, {a.Nanos, b.Nanos}}
	var sums [4]*big.Int
	for i, part := range parts {
		sums[i] = big.NewInt(part[1])
		if subtract {
			sums[i].Neg(sums[i])
		}
		sums[i].Add(sums[i], big.NewInt(part[0]))
	}
	return durationFromBigParts(sums[0], sums[1], sums[2], sums[3])
}

// durationScale multiplies or divides a duration by a number. It reports false
// if a is not a duration, or b not a number.
func durationScale(a, b any, divide bool) (any, bool, error) {
	d, ok := a.(DurationValue)
	if !ok {
		return nil, false, nil
	}
	n, ok := toFloat(b)
	if !ok {
		return nil, false, nil
	}
	if factor, ok := b.(int64); ok {
		if divide && factor == 0 {
			return nil, true, fmt.Errorf("cypher: division by zero")
		}
		if !divide {
			var products [4]*big.Int
			for i, part := range []int64{d.Months, d.Days, d.Seconds, d.Nanos} {
				products[i] = new(big.Int).Mul(big.NewInt(part), big.NewInt(factor))
			}
			product, err := durationFromBigParts(products[0], products[1], products[2], products[3])
			return product, true, err
		}
	}
	scale := func(part int64) float64 {
		if divide {
			return float64(part) / n
		}
		return float64(part) * n
	}
	scaled, err := durationApproximate(scale(d.Months), scale(d.Days), scale(d.Seconds), scale(d.Nanos))
	return scaled, true, err
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case int64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

// toInt64 reports whether v holds an integer value usable as a list/index
// position. Only int64 qualifies; float and other types are rejected so that
// indexing with, e.g., 0.5 is a type error rather than silent truncation.
func toInt64(v any) (int64, bool) {
	n, ok := v.(int64)
	return n, ok
}

func describe(v any) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case *graph.Node:
		return fmt.Sprintf("node(%d)", t.ID)
	case *graph.Relationship:
		return fmt.Sprintf("relationship(%d)", t.ID)
	case []any:
		return "list"
	case map[string]any:
		return "map"
	default:
		return fmt.Sprintf("%T", v)
	}
}
