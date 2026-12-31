package cypher

import (
	"errors"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

const storableTypes = "BOOLEAN, STRING, INTEGER, FLOAT, DATE, LOCAL TIME, ZONED TIME, LOCAL DATETIME, ZONED DATETIME, DURATION or POINT"

// explainUnstorable gives the error of the graph for a value that no property
// can have the text and the status of Neo4j.
func explainUnstorable(err error) error {
	var unstorable *graph.UnstorableError
	if !errors.As(err, &unstorable) {
		return err
	}
	value := unstorable.Value
	switch unstorable.Reason {
	case graph.MixedList:
		return describeError(typeError("Neo4j only supports a subset of Cypher types for storage as singleton or array properties. "+
			"Please refer to section cypher/syntax/values of the manual for more details."), "22G03", "22N39", ValueText(value))
	case graph.NullInList:
		return describeError(typeError("Collections containing null values can not be stored in properties."), "22G03", "22N39", listText(value))
	case graph.NestedList:
		return describeError(typeError("Collections containing collections can not be stored in properties."), "22G03", "22N39", listText(value))
	}
	err = typeError("Property values can only be of primitive types or arrays thereof. Encountered: %s.", ValueText(value))
	return describeError(err, "22G03", "22N01", ValueText(value), storableTypes, valueTypeName(value))
}

// listText writes a list as Cypher does, with the first two values of the lists
// in it.
func listText(value any) string {
	return literalListText(value, false)
}

func literalListText(value any, inside bool) string {
	list, ok := value.([]any)
	if value == nil {
		return "NULL"
	} else if !ok {
		return literalText(value)
	}
	var items []string
	for i, item := range list {
		if inside && i == 2 {
			items = append(items, "...")
			break
		}
		items = append(items, literalListText(item, true))
	}
	return "[" + strings.Join(items, ", ") + "]"
}

// checkNoNullInMerge returns the error for a pattern of MERGE that has a null
// property. createPattern checks the values that refer to the pattern itself.
func checkNoNullInMerge(r row, ctx *EvalCtx, pattern Pattern) error {
	for _, ofNodes := range []bool{true, false} {
		for at, element := range pattern.Elements {
			var expressions map[string]Expr
			switch element := element.(type) {
			case NodeElem:
				expressions = element.Props
			case RelElem:
				expressions = element.Props
			}
			if _, isNode := element.(NodeElem); isNode != ofNodes || len(expressions) == 0 {
				continue
			}
			properties, err := evalProps(r, ctx, expressions, nil)
			if err != nil {
				return err
			}
			if err := checkMergedProperties(pattern, at, expressions, properties); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkMergedProperties returns the error for an element of a pattern of MERGE
// of which a property is null, and thus not among its properties.
func checkMergedProperties(pattern Pattern, at int, expressions map[string]Expr, properties graph.Properties) error {
	var missing []string
	for name := range expressions {
		if _, ok := properties[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	name := slices.Min(missing)
	kind, text := "node", ""
	switch element := pattern.Elements[at].(type) {
	case NodeElem:
		for _, label := range element.Labels {
			text += ":" + label
		}
		text = "(" + text + " {" + name + ": null})"
	case RelElem:
		kind = "relationship"
		start, end := pattern.Elements[at-1].(NodeElem).Var, pattern.Elements[at+1].(NodeElem).Var
		if element.Dir == DirIncoming {
			start, end = end, start
		}
		text = "(" + start + ")-[:" + strings.Join(element.Types, "|") + " {" + name + ": null}]->(" + end + ")"
	}
	return &SemanticError{
		"Cannot merge the following " + kind + " because of null property value for '" + name + "': " + text,
		gqlstatus.New("22G03").Because("22N31", kind, name, text),
	}
}

func isEntity(value any) bool {
	switch value.(type) {
	case *graph.Node, *graph.Relationship:
		return true
	}
	return false
}
