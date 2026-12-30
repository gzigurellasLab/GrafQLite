package fulltext

import (
	"cmp"
	"math"
	"slices"
)

// Query finds documents of an index.
type Query interface {
	// find returns the scores of the documents it finds, multiplied by boost.
	find(x *Index, boost float32) scores
}

// scores has the score of each document that a query finds.
type scores map[uint64]float32

// termQuery finds the documents with a term in a field.
type termQuery struct{ field, term string }

func (q termQuery) find(x *Index, boost float32) scores {
	c := x.column(q.field)
	documents := c.documentsWith(q.term)
	return c.scoreTerm(documents, boost*c.rarity(documents.Len()))
}

func (c *column) scoreTerm(documents *termDocuments, weight float32) scores {
	found := make(scores, documents.Len())
	documents.Scan(func(document uint64, positions []int) bool {
		found[document] = c.score(document, weight, float32(len(positions)))
		return true
	})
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
	sums := map[uint64]float64{}
	required := 0
	matched := map[uint64]int{} // the count of required clauses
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

// boosted multiplies the scores of a query.
type boosted struct {
	query Query
	boost float32
}

func (q boosted) find(x *Index, boost float32) scores { return q.query.find(x, boost*q.boost) }

// allDocuments finds every document.
type allDocuments struct{}

func (allDocuments) find(x *Index, boost float32) scores {
	found := make(scores, x.documents.Len())
	x.documents.Scan(func(document uint64, _ map[string][]string) bool {
		found[document] = boost
		return true
	})
	return found
}

// matchQuery finds the documents with a term that matches. All have the same
// score.
type matchQuery struct {
	field   string
	matches func(term string) bool
}

func (q matchQuery) find(x *Index, boost float32) scores {
	found := scores{}
	x.column(q.field).places.Scan(func(term string, documents *termDocuments) bool {
		if q.matches(term) {
			documents.Scan(func(document uint64, _ []int) bool {
				found[document] = boost
				return true
			})
		}
		return true
	})
	return found
}

// maxFuzzyTerms is the count of the terms that a fuzzy query looks for.
const maxFuzzyTerms = 50

// fuzzyQuery finds the documents with a term that differs in some characters.
type fuzzyQuery struct {
	field, term string
	edits       int
}

func (q fuzzyQuery) find(x *Index, boost float32) scores {
	type similar struct {
		term  string
		boost float32
	}
	var terms []similar
	wanted := []rune(q.term)
	c := x.column(q.field)
	c.places.Scan(func(term string, _ *termDocuments) bool {
		runes := []rune(term)
		distance := editDistance(wanted, runes, q.edits)
		if distance > q.edits {
			return true
		}
		likeness := float32(1)
		if distance > 0 {
			likeness = max(0, 1-float32(distance)/float32(min(len(wanted), len(runes))))
		}
		terms = append(terms, similar{term, likeness})
		return true
	})
	slices.SortFunc(terms, func(a, b similar) int {
		return cmp.Or(cmp.Compare(b.boost, a.boost), cmp.Compare(a.term, b.term))
	})
	terms = terms[:min(len(terms), maxFuzzyTerms)]
	sums := map[uint64]float64{}
	for _, term := range terms {
		documents := c.documentsWith(term.term)
		for document, score := range c.scoreTerm(documents, boost*term.boost*c.rarity(documents.Len())) {
			sums[document] += float64(score)
		}
	}
	found := make(scores, len(sums))
	for document, sum := range sums {
		found[document] = float32(sum)
	}
	return found
}

// editDistance counts the characters to insert, delete, replace or swap with
// the next one to make a word of another. A distance over the limit is not
// exact.
func editDistance(a, b []rune, limit int) int {
	if abs(len(a)-len(b)) > limit {
		return limit + 1
	}
	before, last, row := make([]int, len(b)+1), make([]int, len(b)+1), make([]int, len(b)+1)
	for j := range last {
		last[j] = j
	}
	for i := 1; i <= len(a); i++ {
		row[0] = i
		nearest := i
		for j := 1; j <= len(b); j++ {
			replace := last[j-1]
			if a[i-1] != b[j-1] {
				replace++
			}
			row[j] = min(replace, last[j]+1, row[j-1]+1)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				row[j] = min(row[j], before[j-2]+1)
			}
			nearest = min(nearest, row[j])
		}
		if nearest > limit {
			return limit + 1
		}
		before, last, row = last, row, before
	}
	return last[len(b)]
}

func abs(n int) int { return max(n, -n) }

// phraseQuery finds the documents with terms in a given order.
type phraseQuery struct {
	field string
	terms []Token
	slop  int // how far the terms may be from their places
}

func (q phraseQuery) find(x *Index, boost float32) scores {
	c := x.column(q.field)
	rarity := 0.0
	documents := make([]*termDocuments, len(q.terms))
	for i, term := range q.terms {
		documents[i] = c.documentsWith(term.Text)
		rarity += float64(c.rarity(documents[i].Len()))
	}
	weight := boost * float32(rarity)
	found := scores{}
	documents[0].Scan(func(document uint64, _ []int) bool {
		starts := make([][]int, len(q.terms)) // where the phrase starts if each term is in its place
		for i, term := range q.terms {
			positions, _ := documents[i].Get(document)
			if len(positions) == 0 {
				return true
			}
			for _, place := range positions {
				starts[i] = append(starts[i], place-term.Position)
			}
		}
		if frequency := q.frequency(starts); frequency > 0 {
			found[document] = c.score(document, weight, frequency)
		}
		return true
	})
	return found
}

// frequency counts the occurrences of the phrase. One in which the terms are
// further apart counts less.
func (q phraseQuery) frequency(starts [][]int) float32 {
	if q.slop == 0 {
		count := 0
	places:
		for _, start := range starts[0] {
			for _, others := range starts[1:] {
				if _, found := slices.BinarySearch(others, start); !found {
					continue places
				}
			}
			count++
		}
		return float32(count)
	}
	return q.sloppyFrequency(starts)
}

// sloppyFrequency moves the term that is furthest behind until it has no more
// places, and counts each time that the terms were near enough to each other.
func (q phraseQuery) sloppyFrequency(starts [][]int) float32 {
	at := make([]int, len(starts)) // the current place of each term
	end := math.MinInt
	start := func(i int) int { return starts[i][at[i]] }
	advance := func(i int) bool {
		if at[i]+1 == len(starts[i]) {
			return false
		}
		at[i]++
		end = max(end, start(i))
		return true
	}
	// sharing returns another term of the phrase that is the same word at the
	// same place, or -1.
	sharing := func(i int) int {
		for j := range starts {
			if j != i && q.terms[j].Text == q.terms[i].Text &&
				start(j)+q.terms[j].Position == start(i)+q.terms[i].Position {
				return j
			}
		}
		return -1
	}
	// separate moves the terms that share a place with one.
	separate := func(i int) bool {
		for j := sharing(i); j >= 0; j = sharing(i) {
			if start(j) < start(i) || start(j) == start(i) && j < i {
				i = j
			}
			if !advance(i) {
				return false
			}
		}
		return true
	}
	for i := range starts {
		for _, before := range q.terms[:i] {
			if before.Text == q.terms[i].Text && !advance(i) {
				return 0
			}
		}
		end = max(end, start(i))
	}
	// lowest returns the term that is furthest behind, and where the next is.
	lowest := func() (first, next int) {
		for i := range starts {
			if start(i) < start(first) {
				first = i
			}
		}
		next = math.MaxInt
		for i := range starts {
			if i != first {
				next = min(next, start(i))
			}
		}
		return first, next
	}
	frequency := float32(0)
	count := func(length int) {
		if length <= q.slop {
			frequency += 1 / (1 + float32(length))
		}
	}
	first, next := lowest()
	length := end - start(first)
	for advance(first) && separate(first) {
		if start(first) > next {
			count(length)
			first, next = lowest()
			length = end - start(first)
		} else {
			length = min(length, end-start(first))
		}
	}
	count(length)
	return frequency
}
