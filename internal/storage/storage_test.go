package storage

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func sampleGraph(t *testing.T) *graph.Graph {
	t.Helper()
	g := graph.New()
	if _, err := g.AddNode([]string{"Person", "Engineer"}, graph.Properties{
		"name": "Alice", "age": int64(30), "active": true, "score": 9.5,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddNode([]string{"Person"}, graph.Properties{"name": "Bob"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("KNOWS", 0, 1, graph.Properties{"since": int64(2020)}); err != nil {
		t.Fatal(err)
	}
	return g
}

func TestMarshalUnmarshalRoundTrip(t *testing.T) {
	g := sampleGraph(t)
	buf := MarshalBytes(g)
	got, err := Unmarshal(buf)
	if err != nil {
		t.Fatal(err)
	}
	if got.NodeCount() != 2 || got.RelCount() != 1 {
		t.Fatalf("counts wrong: %d nodes %d rels", got.NodeCount(), got.RelCount())
	}
	if got.NextNodeID() != 2 || got.NextRelID() != 1 {
		t.Fatalf("counters wrong: %d %d", got.NextNodeID(), got.NextRelID())
	}
	n := got.Node(0)
	if n.Labels[0] != "Person" || n.Props["name"] != "Alice" || n.Props["age"] != int64(30) {
		t.Fatalf("node 0 wrong: %+v", n)
	}
	r := got.Rel(0)
	if r.Type != "KNOWS" || r.Start != 0 || r.End != 1 || r.Props["since"] != int64(2020) {
		t.Fatalf("rel wrong: %+v", r)
	}
	// adjacency rebuilt
	if len(got.Neighbors(0, graph.Outgoing, "")) != 1 {
		t.Fatal("adjacency not rebuilt")
	}
}

func TestUnmarshalChecksumMismatch(t *testing.T) {
	buf := MarshalBytes(sampleGraph(t))
	buf[len(buf)-1] ^= 0xFF // corrupt checksum
	if _, err := Unmarshal(buf); err == nil {
		t.Fatal("expected checksum error")
	}
}

func TestUnmarshalBadMagic(t *testing.T) {
	buf := MarshalBytes(graph.New())
	buf[0] = 'X'
	if _, err := Unmarshal(buf); err == nil {
		t.Fatal("expected magic error")
	}
}

func TestUnmarshalBadVersion(t *testing.T) {
	buf := MarshalBytes(graph.New())
	buf[11] = 9
	if _, err := Unmarshal(buf); err == nil {
		t.Fatal("expected version error")
	}
}

func TestUnmarshalTooSmall(t *testing.T) {
	if _, err := Unmarshal([]byte{1, 2, 3}); err == nil {
		t.Fatal("expected too-small error")
	}
}

func TestUnmarshalTrailingBytes(t *testing.T) {
	buf := MarshalBytes(sampleGraph(t))
	buf = append(buf, 1, 2, 3) // extra junk after valid payload; crc now wrong too
	if _, err := Unmarshal(buf); err == nil {
		t.Fatal("expected error on corrupt trailing bytes")
	}
}

func TestCodecListAndTemporal(t *testing.T) {
	g := graph.New()
	_, _ = g.AddNode([]string{"L"}, graph.Properties{
		"tags": []any{"a", "b"},
		"nums": []any{int64(1), int64(2)},
	})
	buf := MarshalBytes(g)
	re, err := Unmarshal(buf)
	if err != nil {
		t.Fatal(err)
	}
	tags := re.Node(0).Props["tags"].([]any)
	if len(tags) != 2 || tags[0] != "a" {
		t.Fatalf("list prop roundtrip: %v", tags)
	}
}
