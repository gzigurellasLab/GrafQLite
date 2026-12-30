package fulltext

// Query finds documents of an index.
type Query interface {
	// find returns the scores of the documents it finds, multiplied by boost.
	find(x *Index, boost float32) scores
}

// scores has the score of each document that a query finds.
type scores map[int]float32

// termQuery finds the documents with a term in a field.
type termQuery struct{ field, term string }

func (q termQuery) find(x *Index, boost float32) scores {
	found := scores{}
	c := x.columns[q.field]
	if c == nil {
		return found
	}
	places := c.places[q.term]
	weight := boost * c.rarity(len(places))
	for document, positions := range places {
		found[document] = c.score(document, weight, float32(len(positions)))
	}
	return found
}

type occurrence int

const (
	should occurrence = iota
	must
	mustNot
)

type clause struct {
	occurs occurrence
	query  Query
}

// combination finds the documents that all required clauses find, or else any
// of the optional ones. A combination of excluded clauses alone finds none.
type combination []clause

func (q combination) find(x *Index, boost float32) scores {
	sums := map[int]float64{}
	required := 0
	matched := map[int]int{} // the count of required clauses
	for _, part := range q {
		if part.occurs == mustNot {
			continue
		}
		if part.occurs == must {
			required++
		}
		for document, score := range part.query.find(x, boost) {
			sums[document] += float64(score)
			if part.occurs == must {
				matched[document]++
			}
		}
	}
	for _, part := range q {
		if part.occurs == mustNot {
			for document := range part.query.find(x, boost) {
				delete(sums, document)
			}
		}
	}
	found := make(scores, len(sums))
	for document, sum := range sums {
		if matched[document] == required {
			found[document] = float32(sum)
		}
	}
	return found
}

// AnyTerm returns a query for the terms of a text in any of the fields.
func AnyTerm(text, analyzer string, fields []string) Query {
	var terms combination
	for _, token := range Analyze(analyzer, text) {
		for _, field := range fields {
			terms = append(terms, clause{should, termQuery{field, token.Text}})
		}
	}
	return terms
}
