package cypher

import (
	"fmt"
	"sort"
	"strings"
)

// PatternText renders a parsed linear pattern for internal query construction.
// It preserves the semantics needed by access-control selectors while making
// identifiers safe even when the source used escaped names.
func PatternText(pattern Pattern) (string, error) {
	if pattern.Quantified != nil {
		inner, err := PatternText(pattern.Quantified.Pattern)
		if err != nil {
			return "", err
		}
		var out strings.Builder
		if pattern.PathVar != "" {
			out.WriteString(cypherIdentifierText(pattern.PathVar))
			out.WriteString(" = ")
		}
		if pattern.Prefix != nil {
			prefix, err := PatternText(*pattern.Prefix)
			if err != nil {
				return "", err
			}
			out.WriteString(prefix)
			out.WriteString(" ")
		}
		out.WriteString("(")
		out.WriteString(inner)
		if pattern.Quantified.Where != nil {
			out.WriteString(" WHERE ")
			out.WriteString(exprText(pattern.Quantified.Where))
		}
		out.WriteString(")")
		minimum, maximum := pattern.Quantified.Min, pattern.Quantified.Max
		switch {
		case minimum == 1 && maximum < 0:
			out.WriteString("+")
		case minimum <= 0 && maximum < 0:
			out.WriteString("*")
		default:
			out.WriteString("{")
			if minimum >= 0 {
				out.WriteString(fmt.Sprint(minimum))
			}
			out.WriteString(",")
			if maximum >= 0 {
				out.WriteString(fmt.Sprint(maximum))
			}
			out.WriteString("}")
		}
		return wrapSubpathPatternText(pattern, out.String()), nil
	}
	var out strings.Builder
	if pattern.PathVar != "" {
		out.WriteString(cypherIdentifierText(pattern.PathVar))
		out.WriteString(" = ")
	}
	if pattern.Prefix != nil {
		prefix, err := PatternText(*pattern.Prefix)
		if err != nil {
			return "", err
		}
		out.WriteString(prefix)
		out.WriteString(" ")
	}
	for index, element := range pattern.Elements {
		switch value := element.(type) {
		case NodeElem:
			if index%2 != 0 {
				return "", fmt.Errorf("cypher: path pattern does not alternate node and relationship elements")
			}
			out.WriteString("(")
			if value.Var != "" {
				out.WriteString(cypherIdentifierText(value.Var))
			}
			if value.LabelExpr != nil {
				out.WriteString(":")
				out.WriteString(labelExprText(*value.LabelExpr))
			}
			for _, label := range value.Labels {
				out.WriteString(":")
				out.WriteString(cypherIdentifierText(label))
			}
			for _, dynamic := range value.DynamicLabels {
				out.WriteString(":$(")
				out.WriteString(exprText(dynamic))
				out.WriteString(")")
			}
			writePatternProperties(&out, value.Props)
			if value.Where != nil {
				out.WriteString(" WHERE ")
				out.WriteString(exprText(value.Where))
			}
			out.WriteString(")")
		case RelElem:
			if index == 0 || index%2 == 0 {
				return "", fmt.Errorf("cypher: path pattern does not alternate node and relationship elements")
			}
			switch value.Dir {
			case DirIncoming:
				out.WriteString("<-[")
			default:
				out.WriteString("-[")
			}
			if value.Var != "" {
				out.WriteString(cypherIdentifierText(value.Var))
			}
			for index, typ := range value.Types {
				if index == 0 {
					out.WriteString(":")
				} else {
					out.WriteString("|")
				}
				out.WriteString(cypherIdentifierText(typ))
			}
			if expression, ok := relTypeExpression(value); ok {
				out.WriteString(":" + labelExprText(expression))
				value.DynamicTypes = nil
			}
			for _, dynamic := range value.DynamicTypes {
				out.WriteString(":$(")
				out.WriteString(exprText(dynamic))
				out.WriteString(")")
			}
			writePatternProperties(&out, value.Props)
			if value.Where != nil {
				out.WriteString(" WHERE ")
				out.WriteString(exprText(value.Where))
			}
			out.WriteString("]")
			switch value.Dir {
			case DirIncoming:
				out.WriteString("-")
			case DirEither:
				out.WriteString("-")
			default:
				out.WriteString("->")
			}
			if value.VarLength {
				minimum, maximum := value.MinHops, value.MaxHops
				switch {
				case minimum == 1 && maximum < 0:
					out.WriteString("+")
				case minimum <= 0 && maximum < 0:
					out.WriteString("*")
				default:
					out.WriteString("{")
					if minimum >= 0 {
						out.WriteString(fmt.Sprint(minimum))
					}
					out.WriteString(",")
					if maximum >= 0 {
						out.WriteString(fmt.Sprint(maximum))
					}
					out.WriteString("}")
				}
			}
		default:
			return "", fmt.Errorf("cypher: unsupported path pattern element %T", element)
		}
	}
	if len(pattern.Elements) == 0 || len(pattern.Elements)%2 == 0 {
		return "", fmt.Errorf("cypher: path pattern must start and end with a node")
	}
	if pattern.SubpathVar != "" {
		return wrapSubpathPatternText(pattern, out.String()), nil
	}
	if pattern.Where != nil {
		return "(" + out.String() + " WHERE " + exprText(pattern.Where) + ")", nil
	}
	return out.String(), nil
}

func wrapSubpathPatternText(pattern Pattern, body string) string {
	if pattern.SubpathVar == "" {
		return body
	}
	if pattern.PathVar != "" {
		body = strings.TrimPrefix(body, cypherIdentifierText(pattern.PathVar)+" = ")
	}
	var parenthesized strings.Builder
	parenthesized.WriteString("(")
	parenthesized.WriteString(cypherIdentifierText(pattern.SubpathVar))
	parenthesized.WriteString(" = ")
	parenthesized.WriteString(body)
	if pattern.Where != nil {
		parenthesized.WriteString(" WHERE ")
		parenthesized.WriteString(exprText(pattern.Where))
	}
	parenthesized.WriteString(")")
	if pattern.PathVar != "" {
		return cypherIdentifierText(pattern.PathVar) + " = " + parenthesized.String()
	}
	return parenthesized.String()
}

func writePatternProperties(out *strings.Builder, properties map[string]Expr) {
	if len(properties) == 0 {
		return
	}
	keys := make([]string, 0, len(properties))
	for key := range properties {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out.WriteString(" {")
	for index, key := range keys {
		if index > 0 {
			out.WriteString(", ")
		}
		out.WriteString(cypherIdentifierText(key))
		out.WriteString(": ")
		out.WriteString(exprText(properties[key]))
	}
	out.WriteString("}")
}

func cypherIdentifierText(identifier string) string {
	return "`" + strings.ReplaceAll(identifier, "`", "``") + "`"
}
