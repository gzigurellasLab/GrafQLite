package cypher

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// place is where in the text of a query an error is.
type place struct {
	text   string
	offset int
	// elsewhere is set if the text is not from the query, but from a value.
	elsewhere bool
}

func (p place) errorPlace() place { return p }

// placedError is an error of the syntax with its place. Its status is 42001,
// with a cause that has the code and the arguments.
type placedError struct {
	place
	message    string
	code       string
	args       []any
	name       string // the unknown name that the error is about
	status     string // instead of 42001, or the whole status if there is no code
	statusArgs []any
	reason     *gqlstatus.Status // the cause of the cause
	about      Expr              // the expression that the error is about, see locateExpression
	// fromStart is set if the error is at the start of the expression, and not at
	// its operator.
	fromStart bool
	// last is set if the error is about the last one of equal expressions.
	last     bool
	clause   *Clause // the clause that the error is about, see locateClause
	variable string  // the variable that a pattern cannot use, see locateVariable
	use      variablePlace
}

func (e *placedError) Error() string { return "cypher: " + e.message }

// IsInputError reports whether an error is about the text of a query.
func IsInputError(err error) bool {
	return errors.As(err, new(*placedError))
}

func (e *placedError) GQLStatus() *gqlstatus.Status {
	if e.code == "" {
		status := gqlstatus.New(e.status, e.args...)
		status.Position = e.position()
		return status
	}
	status := gqlstatus.New(cmp.Or(e.status, "42001"), e.statusArgs...).Because(e.code, e.args...)
	if e.status != "50N11" { // as in Neo4j, only the message has the place
		status.Position = e.position()
	}
	status.Cause.Position = status.Position
	if e.reason != nil {
		reason := *e.reason
		reason.Position = status.Position
		status.Cause.Cause = &reason
	}
	return status
}

// sourceOffset is a position in the text of a query, plus 1. It is 0 if the
// position is not known.
type sourceOffset int

// sourceOffset returns where the token with the index starts.
func (p *parser) sourceOffset(token int) sourceOffset {
	if p.deprecations == nil { // this parser has only a part of the query
		return 0
	}
	return sourceOffset(p.toks[token].start + 1)
}

// errorAt is an error that the analysis of a query finds at a position.
func errorAt(at sourceOffset, code string, args []any, message string) error {
	return &placedError{place: place{offset: int(at) - 1}, message: message, code: code, args: args}
}

// placeIn completes the place of an error that the analysis or the run of a
// query found.
func placeIn(err error, query string) {
	var placed *placedError
	if !errors.As(err, &placed) {
		return
	}
	if placed.name == "" && placed.text == "" && placed.offset >= 0 {
		placed.text = query
	}
	placed.message = writtenName(placed.message)
	for i, arg := range placed.args {
		if text, isText := arg.(string); isText {
			placed.args[i] = writtenName(text)
		}
	}
}

func (p place) position() map[string]any {
	if p.text == "" {
		return nil // it is in a part of the query that is parsed on its own
	}
	return NotificationPosition(p.text, p.offset)
}

// ErrorPlace returns the place of a syntax error in a statement as messages of
// Neo4j show it: the line, the column, and the line of the query with a mark
// below it. It returns "" and nil if the place is not known.
func ErrorPlace(err error, statement string) (text string, position map[string]any) {
	var located interface{ errorPlace() place }
	if !errors.As(err, &located) {
		return "", nil
	}
	at, ok := located.errorPlace().in(statement)
	if !ok {
		return "", nil
	}
	position = at.position()
	before := at.text[:at.offset]
	if at.offset == len(at.text) { // the last line with a text
		before = strings.TrimSuffix(before, "\n")
	}
	start := strings.LastIndex(before, "\n") + 1
	line, _, _ := strings.Cut(at.text[start:], "\n")
	column := NotificationPosition(at.text[start:], len(before)-start)["offset"].(int64)
	return fmt.Sprintf(" (line %d, column %d (offset: %d))\n\"%s\"\n%s^", position["line"], position["column"], position["offset"],
		strings.TrimRight(line, " \t\r"), strings.Repeat(" ", int(column)+1)), position
}

// in returns the place in a statement. The text of the place can be another
// query that has the end of the statement, as for the RETURN after SHOW.
func (p place) in(statement string) (place, bool) {
	if p.elsewhere || p.text == statement {
		return p, p.text != ""
	}
	// Either of them can be without the blanks and the semicolon at the end.
	isEnd := func(r rune) bool { return isSpace(r) || r == ';' }
	part, whole := strings.TrimRightFunc(p.text, isEnd), strings.TrimRightFunc(statement, isEnd)
	common := 0
	for common < min(len(part), len(whole)) && part[len(part)-common-1] == whole[len(whole)-common-1] {
		common++
	}
	after := len(part) - p.offset
	known := common >= len("WHERE")
	if before := strings.TrimRightFunc(whole[:len(whole)-common], isSpace); common == len(part) && len(before) > len("YIELD") {
		known = known || strings.EqualFold(before[len(before)-len("YIELD"):], "YIELD") // it is all that follows YIELD
	}
	return place{text: statement, offset: min(len(whole)-after, len(statement))}, after <= common && known
}

// mayFollow is what can stand at a position besides what the parser expects
// there, such as an operator after an expression.
type mayFollow struct {
	pos   int
	words []string
}

func (p *parser) follow(words ...string) {
	if p.following.pos != p.pos {
		p.following = mayFollow{pos: p.pos}
	}
	p.following.words = append(p.following.words, words...)
}

// wrongInput is the error for the next token, if only the words can stand there.
// Those that Neo4j writes in quotes have quotes.
func (p *parser) wrongInput(words ...string) error {
	if p.following.pos == p.pos {
		words = slices.Concat(words, p.following.words)
	}
	if p.commaPos == p.pos {
		words = append(slices.Clone(words), "','")
	}
	return p.unexpected(p.joinExpected(words))
}

// unexpected is the error for the next token.
func (p *parser) unexpected(expected string) error {
	t := p.peek()
	input := p.src[t.start:t.end]
	switch t.kind {
	case tArrowR:
		input = "-" // for Neo4j, this is the first of two tokens
	case tDynamic, tParam:
		input = "$"
	}
	if t.kind == tPlus && p.peekN(1).kind == tEq && p.peekN(1).start == t.end {
		input = "+=" // and this is one
	}
	return p.unexpectedAt(t.start, input, expected)
}

func (p *parser) unexpectedAt(offset int, input, expected string) error {
	err := wrongInputAt(offset, input, expected)
	if p.deprecations != nil { // else this parser has only a part of the query
		err.text = p.src
	}
	return err
}

func wrongInputAt(offset int, input, expected string) *placedError {
	return &placedError{
		place:   place{offset: offset},
		message: fmt.Sprintf("Invalid input '%s': expected %s", input, expected),
		code:    "42I06",
		args:    []any{input, expected},
	}
}

func (p *parser) joinExpected(words []string) string {
	words = slices.Clone(words)
	slices.SortFunc(words, func(a, b string) int {
		return cmp.Or(cmp.Compare(p.expectedRank(a), p.expectedRank(b)), cmp.Compare(sortedWord(a), sortedWord(b)), cmp.Compare(strings.Count(a, " "), strings.Count(b, " ")), cmp.Compare(a, b))
	})
	words = slices.Compact(words)
	last := len(words) - 1
	if last <= 0 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:last], ", ") + " or " + words[last]
}

// expectedRank sorts descriptions before words, and numbers after them.
func (p *parser) expectedRank(word string) int {
	switch {
	case word == "an identifier":
		return 2
	case word == "'FOREACH'" && p.cypherVersion != "25":
		return 2
	case strings.HasPrefix(word, "'"):
		return 3
	case word == "<EOF>" || strings.HasSuffix(word, "integer value"):
		return 4
	}
	return 0
}

// sortedWord is the word that a keyword of several words is sorted by.
func sortedWord(word string) string {
	if !strings.HasPrefix(word, "'") {
		return word
	}
	return strings.TrimPrefix(word[strings.LastIndex(word, " ")+1:], "'")
}

func quotedWords(list string) []string {
	words := strings.Split(list, ",")
	for i, word := range words {
		words[i] = "'" + word + "'"
	}
	return words
}

var (
	clauseWords = quotedWords("CALL,CREATE,DELETE,DETACH,FINISH,FOREACH,INSERT,LIMIT,LOAD CSV,MATCH,MERGE,NODETACH,OFFSET,OPTIONAL,ORDER BY,REMOVE,RETURN,SET,SKIP,UNWIND,USE,WITH")
	newClauses  = quotedWords("FILTER,FOR,LET,SHOW,TERMINATE")
	adminWords  = quotedWords("ALTER,DEALLOCATE,DENY,DROP,DRYRUN,ENABLE SERVER,GRANT,REALLOCATE,RENAME,REVOKE,SHOW,START DATABASE,STOP DATABASE,TERMINATE")
)

// clauses returns the words that a clause can start with.
func (p *parser) clauses() []string {
	if p.cypherVersion == "25" {
		return slices.Concat(clauseWords, newClauses)
	}
	return clauseWords
}

// statements returns the words that a statement can start with.
func (p *parser) statements() []string {
	if p.cypherVersion == "25" {
		return slices.Concat(p.clauses(), adminWords, quotedWords("WHEN,{"))
	}
	return slices.Concat(p.clauses(), adminWords, quotedWords("USING PERIODIC COMMIT"))
}

// followClause notes what can come after a complete clause.
func (p *parser) followClause() {
	p.follow(p.clauses()...)
	p.follow("'UNION'")
	if p.cypherVersion == "25" {
		p.follow("'NEXT'")
	}
}

// wrongClause is the error for a token that does not start a clause. It is
// the first of a query, or of a part of one, or comes after a clause.
func (p *parser) wrongClause(first, wholeQuery bool) error {
	switch {
	case first && wholeQuery:
		if err := p.incompleteCommand(); err != nil {
			return err
		}
		return p.wrongInput(p.statements()...)
	case first && p.cypherVersion == "25":
		return p.wrongInput(append(p.clauses(), "'{'")...)
	case first:
		return p.wrongInput(p.clauses()...)
	}
	p.followClause()
	return p.wrongInput("<EOF>")
}

// relationshipStart is what Neo4j expects after the first "-" of a relationship.
func (p *parser) relationshipStart() string {
	if p.cypherVersion == "25" {
		return "'-' or '['"
	}
	return "'-'"
}
