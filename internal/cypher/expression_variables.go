package cypher

import (
	"maps"
	"reflect"
	"slices"
)

// exprVars returns the distinct names of the variables that the expression
// reads. It leaves out those that the expression declares itself, such as x in
// [x IN list | x], but not those of patterns and subqueries.
func exprVars(expression Expr) []string {
	var names []string
	visitVariables(expression, nil, func(_ Expr, name string) {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	})
	return names
}

// visitVariables calls visit for each variable that the expression reads, from
// left to right: with the variable, or with its property if the expression
// reads one. It leaves out the parts for which skip returns true.
func visitVariables(expression Expr, skip func(Expr) bool, visit func(variable Expr, name string)) {
	v := variableVisitor{skip: skip, visit: visit}
	v.expressions(expression)
}

type variableVisitor struct {
	skip     func(Expr) bool
	visit    func(Expr, string)
	declared map[string]bool
	// enter is called for each pattern and subquery, if it is not nil, in place
	// of visiting its parts.
	enter func(part Expr, declared map[string]bool)
}

func (v variableVisitor) expressions(expressions ...Expr) {
	for _, expression := range expressions {
		if expression != nil && (v.skip == nil || !v.skip(expression)) {
			v.parts(expression)
		}
	}
}

// declaring returns the visitor for the parts that see the declared names.
func (v variableVisitor) declaring(names ...string) variableVisitor {
	v.declared = maps.Clone(v.declared)
	if v.declared == nil {
		v.declared = map[string]bool{}
	}
	for _, name := range names {
		v.declared[name] = true
	}
	return v
}

func (v variableVisitor) variable(expression Expr, name string) {
	if name != "" && !v.declared[name] {
		v.visit(expression, name)
	}
}

func (v variableVisitor) parts(expression Expr) {
	if ok, name := ownerOfProperty(expression); ok {
		if property, isProperty := expression.(PropExpr); isProperty && v.skip != nil && v.skip(property.Target) {
			return
		}
		v.variable(expression, name)
		return
	}
	switch e := expression.(type) {
	case HasLabelExpr:
		v.expressions(VarExpr{Name: e.Var})
	case PropExpr:
		v.expressions(e.Target)
	case IndexExpr:
		v.expressions(e.Target, e.Index)
	case SliceExpr:
		v.expressions(e.Target, e.From, e.To)
	case ListExpr:
		v.expressions(e.Elems...)
	case MapExpr:
		v.expressions(e.Vals...)
	case MapProjectionExpr:
		v.expressions(e.Source)
		for _, entry := range e.Entries {
			v.expressions(entry.Expr)
		}
	case ListCompExpr:
		v.expressions(e.In)
		v.declaring(e.Var).expressions(e.Where, e.Result)
	case MapCompExpr:
		v.expressions(e.In)
		v.declaring(e.KeyVar, e.ValueVar).expressions(e.Where, e.Key, e.Value)
	case PredCallExpr:
		v.expressions(e.List)
		v.declaring(e.Var).expressions(e.Where)
	case ReduceExpr:
		v.expressions(e.Init, e.List)
		v.declaring(e.AccVar, e.ListVar).expressions(e.Body)
	case AllReduceExpr:
		v.expressions(e.Init, e.List)
		v.declaring(e.AccVar, e.ListVar).expressions(e.Step, e.Predicate)
	case CaseExpr:
		v.expressions(e.Operand)
		for _, branch := range e.Whens {
			v.expressions(branch.When)
			for _, comparison := range branch.Comparisons {
				v.expressions(comparison.Value)
			}
			v.expressions(branch.Then)
		}
		v.expressions(e.Else)
	case BinExpr:
		v.expressions(e.L, e.R)
	case UnExpr:
		v.expressions(e.X)
	case CallExpr:
		v.expressions(e.Args...)
	case ExistsExpr:
		v.expressions(e.Arg)
	case TypePredicate:
		v.expressions(e.Value)
	case LabeledExpr:
		v.expressions(e.Value)
	case PatternExpr, PatternCompExpr, SubqueryExpr:
		if v.enter != nil {
			v.enter(expression, v.declared)
			return
		}
		v.syntax(reflect.ValueOf(expression))
	}
}

// syntax visits the names in a pattern or a subquery.
func (v variableVisitor) syntax(value reflect.Value) {
	switch value.Kind() {
	case reflect.Interface, reflect.Pointer:
		if !value.IsNil() {
			v.syntax(value.Elem())
		}
	case reflect.Slice, reflect.Array:
		for i := range value.Len() {
			v.syntax(value.Index(i))
		}
	case reflect.Map:
		for _, key := range value.MapKeys() {
			v.syntax(value.MapIndex(key))
		}
	case reflect.Struct:
		switch value.Type() {
		case reflect.TypeFor[VarExpr]():
			v.expressions(VarExpr{Name: value.FieldByName("Name").String()})
		case reflect.TypeFor[HasLabelExpr](), reflect.TypeFor[NodeElem](), reflect.TypeFor[RelElem]():
			v.expressions(VarExpr{Name: value.FieldByName("Var").String()})
		}
		for i := range value.NumField() {
			v.syntax(value.Field(i))
		}
	}
}
