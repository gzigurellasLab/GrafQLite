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
	seen := map[string]bool{}
	out := make([]any, 0, len(list))
	for _, v := range list {
		key := sortKeysString([]any{v})
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, v)
	}
	return out, nil
}

func fnCollFlatten(args []any) (any, error) {
	list, err := asListArg(args)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return nil, nil
	}
	var out []any
	for _, v := range list {
		if sub, ok := v.([]any); ok {
			out = append(out, sub...)
		} else {
			out = append(out, v)
		}
	}
	return out, nil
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
