package cypher

import "slices"

// listArguments returns the arguments of a function that takes only lists.
// ok is false when one of them is null, which makes the result null.
func listArguments(args []any) (lists [][]any, ok bool, err error) {
	if slices.Contains(args, nil) {
		return nil, false, nil
	}
	for _, arg := range args {
		list, isList := arg.([]any)
		if !isList {
			return nil, false, needsList(arg)
		}
		lists = append(lists, list)
	}
	return lists, true, nil
}

// searchList looks for each value in a list. It returns decisive as soon as a
// value gives that result, nil when a null leaves it open, or !decisive.
func searchList(list, values []any, decisive bool) any {
	open := false
	for _, value := range values {
		switch listContains(list, value) {
		case decisive:
			return decisive
		case nil:
			open = true
		}
	}
	if open {
		return nil
	}
	return !decisive
}

func fnCollHasAllOf(args []any) (any, error) {
	lists, ok, err := listArguments(args)
	if !ok {
		return nil, err
	}
	return searchList(lists[0], lists[1], false), nil
}

func fnCollHasAnyOf(args []any) (any, error) {
	lists, ok, err := listArguments(args)
	if !ok {
		return nil, err
	}
	return searchList(lists[0], lists[1], true), nil
}

func fnCollHasNoneOf(args []any) (any, error) {
	lists, ok, err := listArguments(args)
	if !ok {
		return nil, err
	}
	if found, known := searchList(lists[0], lists[1], true).(bool); known {
		return !found, nil
	}
	return nil, nil
}

// fnCollZip returns one list for each position. Shorter lists are filled with
// nulls.
func fnCollZip(args []any) (any, error) {
	lists, ok, err := listArguments(args)
	if !ok {
		return nil, err
	}
	length := 0
	for _, list := range lists {
		length = max(length, len(list))
	}
	zipped := make([]any, length)
	for position := range zipped {
		entry := make([]any, len(lists))
		for i, list := range lists {
			if position < len(list) {
				entry[i] = list[position]
			}
		}
		zipped[position] = entry
	}
	return zipped, nil
}
