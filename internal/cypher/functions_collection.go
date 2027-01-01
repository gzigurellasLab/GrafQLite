package cypher

import (
	"fmt"
	"math"
	"sort"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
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
		return nil, needsList(args[0])
	}
	depth := int64(1)
	if len(args) == 2 {
		var err error
		if depth, err = integerArgument("depth", args[1], math.MaxInt32); err != nil {
			return nil, err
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

func fnCypherCollIndexOf(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: coll.indexOf() takes two arguments")
	}
	if args[0] == nil || args[1] == nil {
		return nil, nil
	}
	list, ok := args[0].([]any)
	if !ok {
		return nil, needsList(args[0])
	}
	for index, value := range list {
		if valuesEqual(value, args[1]) {
			return int64(index), nil
		}
	}
	return int64(-1), nil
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
		return nil, needsList(args[0])
	}
	index, err := integerArgument("index", args[1], int64(len(list)))
	if err != nil {
		return nil, err
	}
	position := int(index)
	result := make([]any, 0, len(list)+1)
	result = append(result, list[:position]...)
	result = append(result, args[2])
	result = append(result, list[position:]...)
	return result, nil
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
		return nil, needsList(args[0])
	}
	if len(list) == 0 {
		return nil, argumentMistake(func(function string) error {
			return &describedError{argumentError("The argument `list` in the `%s()` function must not be empty.", function),
				gqlstatus.New("22N38", function).Because("22N04", "[]", "list", "'argument list must not be empty'")}
		})
	}
	index, err := integerArgument("index", args[1], int64(len(list))-1)
	if err != nil {
		return nil, err
	}
	position := int(index)
	result := make([]any, 0, len(list)-1)
	result = append(result, list[:position]...)
	result = append(result, list[position+1:]...)
	return result, nil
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
		cmp, err := compareTotal(candidate, best)
		if err != nil {
			return nil, err
		}
		if (maximum && cmp > 0) || (!maximum && cmp < 0) {
			best = candidate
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
