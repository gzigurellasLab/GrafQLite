package storage

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestMarshalBoundaryLengthFields verifies that node labels, relationship types, and property keys at exactly the uint16
// maximum round-trip through the on-disk format without truncation (F-001). This is the largest value the snapshot can
// represent; a correct encode/decode here proves the stored length prefix matches the bytes actually written.
func TestMarshalBoundaryLengthFields(t *testing.T) {
	const maxLen = 0xffff // math.MaxUint16
	label := strings.Repeat("L", maxLen)
	typ := strings.Repeat("T", maxLen)
	key := strings.Repeat("K", maxLen)

	g := graph.New()
	if _, err := g.AddNode([]string{label}, graph.Properties{key: int64(1)}); err != nil {
		t.Fatalf("boundary-length node fields should be accepted: %v", err)
	}
	if _, err := g.AddNode(nil, nil); err != nil {
		t.Fatalf("plain node: %v", err)
	}
	if _, err := g.AddRel(typ, 0, 1, graph.Properties{key: int64(2)}); err != nil {
		t.Fatalf("boundary-length rel type/key should be accepted: %v", err)
	}

	buf := MarshalBytes(g)
	got, err := Unmarshal(buf)
	if err != nil {
		t.Fatalf("round-trip failed for boundary-length fields: %v", err)
	}

	n0 := got.Node(0)
	if len(n0.Labels) != 1 || n0.Labels[0] != label {
		t.Fatalf("label truncated/lost: got len=%d want %d", len(n0.Labels), maxLen)
	}
	if v, ok := n0.Props[key]; !ok || v != int64(1) {
		t.Fatalf("node property key lost or value wrong: ok=%v val=%v", ok, v)
	}
	r0 := got.Rel(0)
	if r0.Type != typ {
		t.Fatalf("rel type truncated/lost: got len=%d want %d", len(r0.Type), maxLen)
	}
	if v, ok := r0.Props[key]; !ok || v != int64(2) {
		t.Fatalf("rel property key lost or value wrong: ok=%v val=%v", ok, v)
	}

	// The backstop must not reject a valid (boundary-length) graph.
	if err := ValidateSnapshot(got); err != nil {
		t.Fatalf("ValidateSnapshot false-positived on boundary-length graph: %v", err)
	}
}
