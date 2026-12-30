package fulltext

import (
	"cmp"
	"math"
	"math/bits"
	"slices"
)

// Index has the terms of the texts of some documents.
type Index struct {
	analyzer  analyzer
	fields    []string
	documents int
	columns   map[string]*column
}

// column has the terms of a field.
type column struct {
	documents int                      // that have a term
	lengths   []int                    // the count of terms of each document
	terms     int                      // of all documents
	places    map[string]map[int][]int // the positions of a term in each document
}

// Hit is a document that a query finds.
type Hit struct {
	Document int
	Score    float64
}

// NewIndex returns an index without documents. An unknown analyzer is the
// default one.
func NewIndex(analyzer string, fields []string) *Index {
	x := &Index{analyzer: analyzerNamed(analyzer), fields: fields, columns: map[string]*column{}}
	for _, field := range fields {
		x.columns[field] = &column{places: map[string]map[int][]int{}}
	}
	return x
}

// Add adds a document with the texts of its fields, and tells if it has any.
// The documents have the numbers 0, 1, 2 and so on. A value that is no text
// and no list of texts is not indexed.
func (x *Index) Add(value func(field string) any) bool {
	indexed := false
	for _, field := range x.fields {
		texts := textsOf(value(field))
		if len(texts) == 0 {
			continue
		}
		indexed = true
		x.columns[field].add(x.documents, x.analyzer, texts)
	}
	if indexed {
		x.documents++
	}
	return indexed
}

func textsOf(value any) []string {
	switch value := value.(type) {
	case string:
		return []string{value}
	case []string:
		return value
	case []any:
		texts := make([]string, 0, len(value))
		for _, element := range value {
			text, isText := element.(string)
			if !isText {
				return nil
			}
			texts = append(texts, text)
		}
		return texts
	}
	return nil
}

func (c *column) add(document int, a analyzer, texts []string) {
	length, position := 0, 0
	for _, text := range texts {
		var tokens []Token
		tokens, position = a.analyze(text, position)
		length += len(tokens)
		for _, token := range tokens {
			places := c.places[token.Text]
			if places == nil {
				places = map[int][]int{}
				c.places[token.Text] = places
			}
			places[document] = append(places[document], token.Position)
		}
	}
	if length == 0 {
		return
	}
	for len(c.lengths) <= document {
		c.lengths = append(c.lengths, 0)
	}
	c.lengths[document] = length
	c.documents++
	c.terms += length
}

// column returns the terms of a field. An unknown field has none.
func (x *Index) column(field string) *column {
	if c := x.columns[field]; c != nil {
		return c
	}
	return &column{}
}

// Search returns the documents that a query finds, the best ones first.
func (x *Index) Search(query Query) []Hit {
	found := query.find(x, 1)
	hits := make([]Hit, 0, len(found))
	for document, score := range found {
		hits = append(hits, Hit{document, float64(score)})
	}
	slices.SortFunc(hits, func(a, b Hit) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(a.Document, b.Document))
	})
	return hits
}

// rarity is the inverse document frequency of a term.
func (c *column) rarity(documents int) float32 {
	return float32(math.Log(1 + (float64(c.documents)-float64(documents)+0.5)/(float64(documents)+0.5)))
}

// score is the BM25 score of a document in which a term with a weight occurs
// so many times. It is calculated with 32 bits, like in Neo4j, so that the
// digits are the same.
func (c *column) score(document int, weight, frequency float32) float32 {
	const k1, b float32 = 1.2, 0.75
	average := float32(float64(c.terms) / float64(c.documents))
	length := float32(storedLength(c.lengths[document]))
	inverse := 1 / (k1 * ((1 - b) + b*length/average))
	return weight - weight/(1+frequency*inverse)
}

// storedLength is the length of a field as Neo4j keeps it, in one byte: exact
// up to 40, and then with four significant bits.
func storedLength(length int) int {
	const exact = 24
	if length < exact {
		return length
	}
	rest := length - exact
	if shift := bits.Len(uint(rest)) - 4; shift > 0 {
		rest = rest >> shift << shift
	}
	return exact + rest
}
