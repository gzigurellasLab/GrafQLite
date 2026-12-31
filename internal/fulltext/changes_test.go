package fulltext

import (
	"fmt"
	"math/rand/v2"
	"testing"
)

// An index after some changes finds the same as a new one, and the index that
// it comes from still finds the same as before.
func TestChangedIndexesFindTheSameAsNewOnes(t *testing.T) {
	random := rand.New(rand.NewPCG(6, 6))
	words := []string{"cat", "cats", "dog", "bird", "the", "", "house"}
	text := func() string {
		text := ""
		for range random.IntN(5) {
			text += words[random.IntN(len(words))] + " "
		}
		return text
	}
	value := func() any {
		return []any{text(), text(), nil, int64(4), []any{text(), text()}}[random.IntN(5)]
	}
	fields := []string{"title", "body"}
	type version struct {
		index     *Index
		documents map[uint64]map[string]any
	}
	check := func(v version) {
		t.Helper()
		fresh := NewIndex("english", fields)
		for id, document := range v.documents {
			fresh.Set(id, func(field string) any { return document[field] })
		}
		for _, text := range []string{"cat", "title:dog", `"cat dog"~2`, "*:*", "c*", "bird~", "+cat -dog"} {
			query := parsed(t, text, "english", fields...)
			if got, want := fmt.Sprint(v.index.Search(query)), fmt.Sprint(fresh.Search(query)); got != want {
				t.Fatalf("%s in %v:\ngot  %s\nwant %s", text, v.documents, got, want)
			}
		}
	}
	versions := []version{{NewIndex("english", fields), map[uint64]map[string]any{}}}
	for range 300 {
		from := versions[max(0, len(versions)-1-random.IntN(3))]
		documents := map[uint64]map[string]any{}
		for id, document := range from.documents {
			documents[id] = document
		}
		next, err := from.index.With(func(index *Index) error {
			for range 1 + random.IntN(4) {
				id := uint64(random.IntN(40))
				if random.IntN(4) == 0 {
					delete(documents, id)
					index.Remove(id)
					continue
				}
				document := map[string]any{"title": value(), "body": value()}
				documents[id] = document
				index.Set(id, func(field string) any { return document[field] })
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		versions = append(versions, version{next, documents})
		check(from)
		check(versions[len(versions)-1])
	}
}
