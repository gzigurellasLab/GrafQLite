package cypher

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// typesOfErrors are the types in the order in which Neo4j lists them.
var typesOfErrors = []string{"BOOLEAN", "FLOAT", "INTEGER", "MAP", "NODE", "PATH", "RELATIONSHIP", "POINT", "STRING", "DURATION", "DATE", "TIME", "DATETIME", "VECTOR"}

// propertyOwners are the types of the values that have properties.
var propertyOwners = []string{"MAP", "NODE", "RELATIONSHIP", "POINT", "DURATION", "DATE", "TIME", "DATETIME"}

// typeMismatch is the error about an expression of another type than it needs.
// The role says what the expression is, or is empty for an operand.
func (s *semScope) typeMismatch(expression Expr, role string, accepted []string, actual string) *placedError {
	subject, was := s.mismatch(expression, actual)
	message := subject + ": expected " + s.expectedTypes(accepted, false) + " but was " + was
	return s.wrongType(expression, role, message, accepted, actual)
}

// mismatch returns the start of an error about the type of an expression, and
// the name of the type.
func (s *semScope) mismatch(expression Expr, actual string) (string, string) {
	if parameter, ok := expression.(ParamExpr); ok {
		return "Type mismatch for parameter '" + parameter.Name + "'", parameterTypeName(s.params[parameter.Name])
	}
	return "Type mismatch", s.actualType(actual, false)
}

// indexMismatch is the error about an index or a key of the wrong type.
func (s *semScope) indexMismatch(index Expr, role, accepted, actual string) error {
	subject, was := s.mismatch(index, actual)
	message := fmt.Sprintf("%s: %s must be given as %s, but was %s", subject, role, titleCypherType(accepted), was)
	return s.wrongType(index, role, message, []string{accepted}, actual)
}

func (s *semScope) wrongType(expression Expr, role, message string, accepted []string, actual string) *placedError {
	err := &placedError{place: place{offset: -1}, about: expression, message: message}
	expected, was := s.expectedTypes(accepted, s.isCypher25()), s.actualType(actual, s.isCypher25())
	if role == "" {
		err.code, err.args = "22NB1", []any{expected, was}
	} else {
		err.status, err.code, err.args = "22G03", "22N27", []any{was, role, expected}
	}
	return err
}

// roleOf returns the role of a value that is not an operand: a variable is
// named, and other expressions are not.
func roleOf(expression Expr) string {
	if variable, ok := expression.(VarExpr); ok {
		return "`" + variable.Name + "`"
	}
	return ""
}

func (s *semScope) expectedTypes(accepted []string, inStatus bool) string {
	order := func(typ string) int {
		if i := slices.Index(typesOfErrors, typ); i >= 0 {
			return i
		}
		return len(typesOfErrors)
	}
	accepted = slices.Clone(accepted)
	slices.SortStableFunc(accepted, func(a, b string) int { return order(a) - order(b) })
	var names []string
	for _, typ := range accepted {
		switch {
		case typ == "VECTOR" && !s.isCypher25() && len(accepted) > 1: // Cypher 5 of Neo4j has no vectors
		case typ == "TIME" && inStatus:
			names = append(names, "ZONED TIME", "LOCAL TIME")
		case typ == "TIME":
			names = append(names, "Time", "LocalTime")
		case typ == "DATETIME" && inStatus:
			names = append(names, "LOCAL DATETIME", "ZONED DATETIME")
		case typ == "DATETIME":
			names = append(names, "LocalDateTime", "DateTime")
		case typ == "LIST<ANY>" && inStatus:
			names = append(names, "LIST")
		case inStatus:
			names = append(names, typ)
		case typ == "LIST<INTEGER | FLOAT>":
			names = append(names, "List<Float>", "List<Integer>", "List<Number>")
		default:
			names = append(names, titleCypherType(typ))
		}
	}
	return joinWithOr(names)
}

func (s *semScope) actualType(typ string, inStatus bool) string {
	switch {
	case typ == typeOfProperty && inStatus:
		return "ANY"
	case typ == typeOfProperty:
		names := []string{"Boolean", "Float", "Integer", "Number", "Point", "String", "Duration", "Date", "Time", "LocalTime", "LocalDateTime", "DateTime"}
		elements := len(names)
		if s.isCypher25() {
			names = append(names, "Vector")
		}
		for _, name := range names[:elements] {
			names = append(names, "List<"+name+">")
		}
		return joinWithOr(names)
	case typ == "LIST<ANY>" && inStatus:
		return typ
	case typ == "LIST<ANY>":
		return "List<Any>"
	}
	return s.expectedTypes(splitStaticCypherTypeUnion(typ), inStatus)
}

func joinWithOr(names []string) string {
	last := len(names) - 1
	if last < 1 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:last], ", ") + " or " + names[last]
}

// expressionRead is an expression that the parser reads, between two tokens.
type expressionRead struct {
	start, end int
	offset     int // in the query, of its start
	errorAt    int // in the query, of an error about it
	expression Expr
}

// readExpression keeps where an expression is, for locateExpression. It returns
// the expression.
func (p *parser) readExpression(start, at int, expression Expr) Expr {
	if p.expressions != nil {
		read := expressionRead{start, p.pos, p.toks[start].start, p.toks[at].start, expression}
		if !slices.ContainsFunc(*p.expressions, func(other expressionRead) bool { return other.start == read.start && other.end == read.end }) {
			*p.expressions = append(*p.expressions, read)
		}
	}
	return expression
}

// maxLocatedExpressions limits how often locateExpression checks a query again.
const maxLocatedExpressions = 50

// locateExpression finds where the query has the expression that the error is
// about. The syntax tree has no positions. So if the query has the expression
// more than once, this checks the query again with parameters in the other
// places.
func (e *placedError) locateExpression(src string, check func([]token) error) {
	tokens, err := lex(src)
	if err != nil {
		return
	}
	reads := []expressionRead{}
	if _, err := readTokens(src, tokens, &reads); err != nil {
		return
	}
	reads = slices.DeleteFunc(reads, func(read expressionRead) bool { return !reflect.DeepEqual(read.expression, e.about) })
	slices.SortFunc(reads, func(a, b expressionRead) int { return a.start - b.start })
	if len(reads) == 0 || len(reads) > maxLocatedExpressions {
		return
	}
	checkWithout := func(replaced func(int) bool) error {
		var others []token
		next := 0
		for i, read := range reads {
			if replaced(i) && read.start >= next {
				others = append(others, tokens[next:read.start]...)
				unknown := token{kind: tParam, text: "\x00", quoted: true, start: tokens[read.start].start, end: tokens[read.end-1].end}
				if tokens[read.start].kind == tDynamic {
					unknown = tokens[read.start]
					unknown.text = "$`\x00`"
				}
				others = append(others, unknown)
				next = read.end
			}
		}
		return check(append(others, tokens[next:]...))
	}
	found := 0
	if len(reads) > 1 {
		places := make([]int, len(reads))
		for i := range places {
			places[i] = i
		}
		found = slices.IndexFunc(places, func(i int) bool {
			same, ok := checkWithout(func(j int) bool { return j != i }).(*placedError)
			return ok && same.message == e.message && reflect.DeepEqual(same.about, e.about)
		})
		if found < 0 { // the query needs the expression elsewhere, as in WITH x WHERE x
			needed := slices.DeleteFunc(places, func(i int) bool {
				return checkWithout(func(j int) bool { return j == i }) != nil
			})
			switch {
			case len(needed) == 0:
				found = 0
			case e.last:
				found = needed[len(needed)-1]
			default:
				found = needed[0]
			}
		}
	}
	e.text, e.offset = src, reads[found].errorAt
	if e.fromStart {
		e.offset = reads[found].offset
	}
	if e.code == "42I26" { // at the colon or IS
		e.offset = tokens[labelTest(tokens, reads[found].start)].start
	}
}
