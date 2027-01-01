package cypher

import (
	"fmt"
	"slices"
	"strings"
)

// describeWrite returns the operator and the details of a clause that writes.
// bound has the variables of its input.
func describeWrite(clause Clause, bound []string, before []PlanOp) (operator, details string, writes bool) {
	switch c := clause.(type) {
	case CreateClause:
		return "Create", createdText(c.Patterns, bound), true
	case MergeClause:
		details = "CREATE " + createdText([]Pattern{c.Pattern}, bound)
		if len(c.OnMatch) > 0 {
			details += ", ON MATCH SET " + setItemsText(c.OnMatch)
		}
		if len(c.OnCreate) > 0 {
			details += ", ON CREATE SET " + setItemsText(c.OnCreate)
		}
		return "Merge", details, true
	case SetClause:
		return setOperator(c.Items, before), setItemsText(c.Items), true
	case RemoveClause:
		return removeOperator(c.Items), removeItemsText(c.Items), true
	case DeleteClause:
		operator = "Delete"
		if c.Detach {
			operator = "DetachDelete"
		}
		return operator, expressionsText(c.Items), true
	case ForeachClause:
		return "Foreach", foreachText(c, bound), true
	}
	return "", "", false
}

func setOperator(items []SetItem, before []PlanOp) string {
	labels, properties := 0, 0
	for _, item := range items {
		switch item.Kind {
		case SetAddLabels:
			labels++
		case SetProp:
			properties++
		}
	}
	switch {
	case labels == len(items):
		return "SetLabels"
	case len(items) > 1:
		return "SetProperties"
	case properties == 1 && items[0].DynamicKey != nil:
		return "SetDynamicProperty"
	case properties == 1:
		return "SetProperty"
	}
	variable, _ := items[0].Target.(VarExpr)
	switch node, relationship := patternRole(variable.Name, before); {
	case node:
		return "SetNodePropertiesFromMap"
	case relationship:
		return "SetRelationshipPropertiesFromMap"
	}
	return "SetPropertiesFromMap"
}

func removeOperator(items []RemoveItem) string {
	properties := 0
	for _, item := range items {
		if item.RemoveProp {
			properties++
		}
	}
	switch {
	case properties == 0:
		return "RemoveLabels"
	case properties < len(items):
		return "RemoveLabelsOrProperties"
	case len(items) > 1:
		return "SetProperties"
	case items[0].DynamicKey != nil:
		return "SetDynamicProperty"
	}
	return "SetProperty"
}

// patternRole tells whether a variable is a node or a relationship of a
// pattern in the clauses before.
func patternRole(variable string, before []PlanOp) (node, relationship bool) {
	if variable == "" {
		return false, false
	}
	for _, op := range before {
		var patterns []Pattern
		switch c := op.Clause.(type) {
		case MatchClause:
			patterns = c.Patterns
		case CreateClause:
			patterns = c.Patterns
		case MergeClause:
			patterns = []Pattern{c.Pattern}
		}
		for _, pattern := range patterns {
			for _, element := range pattern.Elements {
				switch element := element.(type) {
				case NodeElem:
					node = node || element.Var == variable
				case RelElem:
					relationship = relationship || element.Var == variable
				}
			}
		}
	}
	return node, relationship
}

// createdText writes what patterns create: the new nodes, then the
// relationships. Elements without a variable get a name.
func createdText(patterns []Pattern, bound []string) string {
	known := slices.Clone(bound)
	var nodes, relationships []string
	unnamed := 0
	nameOf := func(variable string) string {
		if variable != "" && !isUnnamed(variable) {
			return neo4jQuoteIdentifier(variable)
		}
		unnamed++
		return fmt.Sprint("anon_", unnamed-1)
	}
	for _, pattern := range patterns {
		names := make([]string, len(pattern.Elements))
		for i, element := range pattern.Elements {
			switch element := element.(type) {
			case NodeElem:
				names[i] = nameOf(element.Var)
				if slices.Contains(known, element.Var) {
					continue
				}
				if element.Var != "" {
					known = append(known, element.Var)
				}
				nodes = append(nodes, "("+names[i]+nodeLabelsText(element)+propertiesText(element.Props, element.PropsMap)+")")
			case RelElem:
				names[i] = nameOf(element.Var)
			}
		}
		for i, element := range pattern.Elements {
			relationship, ok := element.(RelElem)
			if !ok || i+1 >= len(names) {
				continue
			}
			left, right := "-", "-"
			switch relationship.Dir {
			case DirOutgoing:
				right = "->"
			case DirIncoming:
				left = "<-"
			}
			relationships = append(relationships, "("+names[i-1]+")"+left+"["+names[i]+relationshipTypeText(relationship)+
				propertiesText(relationship.Props, relationship.PropsMap)+"]"+right+"("+names[i+1]+")")
		}
	}
	return strings.Join(append(nodes, relationships...), ", ")
}

func nodeLabelsText(node NodeElem) string {
	text := labelListText(node.Labels, node.DynamicLabels)
	if node.LabelExpr != nil {
		text += ":" + labelText(*node.LabelExpr)
	}
	return text
}

func relationshipTypeText(relationship RelElem) string {
	if expression, ok := relTypeExpression(relationship); ok {
		return ":" + labelText(expression)
	}
	return labelListText(relationship.Types, relationship.DynamicTypes)
}

func labelListText(labels []string, dynamic []Expr) string {
	var text strings.Builder
	for _, label := range labels {
		text.WriteString(":" + neo4jQuoteIdentifier(label))
	}
	for _, label := range dynamic {
		text.WriteString(":$(" + filterText(label) + ")")
	}
	return text.String()
}

func propertiesText(properties map[string]Expr, all Expr) string {
	if all != nil {
		return " " + filterText(all)
	}
	if len(properties) == 0 {
		return ""
	}
	parts := make([]string, 0, len(properties))
	for key, value := range properties {
		parts = append(parts, neo4jQuoteIdentifier(key)+": "+filterText(value))
	}
	slices.Sort(parts)
	return " {" + strings.Join(parts, ", ") + "}"
}

func setItemsText(items []SetItem) string {
	parts := make([]string, len(items))
	for i, item := range items {
		target := filterText(item.Target)
		switch item.Kind {
		case SetAddLabels:
			parts[i] = target + labelListText(item.Labels, item.DynamicLabels)
		case SetAllProps:
			parts[i] = target + " = " + filterText(item.Value)
		case SetMergeProps:
			parts[i] = target + " += " + filterText(item.Value)
		default:
			parts[i] = target + propertyKeyText(item.Key, item.DynamicKey) + " = " + filterText(item.Value)
		}
	}
	return strings.Join(parts, ", ")
}

func removeItemsText(items []RemoveItem) string {
	parts := make([]string, len(items))
	for i, item := range items {
		parts[i] = filterText(item.Target)
		if item.RemoveProp {
			parts[i] += propertyKeyText(item.Key, item.DynamicKey) + " = NULL"
		} else {
			parts[i] += labelListText(item.Labels, item.DynamicLabels)
		}
	}
	return strings.Join(parts, ", ")
}

func propertyKeyText(key string, dynamic Expr) string {
	if dynamic != nil {
		return "[" + filterText(dynamic) + "]"
	}
	return "." + neo4jQuoteIdentifier(key)
}

func expressionsText(expressions []Expr) string {
	parts := make([]string, len(expressions))
	for i, expression := range expressions {
		parts[i] = filterText(expression)
	}
	return strings.Join(parts, ", ")
}

func foreachText(c ForeachClause, bound []string) string {
	text := neo4jQuoteIdentifier(c.Var) + " IN " + filterText(c.List)
	inner := append(slices.Clone(bound), c.Var)
	for _, update := range c.Updates {
		text += ", "
		switch update := update.(type) {
		case SetClause:
			text += "SET "
		case RemoveClause:
			text += "SET "
			if removeOperator(update.Items) == "RemoveLabels" {
				text = strings.TrimSuffix(text, "SET ") + "REMOVE "
			}
		case CreateClause:
			text += "CREATE "
		case MergeClause:
			text += "MERGE "
		case DeleteClause:
			if update.Detach {
				text += "DETACH "
			}
			text += "DELETE "
		case ForeachClause:
			text += "FOREACH "
		}
		_, details, _ := describeWrite(update, inner, nil)
		if merge, ok := update.(MergeClause); ok {
			details = strings.TrimPrefix(details, "CREATE ")
			inner = matchBoundVars(inner, []Pattern{merge.Pattern})
		}
		if create, ok := update.(CreateClause); ok {
			inner = matchBoundVars(inner, create.Patterns)
		}
		text += details
	}
	return text
}

// procedureCallText writes a call as CALL db.labels() YIELD label has it in a
// plan: db.labels() :: (label :: STRING).
func procedureCallText(c CallClause) string {
	text := c.Proc + "(" + expressionsText(c.Args) + ") :: ("
	procedure, known := lookupProcedure(c.Proc)
	if !known {
		return text + ")"
	}
	typeOf := make(map[string]string, len(procedure.Outs))
	yields := c.Yields
	for _, out := range procedure.Outs {
		typeOf[out.Name] = out.Type
		if out.Type == "" {
			typeOf[out.Name] = "ANY"
		}
	}
	if len(yields) == 0 && (c.Standalone || c.YieldStar) {
		for _, out := range procedure.Outs {
			yields = append(yields, YieldItem{Col: out.Name})
		}
	}
	columns := make([]string, len(yields))
	for i, yield := range yields {
		name := yield.Alias
		if name == "" {
			name = yield.Col
		}
		columns[i] = neo4jQuoteIdentifier(name) + " :: " + typeOf[yield.Col]
	}
	return text + strings.Join(columns, ", ") + ")"
}
