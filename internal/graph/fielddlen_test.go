package graph

import (
	"strings"
	"testing"
)

// TestFieldLengthValidation verifies the primary defense against silent on-disk corruption (F-001): node labels,
// relationship types, and property keys longer than the uint16 length prefix that every persistence backend uses are
// rejected up front with a clear error, while values at exactly the 65535-byte boundary are still accepted.
func TestFieldLengthValidation(t *testing.T) {
	const maxLen = 0xffff // math.MaxUint16
	overLabel := strings.Repeat("L", maxLen+1)
	okLabel := strings.Repeat("L", maxLen)

	g := New()
	if _, err := g.AddNode([]string{overLabel}, nil); err == nil {
		t.Fatal("expected error for oversized label")
	}
	id, err := g.AddNode([]string{okLabel}, nil) // boundary length is representable and must be accepted
	if err != nil || id != 0 {
		t.Fatalf("boundary-length label should be accepted: id=%d err=%v", id, err)
	}

	if _, err := g.AddRel(strings.Repeat("T", maxLen+1), 0, 1, nil); err == nil {
		t.Fatal("expected error for oversized relationship type")
	}
	if _, err := g.AddNode(nil, Properties{strings.Repeat("K", maxLen): int64(1)}); err != nil {
		t.Fatalf("boundary-length property key should be accepted: %v", err)
	}
	if _, err := g.AddNode(nil, Properties{strings.Repeat("K", maxLen+1): int64(1)}); err == nil {
		t.Fatal("expected error for oversized property key")
	}

	nid, _ := g.AddNode(nil, nil)
	if err := g.SetNodeProp(nid, strings.Repeat("k", maxLen+1), int64(1)); err == nil {
		t.Fatal("expected error for oversized SetNodeProp key")
	}
	rid, _ := g.AddRel("T", 0, nid, nil)
	if err := g.SetRelProp(rid, strings.Repeat("k", maxLen+1), int64(1)); err == nil {
		t.Fatal("expected error for oversized SetRelProp key")
	}
}

// TestAddRelAssignsSequentialIDs is a regression guard: AddRel must advance its ID counter on every call. A dropped
// increment makes each new relationship reuse ID 0 and silently overwrite the previous one, corrupting adjacency/type
// indexes (surfacing as wrong neighbor counts in traversal tests).
func TestAddRelAssignsSequentialIDs(t *testing.T) {
	g := New()
	a, _ := g.AddNode(nil, nil)
	b, _ := g.AddNode(nil, nil)
	r1, err := g.AddRel("KNOWS", a, b, nil)
	if err != nil || r1 != 0 || g.NextRelID() != 1 {
		t.Fatalf("first rel: id=%d next=%d err=%v", r1, g.NextRelID(), err)
	}
	r2, err := g.AddRel("LIKES", a, b, nil)
	if err != nil || r2 != 1 || g.NextRelID() != 2 {
		t.Fatalf("second rel: id=%d next=%d err=%v", r2, g.NextRelID(), err)
	}
}
