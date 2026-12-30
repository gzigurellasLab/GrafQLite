package graph

import (
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// A range finds the same nodes, in the same order, as a comparison of all
// values that the index has in order.
func TestPropertyRangesFindTheirNodes(t *testing.T) {
	random := rand.New(rand.NewPCG(3, 5))
	value := func() any {
		switch random.IntN(12) {
		case 0:
			return math.NaN()
		case 1:
			return true
		case 2, 3, 4:
			return []string{"", "a", "ab", "abc", "b", "ba", "c"}[random.IntN(7)]
		case 5, 6:
			return float64(random.IntN(20)) / 2
		}
		return int64(random.IntN(10))
	}
	g := New()
	type element struct {
		id    uint64
		value any
	}
	var elements []element
	for range 300 {
		v := value()
		id, err := g.AddNode([]string{"A"}, Properties{"v": v})
		if err != nil {
			t.Fatal(err)
		}
		if order, ordered := CompareIndexValues(v, v); ordered && order == 0 {
			elements = append(elements, element{id, v})
		}
	}
	slices.SortStableFunc(elements, func(a, b element) int {
		if order, ordered := CompareIndexValues(a.value, b.value); ordered {
			return order
		}
		return propertyValueFamily(a.value) - propertyValueFamily(b.value)
	})
	matches := func(operator string, value, bound any) bool {
		if text, isText := value.(string); isText && operator == "STARTS WITH" {
			part, isPart := bound.(string)
			return isPart && strings.HasPrefix(text, part)
		}
		order, ordered := CompareIndexValues(value, bound)
		return ordered && IndexComparisonMatches(order, operator)
	}
	operators := []string{"<", "<=", ">", ">=", "STARTS WITH"}
	for range 5000 {
		wanted := PropertyRange{Operator: operators[random.IntN(5)], Bound: value(), Descending: random.IntN(2) == 0, Count: random.IntN(3) * random.IntN(20)}
		if random.IntN(3) != 0 {
			wanted.SecondOperator, wanted.SecondBound = operators[random.IntN(5)], value()
		}
		var want []uint64
		for _, element := range elements {
			if matches(wanted.Operator, element.value, wanted.Bound) && (wanted.SecondOperator == "" || matches(wanted.SecondOperator, element.value, wanted.SecondBound)) {
				want = append(want, element.id)
			}
		}
		if wanted.Descending {
			slices.Reverse(want)
		}
		if wanted.Count != 0 {
			want = want[:min(len(want), wanted.Count)]
		}
		if got := g.NodeIDsInRange("A", "v", wanted); !slices.Equal(got, want) {
			t.Fatalf("%+v finds %v, want %v", wanted, got, want)
		}
	}
}
