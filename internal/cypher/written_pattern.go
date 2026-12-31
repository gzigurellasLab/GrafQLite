package cypher

import (
	"cmp"
	"fmt"
)

// writtenPattern has what is wrong with the patterns of a CREATE, INSERT or
// MERGE clause: they have to say exactly what to create. The parser finds it,
// because the syntax tree has no positions.
type writtenPattern struct {
	clause string
	form   error // a form that only selects existing data
	shape  error // a relationship without one type or a direction
}

// labelsRead is where the tokens of a label or type expression are.
type labelsRead struct{ start, end int }

// parseWritten parses the patterns of a clause that creates them.
func (p *parser) parseWritten(clause string, parse func() ([]Pattern, error)) ([]Pattern, writtenPattern, error) {
	before, written := p.written, writtenPattern{clause: clause}
	p.written = &written
	patterns, err := parse()
	p.written = before
	return patterns, written, err
}

func (w *writtenPattern) wrong(err error) {
	if w.form == nil {
		w.form = err
	}
}

// notMatched notes a form of a pattern that is only for MATCH.
func (w *writtenPattern) notMatched(p *parser, first int, form, text string) {
	w.wrong(errorAt(p.sourceOffset(first), "42I04", []any{text, w.clause}, fmt.Sprintf("%s cannot be used in a %s clause, but only in a MATCH clause.", form, w.clause)))
}

func (w *writtenPattern) wrongForm(p *parser, first int, form string) {
	if w != nil {
		w.notMatched(p, first, form, p.src[p.toks[first].start:p.toks[p.pos-1].end])
	}
}

func (w *writtenPattern) wrongQuantifier(p *parser, first int, text string) {
	if w != nil {
		w.notMatched(p, first, "Quantified path patterns", text)
	}
}

func (w *writtenPattern) wrongSelector(p *parser, first int, pattern Pattern) {
	if w == nil {
		return
	}
	selector := "ALL PATHS"
	count := fmt.Sprint(pattern.PathSelectorCount)
	if pattern.PathSelectorCountExpr != nil {
		count = exprText(pattern.PathSelectorCountExpr)
	}
	switch pattern.PathSelector {
	case "ANY":
		selector = "ANY " + count + " PATHS"
	case "ANY_SHORTEST", "SHORTEST":
		selector = "SHORTEST " + count + " PATHS"
	case "ALL_SHORTEST":
		selector = "ALL SHORTEST PATHS"
	case "SHORTEST_GROUPS":
		selector = "SHORTEST " + count + " PATH GROUPS"
	}
	w.notMatched(p, first, "Path selectors such as `"+selector+"`", selector)
}

func (w *writtenPattern) wrongPredicate(kind string, predicate Expr) {
	w.wrong(&placedError{
		place: place{offset: -1}, about: predicate, code: "42I32", args: []any{"a " + w.clause + " clause"},
		message: fmt.Sprintf("%s pattern predicates are not allowed in a %s clause, but only in a MATCH clause or inside a pattern comprehension", kind, w.clause),
	})
}

func (w *writtenPattern) wrongAny(p *parser, at int, kind string) {
	w.wrong(errorAt(p.sourceOffset(at), "42I55", []any{kind, w.clause}, fmt.Sprintf("Dynamic %s using `$any()` are not allowed in CREATE or MERGE.", kind)))
}

func (w *writtenPattern) node(p *parser, node NodeElem, labels labelsRead) {
	if w == nil {
		return
	}
	if node.LabelExpr != nil {
		if _, _, ok := writtenLabels(*node.LabelExpr); !ok && node.LabelExpr.Op == "dynamic" {
			w.wrongAny(p, labels.start, "labels")
		} else if !ok {
			w.wrong(errorAt(p.labelOperator(*node.LabelExpr, labels), "42I30", []any{w.clause},
				fmt.Sprintf("Label expressions in patterns are not allowed in a %s clause, but only in a MATCH clause and in expressions", w.clause)))
		}
	}
	if node.Where != nil {
		w.wrongPredicate("Node", node.Where)
	}
}

// relationship checks one whose tokens start at first, with a quantifier from
// arrow on.
func (w *writtenPattern) relationship(p *parser, relationship RelElem, first, arrow int, types labelsRead) {
	if w == nil {
		return
	}
	text := func(from, to int) string { return p.src[p.toks[from].start:p.toks[to-1].end] }
	if arrow < p.pos {
		w.wrongQuantifier(p, first, "(()"+text(first, arrow)+"())"+text(arrow, p.pos))
		return
	}
	if relationship.Where != nil {
		w.wrongPredicate("Relationship", relationship.Where)
	}
	count, dynamic := len(relationship.Types)+len(relationship.DynamicTypes), len(relationship.DynamicTypes)
	if expression, ok := relTypeExpression(relationship); ok {
		if !labelExprIsAlternatives(expression) {
			w.wrong(errorAt(p.labelOperator(expression, types), "42I35", nil,
				fmt.Sprintf("Relationship type expressions in patterns are not allowed in a %s clause, but only in a MATCH clause", w.clause)))
			return
		}
		count, dynamic = 0, 0
		walkLabelExpression(expression, func(part LabelExpr) {
			switch {
			case part.Op == "dynamic" && part.DynamicMode == "any":
				w.wrongAny(p, types.start, "types")
				fallthrough
			case part.Op == "dynamic":
				dynamic++
				fallthrough
			case part.Op == "name":
				count++
			}
		})
	} else if dynamic == 1 && count == 1 {
		if names, ok := relationship.DynamicTypes[0].(ListExpr); ok {
			count = len(names.Elems)
		}
	}
	var code, message string
	switch {
	case relationship.Dir == DirEither && w.clause != "MERGE":
		code, message = "42I56", "Only directed relationships are supported in "+w.clause
	case relationship.VarLength:
		code, message = "42I41", "Variable length relationships cannot be used in "+w.clause
	case count == 0:
		code, message = "42I14", "Exactly one relationship type must be specified for "+w.clause+". Did you forget to prefix your relationship type with a ':'?"
	case count > 1 && dynamic > 0 && len(relationship.Types) > 0:
		code, message = "42I14", "A single plain relationship type like `:"+relationship.Types[0]+"` must be specified for "+w.clause
	case count > 1:
		code, message = "42I14", "A single relationship type must be specified for "+w.clause
	default:
		return
	}
	w.shape = cmp.Or(w.shape, errorAt(p.sourceOffset(first), code, []any{w.clause}, message))
}

func walkLabelExpression(expression LabelExpr, visit func(LabelExpr)) {
	visit(expression)
	for _, part := range []*LabelExpr{expression.Left, expression.Right} {
		if part != nil {
			walkLabelExpression(*part, visit)
		}
	}
}

// labelOperator returns where the operator of a label expression is, or its
// start if it has none between two parts.
func (p *parser) labelOperator(expression LabelExpr, read labelsRead) sourceOffset {
	at, depth := read.start, 0
	for i := read.start; i < read.end; i++ {
		switch kind := p.toks[i].kind; {
		case kind == tLParen:
			depth++
		case kind == tRParen:
			depth--
		case depth == 0 && (expression.Op == "or" && kind == tPipe || expression.Op == "and" && (kind == tAmp || kind == tColon)):
			at = i
		}
	}
	return p.sourceOffset(at)
}
