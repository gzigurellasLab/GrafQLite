package cypher

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// explainSchemaCommand describes a schema command that EXPLAIN does not run.
func explainSchemaCommand(c *SchemaCommand, version string) map[string]any {
	what, operator := "INDEX", "Index"
	if c.Constraint {
		what, operator = "CONSTRAINT", "Constraint"
	}
	operator, details := "Create"+operator, c.definition(version)
	if c.Drop {
		operator, details = strings.Replace(operator, "Create", "Drop", 1), strings.TrimLeft(c.Kind+" "+what, " ")+c.nameText()
		if c.Conditional {
			details += " IF EXISTS"
		}
	}
	options := ""
	if c.Options != nil {
		options = " OPTIONS " + optionText(c.Options)
	}
	plan := schemaOperator(operator, details+options)
	if c.Conditional && !c.Drop {
		plan["children"] = []any{schemaOperator("DoNothingIfExists("+what+")", details)}
	}
	args := plan["args"].(map[string]any)
	args["planner"], args["planner-impl"] = "ADMINISTRATION", "ADMINISTRATION"
	args["runtime"], args["runtime-impl"] = "SCHEMA", "SCHEMA"
	args["version"] = "CYPHER " + version
	return plan
}

// AdministrationPlan describes a command that the server runs, not the engine.
func AdministrationPlan(version string) map[string]any {
	return map[string]any{
		"operatorType": "AdministrationCommand@system", "identifiers": []any{}, "children": []any{},
		"args": map[string]any{
			"planner": "ADMINISTRATION", "planner-impl": "ADMINISTRATION",
			"runtime": "SYSTEM", "runtime-impl": "SYSTEM",
			"version": "CYPHER " + cmp.Or(version, "5"),
		},
	}
}

func schemaOperator(name, details string) map[string]any {
	return map[string]any{
		"operatorType": name, "args": map[string]any{"Details": details}, "identifiers": []any{}, "children": []any{},
	}
}

func (c *SchemaCommand) nameText() string {
	switch {
	case c.NameParameter != "":
		return " $" + c.NameParameter
	case c.Named:
		return " " + neo4jQuoteIdentifier(c.Name)
	}
	return ""
}

// definition writes what the command creates, without its options.
func (c *SchemaCommand) definition(version string) string {
	if c.Constraint {
		return "CONSTRAINT" + c.nameText() + " FOR " + c.requirement(c.Variable, version)
	}
	variable := ""
	if c.Kind == "LOOKUP" {
		variable = "n"
		if c.Relationship {
			variable = "r"
		}
	}
	return c.Kind + " INDEX" + c.nameText() + " FOR " + c.schema(variable, "")
}

// schema writes the pattern of an index and its properties, with the variable
// of each. A property without a variable has no dot.
func (c *SchemaCommand) schema(entity, owner string) string {
	if c.Kind != "LOOKUP" {
		entity += ":" + quoteNames(c.Tokens, "|")
	}
	text, function := "("+entity+") ON ", "labels"
	if c.Relationship {
		text, function = "()-["+entity+"]-() ON ", "type"
	}
	if owner != "" {
		owner += "."
	}
	properties := make([]string, len(c.Properties))
	for i, property := range c.Properties {
		properties[i] = owner + neo4jQuoteIdentifier(property)
	}
	filters := make([]string, len(c.FilterProperties))
	for i, property := range c.FilterProperties {
		filters[i] = owner + neo4jQuoteIdentifier(property)
	}
	switch c.Kind {
	case "LOOKUP":
		return text + "EACH " + function + "(" + entity + ")"
	case "FULLTEXT":
		return text + "EACH [" + strings.Join(properties, ", ") + "]"
	}
	text += "(" + strings.Join(properties, ", ") + ")"
	if len(filters) != 0 {
		text += " WITH [" + strings.Join(filters, ", ") + "]"
	}
	return text
}

// requirement writes the pattern of a constraint and what it requires.
func (c *SchemaCommand) requirement(variable, version string) string {
	variable = neo4jQuoteIdentifier(variable)
	pattern, kind := variable+":"+quoteNames(c.Tokens, "|"), c.Kind
	if c.Relationship {
		pattern = "()-[" + pattern + "]-()"
	} else {
		pattern = "(" + pattern + ")"
	}
	switch {
	case kind == "TYPED":
		kind = ":: " + c.PropertyType
	case kind == "KEY" && version != "25" && c.Relationship:
		kind = "RELATIONSHIP KEY"
	case kind == "KEY" && version != "25":
		kind = "NODE KEY"
	}
	properties := make([]string, len(c.Properties))
	for i, property := range c.Properties {
		properties[i] = variable + "." + neo4jQuoteIdentifier(property)
	}
	return pattern + " REQUIRE (" + strings.Join(properties, ", ") + ") IS " + kind
}

func quoteNames(names []string, separator string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = neo4jQuoteIdentifier(name)
	}
	return strings.Join(quoted, separator)
}

// optionText writes an option of a schema command as the query has it.
func optionText(e Expr) string {
	switch v := e.(type) {
	case LitExpr:
		return OptionValueText(v.Val)
	case ListExpr:
		items := make([]string, len(v.Elems))
		for i, item := range v.Elems {
			items[i] = optionText(item)
		}
		return "[" + strings.Join(items, ", ") + "]"
	case MapExpr:
		entries := make([]string, len(v.Keys))
		for i, key := range v.Keys {
			entries[i] = neo4jQuoteIdentifier(key) + ": " + optionText(v.Vals[i])
		}
		return "{" + strings.Join(entries, ", ") + "}"
	default:
		return exprText(e)
	}
}

// OptionValueText writes the value of an option for an error message.
func OptionValueText(value any) string {
	switch v := value.(type) {
	case nil:
		return "<null>"
	case string:
		return `"` + v + `"`
	case float64:
		return formatFloat(v)
	case []any:
		items := make([]string, len(v))
		for i, item := range v {
			items[i] = OptionValueText(item)
		}
		return "[" + strings.Join(items, ", ") + "]"
	case map[string]any:
		entries := make([]string, 0, len(v))
		for _, key := range slices.Sorted(maps.Keys(v)) {
			entries = append(entries, key+": "+OptionValueText(v[key]))
		}
		return "{" + strings.Join(entries, ", ") + "}"
	case *graph.Node:
		return fmt.Sprintf("(id=%d)", v.ID)
	case *graph.Relationship:
		return fmt.Sprintf("-[id=%d]-", v.ID)
	case PathValue:
		var text strings.Builder
		for i, entity := range v {
			relationship, ok := entity.(*graph.Relationship)
			if !ok {
				text.WriteString(OptionValueText(entity))
				continue
			}
			arrow := OptionValueText(relationship)
			if from, ok := v[i-1].(*graph.Node); ok && from.ID == relationship.Start {
				text.WriteString(arrow + ">")
			} else {
				text.WriteString("<" + arrow)
			}
		}
		return text.String()
	default:
		return fmt.Sprint(v)
	}
}
