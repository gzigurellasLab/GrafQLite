package fulltext

import (
	"fmt"
	"math"
	"testing"
)

func indexOf(analyzer string, texts ...any) *Index {
	x := NewIndex(analyzer, []string{"title"})
	for i, text := range texts {
		x.Set(uint64(i), func(string) any { return text })
	}
	return x
}

func parsed(t *testing.T, text, analyzer string, fields ...string) Query {
	t.Helper()
	query, err := Parse(text, analyzer, fields)
	if err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	return query
}

func checkHits(t *testing.T, got []Hit, want ...Hit) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range got {
		if got[i].Document != want[i].Document || math.Abs(got[i].Score-want[i].Score) > 1e-6 {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

// The scores are those of Neo4j.
func TestScoresOfNeo4j(t *testing.T) {
	x := indexOf("standard", "cat cat cat", "cat cat dog", "cat dog dog dog", "dog bird", "cat")
	checkHits(t, x.Search(parsed(t, "cat", "standard", "title")),
		Hit{0, 0.198929101}, Hit{4, 0.174760133}, Hit{1, 0.172344118}, Hit{2, 0.107159510})
}

func TestEachFieldHasItsOwnScore(t *testing.T) {
	x := NewIndex("", []string{"title", "body"})
	for i, texts := range []map[string]any{
		{"title": "The Matrix", "body": "Welcome to the Real World"},
		{"title": "matrix matrix matrix", "body": "matrix"},
		{"body": "a real matrix"},
		{"title": []any{"The", "Jacket"}, "body": int64(3)},
	} {
		x.Set(uint64(i), func(field string) any { return texts[field] })
	}
	both := x.Search(parsed(t, "matrix", "", "title", "body"))
	title := x.Search(parsed(t, "matrix", "", "title"))
	body := x.Search(parsed(t, "matrix", "", "body"))
	if len(both) != 3 || both[0].Document != 1 || len(title) != 2 || len(body) != 2 {
		t.Fatalf("got %v, %v and %v", both, title, body)
	}
	if sum := title[0].Score + body[0].Score; math.Abs(both[0].Score-sum) > 1e-6 {
		t.Errorf("got %v, want the sum %v", both[0].Score, sum)
	}
	checkHits(t, x.Search(parsed(t, "jacket", "", "title")), Hit{3, 0.4735038}) // two terms where the mean is 7/3
	checkHits(t, x.Search(parsed(t, "matrix", "", "other")))
}

func TestTextsWithoutTermsDoNotCount(t *testing.T) {
	query := parsed(t, "haus", "german", "title")
	with := indexOf("german", "haus", "häuser", "allem").Search(query)
	without := indexOf("german", "haus", "häuser").Search(query)
	if fmt.Sprint(with) != fmt.Sprint(without) || len(with) != 2 {
		t.Errorf("got %v and %v", with, without)
	}
}

func TestAnEmptyKeywordCounts(t *testing.T) {
	with := indexOf("keyword", "a", "").Search(parsed(t, "a", "keyword", "title"))
	without := indexOf("keyword", "a").Search(parsed(t, "a", "keyword", "title"))
	if len(with) != 1 || len(without) != 1 || with[0].Score <= without[0].Score {
		t.Errorf("got %v and %v", with, without)
	}
}

func TestOnlyTextsAreIndexed(t *testing.T) {
	x := NewIndex("", []string{"title"})
	for _, value := range []any{nil, int64(1), []any{int64(1)}, []any{}} {
		if x.Set(1, func(string) any { return value }); x.documents.Len() != 0 {
			t.Errorf("%v is indexed", value)
		}
	}
	if x.Set(1, func(string) any { return []string{"a", "b"} }); x.documents.Len() != 1 {
		t.Error("a list of texts is not indexed")
	}
}

func TestStoredLength(t *testing.T) {
	for length, want := range map[int]int{0: 0, 23: 23, 39: 39, 40: 40, 41: 40, 42: 42, 57: 56, 100: 96, 1000: 984} {
		if got := storedLength(length); got != want {
			t.Errorf("%d: got %d, want %d", length, got, want)
		}
	}
}
