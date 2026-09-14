package cypher

import (
	"reflect"
	"testing"
)

func TestMapProjectionShorthandAndExplicitEntries(t *testing.T) {
	g := fixture(t)
	result := run(t, g, `MATCH (n:Person {name: "Alice"}) RETURN n{.name, age: n.age + 1} AS projected`)
	want := map[string]any{"name": "Alice", "age": int64(31)}
	if got := result.Rows[0][0]; !reflect.DeepEqual(got, want) {
		t.Fatalf("map projection = %#v, want %#v", got, want)
	}

	result = run(t, g, `MATCH (n:Person {name: "Alice"}) RETURN n{.*} AS projected`)
	want = map[string]any{"name": "Alice", "age": int64(30)}
	if got := result.Rows[0][0]; !reflect.DeepEqual(got, want) {
		t.Fatalf("all-properties map projection = %#v, want %#v", got, want)
	}
}
