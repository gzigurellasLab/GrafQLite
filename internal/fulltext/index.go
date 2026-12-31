package fulltext

import (
	"cmp"
	"math"
	"math/bits"
	"slices"
	"sync"

	"github.com/tidwall/btree"
)

// Index has the terms of the texts of some documents.
type Index struct {
	analyzer  analyzer
	fields    []string
	documents btree.Map[uint64, map[string][]string] // the texts of the fields of each
	columns   map[string]*column
}

// column has the terms of a field.
type column struct {
	lengths btree.Map[uint64, int] // the count of terms of each document that has any
	terms   int                    // of all documents
	places  btree.Map[string, *termDocuments]
}

// termDocuments has the positions of a term in each document. A copy of a column also
// copies the places, when it writes to them.
type termDocuments = btree.Map[uint64, []int]

// Hit is a document that a query finds.
type Hit struct {
	Document uint64
	Score    float64
}

// NewIndex returns an index without documents. An unknown analyzer is the
// default one.
func NewIndex(analyzer string, fields []string) *Index {
	x := &Index{analyzer: analyzerNamed(analyzer), fields: fields, columns: map[string]*column{}}
	for _, field := range fields {
		x.columns[field] = &column{}
	}
	return x
}

// changing is held for a change to an index with a copy, which marks the parts
// that both have. Reading needs no lock.
var changing sync.Mutex

// With returns a copy with changes. The index stays as it is, and others can
// read it in the meantime.
func (x *Index) With(change func(*Index) error) (*Index, error) {
	changing.Lock()
	defer changing.Unlock()
	next := &Index{analyzer: x.analyzer, fields: x.fields, documents: *x.documents.Copy(), columns: map[string]*column{}}
	for field, c := range x.columns {
		next.columns[field] = &column{lengths: *c.lengths.Copy(), terms: c.terms, places: *c.places.Copy()}
	}
	return next, change(next)
}

// Set gives a document the texts of its fields, in place of those it had. A
// value that is no text and no list of texts is not indexed. The index does not
// have documents without any.
func (x *Index) Set(document uint64, value func(field string) any) {
	x.Remove(document)
	indexed := map[string][]string{}
	for _, field := range x.fields {
		if texts := textsOf(value(field)); len(texts) != 0 {
			indexed[field] = texts
			x.columns[field].add(document, x.analyzer, texts)
		}
	}
	if len(indexed) != 0 {
		x.documents.Set(document, indexed)
	}
}

// Remove takes a document out of the index.
func (x *Index) Remove(document uint64) {
	indexed, _ := x.documents.Delete(document)
	for field, texts := range indexed {
		x.columns[field].remove(document, x.analyzer, texts)
	}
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

// placesOf returns the positions of the terms of some texts, and their count.
func placesOf(a analyzer, texts []string) (found map[string][]int, length int) {
	found = map[string][]int{}
	position := 0
	for _, text := range texts {
		var tokens []Token
		tokens, position = a.analyze(text, position)
		length += len(tokens)
		for _, token := range tokens {
			found[token.Text] = append(found[token.Text], token.Position)
		}
	}
	return found, length
}

func (c *column) add(document uint64, a analyzer, texts []string) {
	found, length := placesOf(a, texts)
	for term, positions := range found {
		documents, exists := c.places.GetMut(term)
		if !exists {
			documents = &termDocuments{}
			c.places.Set(term, documents)
		}
		documents.Set(document, positions)
	}
	if length != 0 {
		c.lengths.Set(document, length)
		c.terms += length
	}
}

func (c *column) remove(document uint64, a analyzer, texts []string) {
	found, length := placesOf(a, texts)
	for term := range found {
		if documents, exists := c.places.GetMut(term); exists {
			if documents.Delete(document); documents.Len() == 0 {
				c.places.Delete(term)
			}
		}
	}
	c.lengths.Delete(document)
	c.terms -= length
}

// documentsWith returns the positions of a term in each document that has it.
func (c *column) documentsWith(term string) *termDocuments {
	if documents, exists := c.places.Get(term); exists {
		return documents
	}
	return &termDocuments{}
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
	return float32(math.Log(1 + (float64(c.lengths.Len())-float64(documents)+0.5)/(float64(documents)+0.5)))
}

// score is the BM25 score of a document in which a term with a weight occurs
// so many times. It is calculated with 32 bits, like in Neo4j, so that the
// digits are the same.
func (c *column) score(document uint64, weight, frequency float32) float32 {
	const k1, b float32 = 1.2, 0.75
	average := float32(float64(c.terms) / float64(c.lengths.Len()))
	terms, _ := c.lengths.Get(document)
	length := float32(storedLength(terms))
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
