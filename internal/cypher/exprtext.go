package cypher

import (
	"fmt"
	"strings"
)

// colName returns the column name for a RETURN/WITH item: its alias, the name
// of a variable, or the expression as it is written in the query.
func colName(item ReturnItem) string {
	if _, variable := item.Expr.(VarExpr); item.Alias != "" || variable || item.Text == "" {
		return colKey(item)
	}
	return item.Text
}

// colKey returns a name for a RETURN/WITH item that does not depend on how its
// expression is spelled, so that other clauses can refer to it.
func colKey(item ReturnItem) string {
	if item.Alias != "" {
		return item.Alias
	}
	return exprText(item.Expr)
}

// exprText renders an expression to a human-readable form.
func exprText(e Expr) string {
	switch v := e.(type) {
	case LitExpr:
		return fmt.Sprintf("%v", v.Val)
	case ParamExpr:
		return "$" + v.Name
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
	case MapCompExpr:
		s := "{" + v.ValueVar + " IN " + exprText(v.In)
		if v.KeyVar != "" {
			s = "{" + v.KeyVar + ": " + v.ValueVar + " IN " + exprText(v.In)
		}
		if v.Where != nil {
			s += " WHERE " + exprText(v.Where)
		}
		return s + " | " + exprText(v.Key) + ": " + exprText(v.Value) + "}"
	case PatternCompExpr:
		if v.Pattern.ShortestPath != "" {
			return v.Pattern.ShortestPath + "(pattern)"
		}
		return "[pattern]"
	case CaseExpr:
		s := "CASE"
		if v.Operand != nil {
			s += " " + exprText(v.Operand)
		}
		for _, w := range v.Whens {
			if len(w.Comparisons) > 0 {
				parts := make([]string, len(w.Comparisons))
				for index, comparison := range w.Comparisons {
					parts[index] = caseComparatorText(comparison)
				}
				s += " WHEN " + strings.Join(parts, ", ")
			} else if w.NormalizationPredicate {
				s += " WHEN IS "
				if w.NormalizationNot {
					s += "NOT "
				}
				if w.NormalizationForm != "" && w.NormalizationForm != "NFC" {
					s += w.NormalizationForm + " "
				}
				s += "NORMALIZED"
			} else if w.Labeled != nil {
				s += " WHEN IS "
				if w.LabeledNot {
					s += "NOT "
				}
				s += "LABELED " + labelExprText(*w.Labeled)
			} else {
				s += " WHEN " + exprText(w.When)
			}
			s += " THEN " + exprText(w.Then)
		}
		if v.Else != nil {
			s += " ELSE " + exprText(v.Else)
		}
		return s + " END"
	case BinExpr:
		if strings.HasPrefix(v.Op, "IS ") && v.R == nil {
			if v.Op == "IS NORMALIZED" || v.Op == "IS NOT NORMALIZED" {
				form := v.NormalizationForm
				if form == "" || form == "NFC" {
					return "(" + exprText(v.L) + " " + v.Op + ")"
				}
				prefix := "IS "
				if v.Op == "IS NOT NORMALIZED" {
					prefix = "IS NOT "
				}
				return "(" + exprText(v.L) + " " + prefix + form + " NORMALIZED)"
			}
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
		if v.Name == pathValue {
			return "PATH [" + strings.Join(args, ", ") + "]"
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
	case TypePredicate:
		not := ""
		if v.Not {
			not = " NOT"
		}
		return "(" + exprText(v.Value) + " IS" + not + " :: " + v.Type.String() + ")"
	case LabeledExpr:
		not := ""
		if v.Not {
			not = " NOT"
		}
		return "(" + exprText(v.Value) + " IS" + not + " LABELED " + labelExprText(v.Expr) + ")"
	case PatternExpr:
		return "[pattern predicate]"
	case ReduceExpr:
		return "reduce(" + v.AccVar + " = " + exprText(v.Init) + ", " + v.ListVar + " IN " +
			exprText(v.List) + " | " + exprText(v.Body) + ")"
	case AllReduceExpr:
		return "allReduce(" + v.AccVar + " = " + exprText(v.Init) + ", " + v.ListVar + " IN " +
			exprText(v.List) + " | " + exprText(v.Step) + ", " + exprText(v.Predicate) + ")"
	}
	return "?"
}

func caseComparatorText(comparison CaseComparator) string {
	switch comparison.Op {
	case "IS NULL", "IS NOT NULL":
		return comparison.Op
	case "IS TYPED", "IS NOT TYPED":
		return comparison.Op + " " + comparison.Type.String()
	case "IS LABELED", "IS NOT LABELED":
		return comparison.Op + " " + labelExprText(*comparison.Labeled)
	case "IS NORMALIZED", "IS NOT NORMALIZED":
		text := "IS "
		if comparison.Op == "IS NOT NORMALIZED" {
			text += "NOT "
		}
		if comparison.NormalizationForm != "" && comparison.NormalizationForm != "NFC" {
			text += comparison.NormalizationForm + " "
		}
		return text + "NORMALIZED"
	default:
		return comparison.Op + " " + exprText(comparison.Value)
	}
}

func labelExprText(expr LabelExpr) string {
	switch expr.Op {
	case "name":
		return expr.Name
	case "wildcard":
		return "%"
	case "dynamic":
		if expr.DynamicMode != "" {
			return "$" + expr.DynamicMode + "(" + exprText(expr.Dynamic) + ")"
		}
		return "$(" + exprText(expr.Dynamic) + ")"
	case "not":
		return "!" + labelExprText(*expr.Left)
	case "and", "or":
		separator := "&"
		if expr.Op == "or" {
			separator = "|"
		}
		return "(" + labelExprText(*expr.Left) + separator + labelExprText(*expr.Right) + ")"
	default:
		return "?"
	}
}
