package cypher

import (
	"fmt"
	"math"
	"slices"
	"strings"
)

const percentileRule = "is not a valid argument, must be a number in the range 0.0 to 1.0"

func isPercentileFunction(name string) bool {
	switch name {
	case "percentilecont", "percentile_cont", "percentiledisc", "percentile_disc":
		return true
	}
	return false
}

// checkPercentileLiteral rejects a literal percentile that is not valid, also
// for a group without values.
func checkPercentileLiteral(call CallExpr) error {
	if !isPercentileFunction(call.Name) || len(call.Args) != 2 {
		return nil
	}
	sign, expression := "", call.Args[1]
	if negative, ok := expression.(UnExpr); ok && negative.Op == "-" {
		sign, expression = "-", negative.X
	}
	literal, ok := expression.(LitExpr)
	if !ok {
		return nil
	}
	if number, isNumber := toFloat(literal.Val); literal.Val == nil || isNumber && (number > 1 || sign == "-" && number != 0) {
		return fmt.Errorf("cypher: invalid input '%s%s' %s", sign, strings.ToUpper(neo4jStringify(literal.Val)), percentileRule)
	}
	return nil
}

// percentile returns the percentile of numbers, which is not empty.
func percentile(call *CallExpr, numbers []any, position any) (any, error) {
	p, ok := toFloat(position)
	if !ok && position != nil {
		return nil, typeError("the percentile must be a number, got %s", describe(position))
	}
	if position == nil || !(p >= 0 && p <= 1) {
		return nil, argumentError("invalid input '%s' %s", neo4jStringify(position), percentileRule)
	}
	sorted := slices.Clone(numbers)
	slices.SortStableFunc(sorted, func(a, b any) int {
		order, _ := compareTotal(a, b) // numbers always have an order
		return order
	})
	if strings.HasSuffix(call.Name, "disc") {
		return sorted[max(int(math.Ceil(p*float64(len(sorted))))-1, 0)], nil
	}
	index := p * float64(len(sorted)-1)
	low, high := math.Floor(index), math.Ceil(index)
	if low == high {
		return sorted[int(low)], nil
	}
	left, _ := toFloat(sorted[int(low)])
	right, _ := toFloat(sorted[int(high)])
	return left*(high-index) + right*(index-low), nil
}
