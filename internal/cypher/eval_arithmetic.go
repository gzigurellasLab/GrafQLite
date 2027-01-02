package cypher

import (
	"errors"
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/exactmath"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/memlimit"
	"maps"
	"math"
	"math/big"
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
		if _, ok := a.(DurationValue); ok && op == "+" && temporalTime(b) != nil {
			a, b = b, a
		}
		if duration, ok := b.(DurationValue); ok && temporalTime(a) != nil {
			if _, isDate := a.(DateValue); isDate && duration.Nanos < 0 {
				// 24 hours without 5 milliseconds are not a day.
				duration.Seconds, duration.Nanos = duration.Seconds-1, 0
			}
			if op == "-" {
				duration = DurationValue{-duration.Months, -duration.Days, -duration.Seconds, -duration.Nanos}
			}
			sum, err := addToTemporal(a, duration)
			var unreachable *unreachableDate
			if errors.As(err, &unreachable) {
				return nil, unreachable.explained(a, op)
			}
			return sum, err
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
				if err := memlimit.Reserve(uint64(len(as)) + uint64(len(bs))); err != nil {
					return nil, err
				}
				return as + bs, nil
			}
			if op == "+" {
				if _, isMap := b.(map[string]any); isMap {
					return nil, wrongOperands(op, a, b)
				}
				if _, isList := b.([]any); !isList {
					return as + neo4jStringify(b), nil
				}
			}
		} else if bs, bok := b.(string); bok && op == "+" {
			if _, isMap := a.(map[string]any); isMap {
				return nil, wrongOperands(op, a, b)
			}
			if _, isList := a.([]any); !isList {
				return neo4jStringify(a) + bs, nil
			}
		}
		if al, aok := a.([]any); aok {
			if bl, bok := b.([]any); bok {
				if err := memlimit.Reserve(16 * (uint64(len(al)) + uint64(len(bl)))); err != nil {
					return nil, err
				}
				out := make([]any, 0, len(al)+len(bl))
				out = append(out, al...)
				out = append(out, bl...)
				return out, nil
			}
			if op == "||" {
				return nil, wrongOperands(op, a, b)
			}
			// list + scalar appends.
			out := make([]any, 0, len(al)+1)
			out = append(out, al...)
			out = append(out, b)
			return out, nil
		}
		if bl, bok := b.([]any); bok {
			if op == "||" {
				return nil, wrongOperands(op, a, b)
			}
			// scalar + list prepends.
			out := make([]any, 0, len(bl)+1)
			out = append(out, a)
			out = append(out, bl...)
			return out, nil
		}
		if first, ok := a.(PathValue); ok && op == "||" {
			if second, ok := b.(PathValue); ok {
				return joinPaths(first, second)
			}
		}
		if op == "||" {
			return nil, wrongOperands(op, a, b)
		}
	}
	if op == "+" {
		if _, leftIsMap := a.(map[string]any); leftIsMap {
			if _, rightIsMap := b.(map[string]any); rightIsMap {
				return nil, typeError("Type mismatch: expected List<T> but was Map")
			}
		}
	}
	an, aok := toFloat(a)
	bn, bok := toFloat(b)
	if !aok || !bok {
		return nil, wrongOperands(op, a, b)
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
		res = math.Mod(an, bn) // NaN if bn is zero
	case "^":
		// Exponentiation always yields a float, matching Neo4j.
		return exactmath.Pow(an, bn), nil
	default:
		return nil, fmt.Errorf("cypher: unknown arithmetic operator %q", op)
	}
	return res, nil
}

// mergeMaps returns the entries of both maps. The right map wins.
func mergeMaps(left, right map[string]any) map[string]any {
	merged := make(map[string]any, len(left)+len(right))
	maps.Copy(merged, left)
	maps.Copy(merged, right)
	return merged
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
			return nil, errDivisionByZero
		}
		if op == "/" {
			result, fits = a/b, a != math.MinInt64 || b != -1
			break
		}
		return a % b, nil
	default:
		return nil, fmt.Errorf("cypher: unknown arithmetic operator %q", op)
	}
	if !fits {
		return nil, integerOverflow(a, op, b)
	}
	return result, nil
}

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
	if !sums[2].IsInt64() {
		verb, operator := "add", "+"
		if subtract {
			verb, operator = "subtract", "-"
		}
		return DurationValue{}, durationOverflow(operator, "Can not %s duration %v and %v without causing overflow.", verb, a, b)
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
			return nil, true, errDivisionByZero
		}
		if !divide {
			var products [4]*big.Int
			for i, part := range []int64{d.Months, d.Days, d.Seconds, d.Nanos} {
				products[i] = new(big.Int).Mul(big.NewInt(part), big.NewInt(factor))
			}
			if !products[2].IsInt64() {
				return nil, true, durationOverflow("*", "Can not multiply duration %v with %s without causing overflow.", d, ValueText(factor))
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
	operator := "*"
	if divide {
		operator = "/"
	}
	// Like Neo4j, the nanoseconds count up from the second before.
	if d.Nanos < 0 {
		d.Seconds, d.Nanos = d.Seconds-1, d.Nanos+1e9
	}
	scaled, err := durationApproximate(operator, scale(d.Months), scale(d.Days), scale(d.Seconds), scale(d.Nanos))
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
