package cypher

import (
	"fmt"
	"strings"
	"unicode"
)

// trimsOf are the functions that do the work of trim() for each direction.
var trimsOf = map[string]string{"BOTH": "btrim", "LEADING": "ltrim", "TRAILING": "rtrim"}

func trimFunction(name string) func([]any) (any, error) {
	return func(args []any) (any, error) { return fnCypherTrim(name, args) }
}

// fnCypherTrim is btrim, ltrim and rtrim of an input and optional characters. The
// parser gives trim() the input, the characters, the direction, and whether
// there are characters.
func fnCypherTrim(name string, args []any) (any, error) {
	var direction any = "BOTH"
	if name == "trim" && len(args) == 4 {
		direction = args[2]
		if hasCharacters, _ := args[3].(bool); hasCharacters {
			args = args[:2]
		} else {
			args = args[:1]
		}
	}
	if len(args) < 1 || len(args) > 2 {
		return nil, fmt.Errorf("cypher: %s() takes one or two arguments", name)
	}
	if args[0] == nil || direction == nil || len(args) == 2 && args[1] == nil {
		return nil, nil
	}
	text, isText := args[0].(string)
	if !isText {
		return nil, needsText(args[0])
	}
	if name == "trim" {
		specification, isText := direction.(string)
		if !isText {
			return nil, needsText(direction)
		}
		if name = trimsOf[strings.ToUpper(specification)]; name == "" {
			return nil, argumentError("Unknown trim specification. Valid values are: LEADING, TRAILING, BOTH.")
		}
	}
	remove := unicode.IsSpace
	if len(args) == 2 {
		characters, isText := args[1].(string)
		if !isText {
			return nil, needsText(args[1]).(argumentMistake)(name)
		}
		remove = func(r rune) bool { return strings.ContainsRune(characters, r) }
	}
	switch name {
	case "ltrim":
		return strings.TrimLeftFunc(text, remove), nil
	case "rtrim":
		return strings.TrimRightFunc(text, remove), nil
	}
	return strings.TrimFunc(text, remove), nil
}
