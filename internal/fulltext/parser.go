package fulltext

import (
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// maxDepth is the greatest depth of parentheses in a query.
const maxDepth = 1000

var errDepth = errors.New("the query has too many nested parentheses")

// Parse reads a query in the syntax of Lucene:
//
//	word "a phrase" "a phrase"~2 word~ wor* w?rd /w[aeiou]rd/ [from TO to] {from TO to}
//	field:word a AND b a OR b NOT a +a -a (a b) a^2 \*
//
// A word without a field can be in any of the given ones.
func Parse(text, analyzer string, fields []string) (Query, error) {
	tokens, err := scan(text)
	if err != nil {
		return nil, err
	}
	p := &parser{tokens: tokens, analyzer: analyzerNamed(analyzer), fields: fields}
	query, err := p.query(nil, 0)
	if err != nil {
		return nil, err
	}
	if query == nil {
		query = combination{}
	}
	if p.peek().kind != endToken {
		return nil, p.unexpected()
	}
	return query, nil
}

type parser struct {
	tokens   []token
	analyzer analyzer
	fields   []string
}

func (p *parser) peek() token { return p.tokens[0] }

func (p *parser) next() token {
	first := p.tokens[0]
	if first.kind != endToken {
		p.tokens = p.tokens[1:]
	}
	return first
}

func (p *parser) follows(kinds ...tokenKind) bool {
	for i, kind := range kinds {
		if i >= len(p.tokens) || p.tokens[i].kind != kind {
			return false
		}
	}
	return true
}

func (p *parser) unexpected() error {
	if p.peek().kind == endToken {
		return errors.New("the query ends too early")
	}
	return errors.New("unexpected " + strconv.Quote(p.peek().text))
}

// query reads clauses up to a closing parenthesis or the end. The result is
// nil if the clauses have no terms.
func (p *parser) query(fields []string, depth int) (Query, error) {
	if depth > maxDepth {
		return nil, errDepth
	}
	var clauses combination
	and := false
	for first := true; first || !p.follows(endToken) && !p.follows(closeToken); first = false {
		if words := p.words(); len(words) > 1 {
			// Words without anything between them are analyzed together.
			if query := p.terms(fields, strings.Join(words, " ")); query != nil {
				clauses = append(clauses, query...)
			}
			continue
		}
		if !first {
			and = p.follows(andToken)
			if and || p.follows(orToken) {
				p.next()
			}
		}
		occurs := should
		switch p.peek().kind {
		case plusToken:
			occurs = must
			p.next()
		case minusToken, notToken:
			occurs = mustNot
			p.next()
		}
		query, err := p.clause(fields, depth)
		if err != nil {
			return nil, err
		}
		if and && len(clauses) > 0 && clauses[len(clauses)-1].occurs == should {
			clauses[len(clauses)-1].occurs = must
		}
		if and && occurs == should {
			occurs = must
		}
		if query != nil {
			clauses = append(clauses, clause{occurs, query})
		}
	}
	if len(clauses) == 0 {
		return nil, nil
	}
	return clauses, nil
}

// words reads the words that follow. The last one is left out if an operator
// after it belongs to it alone. Fewer than two are not read.
func (p *parser) words() []string {
	var words []string
	for i := 0; p.tokens[i].kind == wordToken; i++ {
		switch p.tokens[i+1].kind {
		case colonToken, starToken, tildeToken, boostToken, andToken, orToken:
			if len(words) < 2 {
				return nil
			}
			p.tokens = p.tokens[i:]
			return words
		}
		words = append(words, p.tokens[i].value)
	}
	if len(words) < 2 {
		return nil
	}
	p.tokens = p.tokens[len(words):]
	return words
}

func (p *parser) clause(fields []string, depth int) (Query, error) {
	if p.follows(wordToken, colonToken) || p.follows(starToken, colonToken) {
		fields = []string{p.next().value}
		p.next()
	}
	if !p.follows(openToken) {
		return p.term(fields)
	}
	p.next()
	query, err := p.query(fields, depth+1)
	if err != nil {
		return nil, err
	}
	if !p.follows(closeToken) {
		return nil, p.unexpected()
	}
	p.next()
	return p.boost(query)
}

// boost reads the factor after a query.
func (p *parser) boost(query Query) (Query, error) {
	if !p.follows(boostToken) {
		return query, nil
	}
	factor, err := strconv.ParseFloat(p.next().value, 32)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return nil, err
	}
	if query == nil {
		return nil, nil
	}
	return boosted{query, float32(factor)}, nil
}

func (p *parser) term(fields []string) (Query, error) {
	if len(fields) == 0 {
		fields = p.fields
	}
	switch found := p.peek(); found.kind {
	case wordToken, bareToken, phraseToken, starToken, patternToken:
		p.next()
		var distance, factor []token // the distance can be before or after the factor
		for {
			if distance == nil && p.follows(tildeToken) {
				distance = []token{p.next()}
			} else if factor == nil && p.follows(boostToken) {
				factor = []token{p.next()}
			} else {
				break
			}
		}
		query, err := p.word(fields, found, distance)
		if err != nil {
			return nil, err
		}
		p.tokens = append(factor, p.tokens...)
		return p.boost(query)
	case regexpToken:
		p.next()
		matches, err := parseRegexp(p.analyzer.normalize(found.value))
		if err != nil {
			return nil, err
		}
		return p.boost(matching(fields, matches))
	case rangeToken:
		p.next()
		return p.boost(matching(fields, found.bounds.normalized(p.analyzer).contain))
	}
	return nil, p.unexpected()
}

// word makes the query for a word, a phrase or a pattern.
func (p *parser) word(fields []string, found token, distance []token) (Query, error) {
	switch found.kind {
	case starToken, patternToken:
		if found.kind == starToken && fields[0] == "*" {
			return allDocuments{}, nil
		}
		return matching(fields, parsePattern(p.analyzer.normalize(found.value))), nil
	case phraseToken:
		return p.phrase(fields, found.value, distance)
	}
	if distance == nil {
		if terms := p.terms(fields, found.value); terms != nil {
			return terms, nil
		}
		return nil, nil
	}
	wanted := p.analyzer.normalize(found.value)
	edits, err := editsOf(distance[0].value, utf8.RuneCountInString(wanted))
	if err != nil {
		return nil, err
	}
	var all combination
	for _, field := range fields {
		all = append(all, clause{should, fuzzyQuery{field, wanted, edits}})
	}
	return all, nil
}

const maxEdits = 2

// editsOf returns the count of characters that can differ: the given number,
// or for a number below 1 the part of the word that can.
func editsOf(distance string, length int) (int, error) {
	number, given := parseDistance(distance)
	switch {
	case !given:
		return maxEdits, nil
	case number < 0:
		return 0, errors.New("the similarity of a word cannot be negative")
	case number >= 1 && number != float32(math.Trunc(float64(number))):
		return 0, errors.New("the distance of a word cannot be a fraction")
	case number >= 1:
		return int(min(number, maxEdits)), nil
	case number == 0:
		return 0, nil
	}
	return min(int((1-number)*float32(length)), maxEdits), nil
}

var decimal = regexp.MustCompile(`^[+-]?(?:[0-9]+\.?[0-9]*|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

// parseDistance reads the text after a tilde. A text that is no number is
// ignored.
func parseDistance(text string) (number float32, given bool) {
	if !decimal.MatchString(text) {
		return 0, false
	}
	value, _ := strconv.ParseFloat(text, 32) // infinite if it is too large
	return float32(value), true
}

func (p *parser) phrase(fields []string, text string, distance []token) (Query, error) {
	slop := 0
	if distance != nil {
		number, _ := parseDistance(distance[0].value)
		if number < 0 {
			return nil, errors.New("the distance in a phrase cannot be negative")
		}
		slop = int(min(number, math.MaxInt32/2))
	}
	tokens, _ := p.analyzer.analyze(text, 0)
	if len(tokens) == 0 {
		return nil, nil
	}
	var all combination
	for _, field := range fields {
		var query Query = termQuery{field, tokens[0].Text}
		if len(tokens) > 1 {
			query = phraseQuery{field, tokens, slop}
		}
		all = append(all, clause{should, query})
	}
	return all, nil
}

// terms finds any of the terms of a text in any of the fields.
func (p *parser) terms(fields []string, text string) combination {
	if len(fields) == 0 {
		fields = p.fields
	}
	var all combination
	tokens, _ := p.analyzer.analyze(text, 0)
	for _, token := range tokens {
		for _, field := range fields {
			all = append(all, clause{should, termQuery{field, token.Text}})
		}
	}
	return all
}

func matching(fields []string, matches func(string) bool) Query {
	var all combination
	for _, field := range fields {
		all = append(all, clause{should, matchQuery{field, matches}})
	}
	return all
}
