package bolt

import (
	"maps"
	"testing"
)

func TestBookmarkTextForm(t *testing.T) {
	// Sent by Neo4j 5.26.
	const neo4j = "FB:kcwQE6Hsdw48TRKjpKh/Jp3NVckKl5A="
	bookmark, err := ParseBookmark(neo4j)
	if err != nil || len(bookmark) != 1 || bookmark.String() != neo4j {
		t.Fatalf("bookmark = %v (%s), %v; want %s", bookmark, bookmark, err, neo4j)
	}
	many := Bookmark{}
	for index := range 40 {
		many[[16]byte{byte(index)}] = int64(index) << 40
	}
	if parsed, err := ParseBookmark(many.String()); err != nil || !maps.Equal(parsed, many) {
		t.Fatalf("bookmark with 40 databases = %v, %v", parsed, err)
	}
	if parsed, err := ParseBookmark("FB:"); err != nil || len(parsed) != 0 {
		t.Fatalf("empty bookmark = %v, %v", parsed, err)
	}
	for _, text := range []string{"", "FB", "nonsense", "neo4j:bookmark:v1:tx1", "FB:zzz", "FB:zzzz", "FB:AAAA", "FB:kcwQ", "FB:kQE=", "FB:1P8="} {
		if parsed, err := ParseBookmark(text); err == nil {
			t.Errorf("ParseBookmark(%q) = %v; want an error", text, parsed)
		}
	}
}

func TestBookmarkMergeKeepsTheLaterTransaction(t *testing.T) {
	a, b := [16]byte{1}, [16]byte{2}
	bookmark := Bookmark{a: 5}
	bookmark.Merge(Bookmark{a: 3, b: 7})
	if want := (Bookmark{a: 5, b: 7}); !maps.Equal(bookmark, want) {
		t.Fatalf("merged = %v; want %v", bookmark, want)
	}
}
