package cypher

import "strings"

// WriteSchemaTokens describes schema tokens introduced or written by a query.
// It is intentionally syntax-derived: callers use it for authorization before
// executing the query, so it never evaluates expressions or parameters.
type WriteSchemaTokens struct {
	Labels                  []string
	Types                   []string
	Properties              []string
	DynamicLabelExpressions []Expr
	DynamicTypeExpressions  []Expr
	DynamicPropertyKey      bool
	DynamicLabelOrType      bool
}

// WriteTokens returns the labels, relationship types, and statically known
// property keys touched by write clauses. MATCH-only patterns are excluded.
// Dynamic property keys are reported conservatively because an editor cannot
// prove that the key already exists without evaluating the query.
func WriteTokens(q *Query) WriteSchemaTokens {
	var out WriteSchemaTokens
	if q == nil {
		return out
	}
	for _, clause := range q.Clauses {
		switch c := clause.(type) {
		case CreateClause:
			for _, p := range c.Patterns {
				collectPatternTokens(&out, p)
			}
		case MergeClause:
			collectPatternTokens(&out, c.Pattern)
			collectSetTokens(&out, c.OnMatch)
			collectSetTokens(&out, c.OnCreate)
		case SetClause:
			collectSetTokens(&out, c.Items)
		case CallClause:
			collectCallTokens(&out, c)
		case ForeachClause:
			collectClauseTokens(&out, c.Updates)
		case SubqueryClause:
			collectClauseTokens(&out, c.Clauses)
		}
	}
	if q.UnionLeft != nil {
		other := WriteTokens(q.UnionLeft)
		appendUnique(&out.Labels, other.Labels...)
		appendUnique(&out.Types, other.Types...)
		appendUnique(&out.Properties, other.Properties...)
		out.DynamicLabelExpressions = append(out.DynamicLabelExpressions, other.DynamicLabelExpressions...)
		out.DynamicTypeExpressions = append(out.DynamicTypeExpressions, other.DynamicTypeExpressions...)
		out.DynamicPropertyKey = out.DynamicPropertyKey || other.DynamicPropertyKey
		out.DynamicLabelOrType = out.DynamicLabelOrType || other.DynamicLabelOrType
	}
	if q.Union != nil {
		other := WriteTokens(q.Union)
		appendUnique(&out.Labels, other.Labels...)
		appendUnique(&out.Types, other.Types...)
		appendUnique(&out.Properties, other.Properties...)
		out.DynamicLabelExpressions = append(out.DynamicLabelExpressions, other.DynamicLabelExpressions...)
		out.DynamicTypeExpressions = append(out.DynamicTypeExpressions, other.DynamicTypeExpressions...)
		out.DynamicPropertyKey = out.DynamicPropertyKey || other.DynamicPropertyKey
		out.DynamicLabelOrType = out.DynamicLabelOrType || other.DynamicLabelOrType
	}
	return out
}

func collectClauseTokens(out *WriteSchemaTokens, clauses []Clause) {
	for _, clause := range clauses {
		switch c := clause.(type) {
		case CreateClause:
			for _, p := range c.Patterns {
				collectPatternTokens(out, p)
			}
		case MergeClause:
			collectPatternTokens(out, c.Pattern)
			collectSetTokens(out, c.OnMatch)
			collectSetTokens(out, c.OnCreate)
		case SetClause:
			collectSetTokens(out, c.Items)
		case CallClause:
			collectCallTokens(out, c)
		case ForeachClause:
			collectClauseTokens(out, c.Updates)
		case UnionClause:
			for _, part := range c.Parts() {
				collectClauseTokens(out, part.Clauses)
			}
		case SubqueryClause:
			collectClauseTokens(out, c.Clauses)
		}
	}
}

// collectCallTokens finds the names that db.createLabel and its siblings create.
func collectCallTokens(out *WriteSchemaTokens, call CallClause) {
	var names *[]string
	switch strings.ToLower(call.Proc) {
	case "db.createlabel":
		names = &out.Labels
	case "db.createrelationshiptype":
		names = &out.Types
	case "db.createproperty":
		names = &out.Properties
	default:
		return
	}
	if len(call.Args) == 1 {
		if value, constant, err := EvaluateConstantExpression(call.Args[0], nil); err == nil && constant {
			if name, ok := value.(string); ok {
				appendUnique(names, name)
				return
			}
		}
	}
	out.DynamicLabelOrType = true
}

func collectPatternTokens(out *WriteSchemaTokens, pattern Pattern) {
	if pattern.Quantified != nil {
		collectPatternTokens(out, pattern.Quantified.Pattern)
		return
	}
	for _, elem := range pattern.Elements {
		switch e := elem.(type) {
		case NodeElem:
			appendUnique(&out.Labels, e.Labels...)
			appendDynamicExpressions(&out.DynamicLabelExpressions, &out.DynamicLabelOrType, e.DynamicLabels)
			collectLabelExprTokens(out, e.LabelExpr)
			appendMapKeys(out, e.Props)
			out.DynamicPropertyKey = out.DynamicPropertyKey || e.PropsMap != nil
		case RelElem:
			appendUnique(&out.Types, e.Types...)
			appendDynamicExpressions(&out.DynamicTypeExpressions, &out.DynamicLabelOrType, e.DynamicTypes)
			appendMapKeys(out, e.Props)
			out.DynamicPropertyKey = out.DynamicPropertyKey || e.PropsMap != nil
		}
	}
}

func collectLabelExprTokens(out *WriteSchemaTokens, expr *LabelExpr) {
	if expr == nil {
		return
	}
	switch expr.Op {
	case "name":
		appendUnique(&out.Labels, expr.Name)
	case "dynamic":
		appendDynamicExpressions(&out.DynamicLabelExpressions, &out.DynamicLabelOrType, []Expr{expr.Dynamic})
	default:
		collectLabelExprTokens(out, expr.Left)
		collectLabelExprTokens(out, expr.Right)
	}
}

func collectSetTokens(out *WriteSchemaTokens, items []SetItem) {
	for _, item := range items {
		switch item.Kind {
		case SetAddLabels:
			appendUnique(&out.Labels, item.Labels...)
			appendDynamicExpressions(&out.DynamicLabelExpressions, &out.DynamicLabelOrType, item.DynamicLabels)
		case SetProp:
			if item.Key != "" {
				appendUnique(&out.Properties, item.Key)
			} else {
				out.DynamicPropertyKey = true
			}
		case SetAllProps, SetMergeProps:
			if m, ok := item.Value.(MapExpr); ok {
				appendUnique(&out.Properties, m.Keys...)
			} else {
				out.DynamicPropertyKey = true
			}
		}
	}
}

func appendDynamicExpressions(out *[]Expr, dynamic *bool, expressions []Expr) {
	if len(expressions) == 0 {
		return
	}
	*dynamic = true
	*out = append(*out, expressions...)
}

func appendMapKeys(out *WriteSchemaTokens, props map[string]Expr) {
	for key := range props {
		appendUnique(&out.Properties, key)
	}
}

func appendUnique(dst *[]string, values ...string) {
	for _, value := range values {
		if value == "" {
			continue
		}
		seen := false
		for _, existing := range *dst {
			if existing == value {
				seen = true
				break
			}
		}
		if !seen {
			*dst = append(*dst, value)
		}
	}
}
