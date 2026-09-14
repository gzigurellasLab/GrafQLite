package cypher

import (
	"fmt"
	"strings"
)

// colName returns the column name for a RETURN/WITH item.
func colName(item ReturnItem) string {
	if item.Alias != "" {
		return item.Alias
	}
	return exprText(item.Expr)
}

// exprText renders an expression to a human-readable form used as a default
// RETURN column name.
func exprText(e Expr) string {
	switch v := e.(type) {
	case LitExpr:
		return fmt.Sprintf("%v", v.Val)
	case ParamExpr:
		return "$" + v.Name
	case StarExpr:
		return "*"
	case VarExpr:
		return v.Name
	case PropExpr:
		return exprText(v.Target) + "." + v.Key
	case IndexExpr:
		return exprText(v.Target) + "[" + exprText(v.Index) + "]"
	case SliceExpr:
		from, to := "", ""
		if v.From != nil {
			from = exprText(v.From)
		}
		if v.To != nil {
			to = exprText(v.To)
		}
		return exprText(v.Target) + "[" + from + ".." + to + "]"
	case ListExpr:
		parts := make([]string, len(v.Elems))
		for i := range v.Elems {
			parts[i] = exprText(v.Elems[i])
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case MapExpr:
		parts := make([]string, len(v.Keys))
		for i := range v.Keys {
			parts[i] = v.Keys[i] + ": " + exprText(v.Vals[i])
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case MapProjectionExpr:
		parts := make([]string, len(v.Entries))
		for i, entry := range v.Entries {
			switch {
			case entry.All:
				parts[i] = ".*"
			case entry.Shorthand:
				parts[i] = "." + entry.Key
			default:
				parts[i] = entry.Key + ": " + exprText(entry.Expr)
			}
		}
		return exprText(v.Source) + "{" + strings.Join(parts, ", ") + "}"
	case ListCompExpr:
		s := "[" + v.Var + " IN " + exprText(v.In)
		if v.Where != nil {
			s += " WHERE " + exprText(v.Where)
		}
		if v.Result != nil {
			s += " | " + exprText(v.Result)
		}
		return s + "]"
	case PatternCompExpr:
		return "[pattern]"
	case CaseExpr:
		s := "CASE"
		if v.Operand != nil {
			s += " " + exprText(v.Operand)
		}
		for _, w := range v.Whens {
			s += " WHEN " + exprText(w.When) + " THEN " + exprText(w.Then)
		}
		if v.Else != nil {
			s += " ELSE " + exprText(v.Else)
		}
		return s + " END"
	case BinExpr:
		if v.Op == "IS NULL" || v.Op == "IS NOT NULL" {
			return "(" + exprText(v.L) + " " + v.Op + ")"
		}
		return "(" + exprText(v.L) + " " + v.Op + " " + exprText(v.R) + ")"
	case UnExpr:
		if v.Op == "NOT" {
			return "NOT " + exprText(v.X)
		}
		return v.Op + exprText(v.X)
	case CallExpr:
		if v.Star {
			return v.Name + "(*)"
		}
		args := make([]string, len(v.Args))
		for i := range v.Args {
			args[i] = exprText(v.Args[i])
		}
		prefix := v.Name + "("
		if v.Distinct {
			prefix += "DISTINCT "
		}
		return prefix + strings.Join(args, ", ") + ")"
	case ExistsExpr:
		return "exists(" + exprText(v.Arg) + ")"
	case PredCallExpr:
		s := v.Name + "(" + v.Var + " IN " + exprText(v.List)
		if v.Where != nil {
			s += " WHERE " + exprText(v.Where)
		}
		return s + ")"
	case HasLabelExpr:
		return v.Var + ":" + strings.Join(v.Labels, ":")
	case PatternExpr:
		return "[pattern predicate]"
	case ReduceExpr:
		return "reduce(" + v.AccVar + " = " + exprText(v.Init) + ", " + v.ListVar + " IN " +
			exprText(v.List) + " | " + exprText(v.Body) + ")"
	}
	return "?"
}
