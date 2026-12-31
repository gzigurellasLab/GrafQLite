package cypher

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// PrepareSchemaCommand checks a query that consists of a schema command. It
// returns the command with its name from the parameters, and the version.
func PrepareSchemaCommand(query *Query, params Params) (*SchemaCommand, string, error) {
	version := cypherVersionOf(query, params)
	if err := analyzeQueryForVersion(query, nil, version, params); err != nil {
		return nil, "", err
	}
	if missing := missingParameters(query, version, params); len(missing) != 0 {
		return nil, "", NewMissingParameterError(params, missing...)
	}
	command := *query.SchemaCommand()
	if command.NameParameter != "" {
		name, ok := params[command.NameParameter].(string)
		if !ok {
			kind, _, _ := strings.Cut(ValueText(params[command.NameParameter]), "(")
			kind, _, _ = strings.Cut(kind, "{")
			return nil, "", typeError("Expected String, but got: %s", kind)
		}
		command.Name, command.Named = name, true
	}
	return &command, version, nil
}

// Statement writes a command that creates an index or a constraint as
// notifications show it.
func (c *SchemaCommand) Statement(version string) string {
	name := ""
	if c.Named {
		name = " " + neo4jQuoteIdentifier(c.Name)
	}
	text := "CREATE " + c.Kind + " INDEX" + name + " IF NOT EXISTS FOR "
	if c.Constraint {
		text = "CREATE CONSTRAINT" + name + " IF NOT EXISTS FOR " + c.requirement("e", version)
	} else {
		text += c.schema("e", "e")
	}
	if c.Options == nil {
		return text
	}
	options := c.Options
	if version == "25" {
		// Neo4j replaces the literals with parameters. The name is the first.
		count := 0
		if c.Named {
			count = 1
		}
		options = withAutoParameters(options, &count)
	}
	return text + " OPTIONS " + optionText(options)
}

func withAutoParameters(e Expr, count *int) Expr {
	kind := ""
	switch v := e.(type) {
	case MapExpr:
		values := make([]Expr, len(v.Vals))
		for i, value := range v.Vals {
			values[i] = withAutoParameters(value, count)
		}
		v.Vals = values
		return v
	case ListExpr:
		kind = "list"
	case LitExpr:
		switch v.Val.(type) {
		case string:
			kind = "string"
		case int64:
			kind = "int"
		case float64:
			kind = "double"
		}
	}
	if kind == "" {
		return e
	}
	*count++
	return ParamExpr{Name: "auto" + kind + "_" + strconv.Itoa(*count-1)}
}

// ValueText writes a value with its type as errors of options show it.
func ValueText(value any) string {
	switch v := value.(type) {
	case nil:
		return "NO_VALUE"
	case string:
		return `String("` + v + `")`
	case bool:
		return fmt.Sprintf("Boolean('%t')", v)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return "Double(" + formatFloat(v) + ")"
		}
		return fmt.Sprintf("Double(%e)", v)
	case int, int8, int16, int32, int64:
		return fmt.Sprintf("Long(%d)", v)
	case []any:
		items := make([]string, len(v))
		for i, item := range v {
			items[i] = ValueText(item)
		}
		return "List{" + strings.Join(items, ", ") + "}"
	case map[string]any:
		entries := make([]string, 0, len(v))
		for _, key := range slices.Sorted(maps.Keys(v)) {
			entries = append(entries, key+" -> "+ValueText(v[key]))
		}
		return "Map{" + strings.Join(entries, ", ") + "}"
	case *graph.Node:
		return fmt.Sprintf("(%d)", v.ID)
	case *graph.Relationship:
		return fmt.Sprintf("-[%d]-", v.ID)
	case PathValue:
		var text strings.Builder
		text.WriteString("Path{")
		for i, entity := range v {
			if i > 0 {
				text.WriteByte('-')
			}
			text.WriteString(strings.Trim(ValueText(entity), "-"))
		}
		return text.String() + "}"
	default:
		return fmt.Sprint(v)
	}
}
