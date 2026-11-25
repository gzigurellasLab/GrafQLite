package cypher

import (
	"fmt"
	"sort"
)

func fnCollDistinct(args []any) (any, error) {
	list, err := asListArg(args)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return nil, nil
	}
	out := make([]any, 0, len(list))
	for _, v := range list {
		duplicate := false
		for _, prior := range out {
			if valuesEqual(v, prior) {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		out = append(out, v)
	}
	return out, nil
}

func fnCollFlatten(args []any) (any, error) {
	if len(args) < 1 || len(args) > 2 {
		return nil, fmt.Errorf("cypher: coll.flatten() takes one or two arguments")
	}
	if args[0] == nil || (len(args) == 2 && args[1] == nil) {
		return nil, nil
	}
	list, ok := args[0].([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: coll.flatten() requires a list")
	}
	depth := int64(1)
	if len(args) == 2 {
		var valid bool
		depth, valid = args[1].(int64)
		if !valid || depth < 0 {
			return nil, fmt.Errorf("cypher: coll.flatten() depth must be a non-negative integer")
		}
	}
	return flattenCollectionDepth(list, depth), nil
}

func flattenCollectionDepth(input []any, depth int64) []any {
	output := make([]any, 0, len(input))
	for _, value := range input {
		if nested, ok := value.([]any); ok && depth > 0 {
			output = append(output, flattenCollectionDepth(nested, depth-1)...)
		} else {
			output = append(output, value)
		}
	}
	return output
}

func fnCollIndexOf(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: collIndexOf() takes two arguments")
	}
	if args[0] == nil {
		return nil, nil
	}
	list, ok := args[0].([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: collIndexOf() requires a list")
	}
	for i, v := range list {
		if valuesEqual(v, args[1]) {
			return int64(i + 1), nil
		}
	}
	return nil, nil
}

func fnCypherCollIndexOf(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: coll.indexOf() takes two arguments")
	}
	if args[0] == nil || args[1] == nil {
		return nil, nil
	}
	list, ok := args[0].([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: coll.indexOf() requires a list")
	}
	for index, value := range list {
		if valuesEqual(value, args[1]) {
			return int64(index), nil
		}
	}
	return int64(-1), nil
}

func fnCollInsert(args []any) (any, error) {
	if len(args) != 3 {
		return nil, fmt.Errorf("cypher: collInsert() takes three arguments")
	}
	if args[0] == nil {
		return nil, nil
	}
	list, ok := args[0].([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: collInsert() requires a list")
	}
	idx, ok := args[1].(int64)
	if !ok {
		return nil, fmt.Errorf("cypher: collInsert() index must be an integer")
	}
	pos := int(idx)
	out := make([]any, 0, len(list)+1)
	if pos <= 0 {
		pos = 0
	} else if pos > len(list) {
		pos = len(list)
	}
	out = append(out, list[:pos]...)
	out = append(out, args[2])
	out = append(out, list[pos:]...)
	return out, nil
}

func fnCypherCollInsert(args []any) (any, error) {
	if len(args) != 3 {
		return nil, fmt.Errorf("cypher: coll.insert() takes three arguments")
	}
	if args[0] == nil || args[1] == nil {
		return nil, nil
	}
	list, ok := args[0].([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: coll.insert() requires a list")
	}
	index, ok := args[1].(int64)
	if !ok || index < 0 || index > int64(len(list)) {
		return nil, fmt.Errorf("cypher: coll.insert() index must be between 0 and list size")
	}
	position := int(index)
	result := make([]any, 0, len(list)+1)
	result = append(result, list[:position]...)
	result = append(result, args[2])
	result = append(result, list[position:]...)
	return result, nil
}

func fnCollRemove(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: collRemove() takes two arguments")
	}
	if args[0] == nil {
		return nil, nil
	}
	list, ok := args[0].([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: collRemove() requires a list")
	}
	idx, ok := args[1].(int64)
	if !ok {
		return nil, fmt.Errorf("cypher: collRemove() index must be an integer")
	}
	pos := int(idx)
	if pos < 0 {
		pos += len(list)
	}
	if pos < 0 || pos >= len(list) {
		return list, nil
	}
	out := make([]any, 0, len(list)-1)
	out = append(out, list[:pos]...)
	out = append(out, list[pos+1:]...)
	return out, nil
}

func fnCypherCollRemove(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: coll.remove() takes two arguments")
	}
	if args[0] == nil || args[1] == nil {
		return nil, nil
	}
	list, ok := args[0].([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: coll.remove() requires a list")
	}
	index, ok := args[1].(int64)
	if !ok || index < 0 || index >= int64(len(list)) {
		return nil, fmt.Errorf("cypher: coll.remove() index must identify an element in the list")
	}
	position := int(index)
	result := make([]any, 0, len(list)-1)
	result = append(result, list[:position]...)
	result = append(result, list[position+1:]...)
	return result, nil
}

func fnCollMax(args []any) (any, error) {
	list, err := asListArg(args)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return nil, nil
	}
	return listMinMax(list, true)
}

func fnCypherCollMax(args []any) (any, error) { return fnCypherCollExtreme(args, true) }
func fnCypherCollMin(args []any) (any, error) { return fnCypherCollExtreme(args, false) }

func fnCypherCollExtreme(args []any, maximum bool) (any, error) {
	list, err := asListArg(args)
	if err != nil || list == nil || len(list) == 0 {
		return nil, err
	}
	best := list[0]
	for _, candidate := range list[1:] {
		cmp, err := compareCollectionExtrema(candidate, best)
		if err != nil {
			return nil, err
		}
		if (maximum && cmp > 0) || (!maximum && cmp < 0) {
			best = candidate
		}
	}
	return best, nil
}

func compareCollectionExtrema(left, right any) (int, error) {
	// The modern coll.min/max family defines an order over mixed scalar values
	// (boolean, string, then number), unlike relational predicates which reject
	// cross-type comparison.
	group := func(value any) int {
		switch value.(type) {
		case bool:
			return 0
		case string:
			return 1
		case int64, float64:
			return 2
		default:
			return 3 + typeRank(value)
		}
	}
	gl, gr := group(left), group(right)
	if gl < gr {
		return -1, nil
	}
	if gl > gr {
		return 1, nil
	}
	return compareTotal(left, right)
}

func fnCollMin(args []any) (any, error) {
	list, err := asListArg(args)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return nil, nil
	}
	return listMinMax(list, false)
}

func listMinMax(list []any, max bool) (any, error) {
	if len(list) == 0 {
		return nil, nil
	}
	best := list[0]
	for _, v := range list[1:] {
		cmp, err := compareTernary(v, best)
		if err != nil {
			return nil, err
		}
		if (max && cmp > 0) || (!max && cmp < 0) {
			best = v
		}
	}
	return best, nil
}

func fnCollSort(args []any) (any, error) {
	list, err := asListArg(args)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return nil, nil
	}
	out := append([]any(nil), list...)
	var sortErr error
	sort.SliceStable(out, func(i, j int) bool {
		if sortErr != nil {
			return false
		}
		cmp, err := compareTotal(out[i], out[j])
		if err != nil {
			sortErr = err
			return false
		}
		return cmp < 0
	})
	if sortErr != nil {
		return nil, sortErr
	}
	return out, nil
}
