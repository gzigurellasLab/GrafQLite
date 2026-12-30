package cypher

// listArguments returns the arguments of a function that takes only lists.
// ok is false when one of them is null, which makes the result null.
func listArguments(function string, args []any) (lists [][]any, ok bool, err error) {
	for _, arg := range args {
		if arg == nil {
			return nil, false, nil
		}
		list, isList := arg.([]any)
		if !isList {
			return nil, false, typeError("%s() requires lists, got %s", function, describe(arg))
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
	lists, ok, err := listArguments("coll.hasAllOf", args)
	if !ok {
		return nil, err
	}
	return searchList(lists[0], lists[1], false), nil
}

func fnCollHasAnyOf(args []any) (any, error) {
	lists, ok, err := listArguments("coll.hasAnyOf", args)
	if !ok {
		return nil, err
	}
	return searchList(lists[0], lists[1], true), nil
}

func fnCollHasNoneOf(args []any) (any, error) {
	lists, ok, err := listArguments("coll.hasNoneOf", args)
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
	lists, ok, err := listArguments("coll.zip", args)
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
