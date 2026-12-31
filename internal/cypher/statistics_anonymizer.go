package cypher

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// commandWords are the words of Cypher that the lexer reads as names. The
// anonymizer replaces every other name, so a word that is missing here is
// hidden too, never the other way round.
var commandWords = wordSet(`
	acyclic allreduce analyzer assert boolean both btree cast collect concurrent count database databases date datetime
	default different duration each edge else exist existence extract false finish float for functions graph group
	index indexes infinity int integer key label labels leading list local lookup map nan nfc nfd nfkc nfkd node nodes
	nothing null options path paths point populated procedures property range relationship relationships replace require
	required row rows scalar schema score seconds settings signed string text time timestamp trailing transaction trim
	type typed unique user using value varchar vector without zoned`)

func wordSet(words string) map[string]bool {
	set := map[string]bool{}
	for _, word := range strings.Fields(words) {
		set[word] = true
	}
	return set
}

// queryAnonymizer replaces the names and strings of one query.
type queryAnonymizer struct {
	anonymizer
	tokens                      []token
	variables, unknown, options []string
	braces                      []bool // of the open brackets, whether they are of a map
	inLabels                    bool   // after a colon, inside of a label expression
	depth                       int    // of the parentheses in the label expression
}

// query returns the text of a query with a number for each name. A string only
// shows its length.
func (a anonymizer) query(source string) string {
	tokens, err := lex(source)
	if err != nil {
		return "UNKNOWN"
	}
	q := queryAnonymizer{anonymizer: a, tokens: tokens[:len(tokens)-1]}
	var text strings.Builder
	end := 0
	for i := 0; i < len(q.tokens); {
		next := q.tokens[i]
		if i > 0 && next.start > end {
			text.WriteByte(' ')
		}
		replaced, used := q.replace(source, i)
		text.WriteString(replaced)
		i += used
		end = q.tokens[i-1].end
	}
	return text.String()
}

func (q *queryAnonymizer) kind(i int) tokKind {
	if i < 0 || i >= len(q.tokens) {
		return tEOF
	}
	return q.tokens[i].kind
}

func (q *queryAnonymizer) isName(i int) bool {
	return q.kind(i) == tIdent || q.kind(i) == tKeyword
}

// replace returns the text for the token i, and how many tokens it stands for.
func (q *queryAnonymizer) replace(source string, i int) (string, int) {
	current := q.tokens[i]
	written := source[current.start:current.end]
	switch current.kind {
	case tString, tInterpolatedString:
		text, _ := current.val.(string)
		if text == "" {
			text = current.text
		}
		return `"string[` + strconv.Itoa(utf8.RuneCountInString(text)) + `]"`, 1
	case tParam:
		return "$" + numbered("param", &q.options, written), 1
	case tIdent, tKeyword:
		return q.name(i, written)
	}
	q.followBrackets(i)
	return written, 1
}

// followBrackets notes where maps and label expressions start and end.
func (q *queryAnonymizer) followBrackets(i int) {
	switch q.kind(i) {
	case tLParen, tLBracket, tLBrace:
		if q.inLabels && q.kind(i) == tLParen {
			q.depth++
			return
		}
		q.inLabels = false
		isMap := q.kind(i) == tLBrace && q.isName(i+1) && q.kind(i+2) == tColon
		q.braces = append(q.braces, isMap)
	case tRParen, tRBracket, tRBrace:
		if q.inLabels && q.depth > 0 {
			q.depth--
			return
		}
		q.inLabels = false
		if len(q.braces) > 0 {
			q.braces = q.braces[:len(q.braces)-1]
		}
	case tColon:
		if !q.isMapKey(i - 1) {
			q.inLabels, q.depth = true, 0
		}
	case tPipe, tAmp, tBang, tPercent:
	default:
		q.inLabels = false
	}
}

func (q *queryAnonymizer) isMapKey(i int) bool {
	inMap := len(q.braces) > 0 && q.braces[len(q.braces)-1]
	return inMap && q.kind(i+1) == tColon && (q.kind(i-1) == tLBrace || q.kind(i-1) == tComma)
}

func (q *queryAnonymizer) name(i int, written string) (string, int) {
	current := q.tokens[i]
	name := current.text
	if q.kind(i-1) == tDot || q.isMapKey(i) {
		q.inLabels = false
		return q.known("p", q.properties, name), 1
	}
	if q.inLabels && slices.Contains([]tokKind{tColon, tPipe, tAmp, tBang, tLParen}, q.kind(i-1)) {
		if slices.Contains(q.types, name) && !slices.Contains(q.labels, name) {
			return q.known("R", q.types, name), 1
		}
		return q.known("L", q.labels, name), 1
	}
	q.inLabels = false
	if used := q.callable(i); used > 0 {
		return written + joined(q.tokens[i+1:i+used]), used
	}
	word := strings.ToLower(written)
	if !current.quoted && (keywords[word] || commandWords[word] || strings.EqualFold(word, "indexes")) {
		return strings.ToUpper(written), 1
	}
	return numbered("var", &q.variables, name), 1
}

// callable returns the number of tokens of the name of a function or
// procedure, or 0.
func (q *queryAnonymizer) callable(i int) int {
	name, used := q.tokens[i].text, 1
	for q.kind(i+used) == tDot && q.isName(i+used+1) {
		name += "." + q.tokens[i+used+1].text
		used += 2
	}
	if _, ok := lookupProcedure(name); ok && i > 0 && strings.EqualFold(q.tokens[i-1].text, "call") {
		return used
	}
	if q.kind(i+used) == tLParen && isKnownFunction(strings.ToLower(name)) {
		return used
	}
	return 0
}

func joined(tokens []token) string {
	var text strings.Builder
	for _, part := range tokens {
		if part.kind == tDot {
			text.WriteByte('.')
		} else {
			text.WriteString(part.text)
		}
	}
	return text.String()
}

// known returns the number that a name has in the graph, or else in the query.
func (q *queryAnonymizer) known(prefix string, names []string, name string) string {
	if number := slices.Index(names, name); number >= 0 {
		return prefix + strconv.Itoa(number)
	}
	return numbered("UNKNOWN", &q.unknown, name)
}

// numbered returns the prefix with the position of a name in the list, and adds
// the name if it is new.
func numbered(prefix string, names *[]string, name string) string {
	number := slices.Index(*names, name)
	if number < 0 {
		number = len(*names)
		*names = append(*names, name)
	}
	return prefix + strconv.Itoa(number)
}
