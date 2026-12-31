package cypher

import (
	"fmt"
	"strings"
	"unicode"
)

func trimFunction(name string) func([]any) (any, error) {
	return func(args []any) (any, error) { return fnCypherTrim(name, args) }
}

func fnCypherTrim(name string, args []any) (any, error) {
	direction := "BOTH"
	var input any
	var characters any
	hasCharacters := false

	if name == "trim" && len(args) == 4 {
		input = args[0]
		characters = args[1]
		if args[2] == nil {
			return nil, nil
		}
		var ok bool
		direction, ok = args[2].(string)
		if !ok {
			return nil, fmt.Errorf("cypher: trim specification must be LEADING, TRAILING, or BOTH")
		}
		hasCharacters, ok = args[3].(bool)
		if !ok {
			return nil, fmt.Errorf("cypher: invalid trim expression")
		}
	} else {
		if len(args) < 1 || len(args) > 2 {
			return nil, fmt.Errorf("cypher: %s() takes one or two arguments", name)
		}
		input = args[0]
		if len(args) == 2 {
			characters = args[1]
			hasCharacters = true
		}
		switch name {
		case "ltrim":
			direction = "LEADING"
		case "rtrim":
			direction = "TRAILING"
		}
	}
	if input == nil {
		return nil, nil
	}
	text, ok := input.(string)
	if !ok {
		return nil, needsText(input)
	}
	var cutset string
	if hasCharacters {
		if characters == nil {
			return nil, nil
		}
		cutset, ok = characters.(string)
		if !ok {
			return nil, needsText(characters)
		}
	} else {
		cutset = " \t\n\r\v\f"
	}
	trim := func(r rune) bool {
		if !hasCharacters {
			return unicode.IsSpace(r)
		}
		return strings.ContainsRune(cutset, r)
	}
	switch strings.ToUpper(direction) {
	case "LEADING":
		return strings.TrimLeftFunc(text, trim), nil
	case "TRAILING":
		return strings.TrimRightFunc(text, trim), nil
	case "BOTH":
		return strings.TrimFunc(text, trim), nil
	default:
		return nil, argumentError("Unknown trim specification. Valid values are: LEADING, TRAILING, BOTH.")
	}
}
