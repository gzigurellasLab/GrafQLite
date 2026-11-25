package graph

import (
	"reflect"
	"sync"
	"testing"
)

func TestMemoryTextPostingsOperatorsAndMeasuredWork(t *testing.T) {
	engine := NewInMemory()
	nodeValues := []string{"GraphQLite guide", "A graph database", "Lite graph", "unrelated", "graph  database"}
	for _, title := range nodeValues {
		if _, err := engine.AddNode([]string{"Doc"}, Properties{"title": title}); err != nil {
			t.Fatal(err)
		}
	}
	nodeCases := []struct {
		operator string
		needle   string
		want     []uint64
	}{
		{"STARTS WITH", "Graph", []uint64{0}},
		{"ENDS WITH", "graph", []uint64{2}},
		{"CONTAINS", "graph database", []uint64{1, 4}}, // postings are candidates; Cypher rechecks exact text.
		{"CONTAINS", "x", nil},
		{"STARTS WITH", "", []uint64{0, 1, 2, 3, 4}},
		{"UNSUPPORTED", "graph", nil},
	}
	for _, test := range nodeCases {
		got, work := engine.NodeIDsByLabelPropTextWithWork("Doc", "title", test.operator, test.needle)
		if !reflect.DeepEqual(got, test.want) {
			t.Errorf("node text %s %q = %v, want %v", test.operator, test.needle, got, test.want)
		}
		if len(test.want) > 0 && test.operator != "UNSUPPORTED" && work <= 0 {
			t.Errorf("node text %s %q reported no measured work", test.operator, test.needle)
		}
	}
	if got := engine.NodeIDsByLabelPropText("Doc", "title", "STARTS WITH", "Graph"); !reflect.DeepEqual(got, []uint64{0}) {
		t.Fatalf("node text compatibility wrapper = %v", got)
	}
	graph := NewWithEngine(engine)
	if got := graph.NodeIDsByLabelPropText("Doc", "title", "STARTS WITH", "Graph"); !reflect.DeepEqual(got, []uint64{0}) {
		t.Fatalf("graph node text compatibility wrapper = %v", got)
	}
	if ids, work, measured := graph.NodeIDsByLabelPropTextWithWork("Doc", "title", "STARTS WITH", "Graph"); !measured || work <= 0 || !reflect.DeepEqual(ids, []uint64{0}) {
		t.Fatalf("graph node text access = %v, work %d, measured %v", ids, work, measured)
	}

	nodes := make([]uint64, 2)
	for index := range nodes {
		id, err := engine.AddNode([]string{"Endpoint"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		nodes[index] = id
	}
	for _, body := range []string{"GraphQLite is a graph database", "ordinary text", "graph  database"} {
		if _, err := engine.AddRel("MENTIONS", nodes[0], nodes[1], Properties{"body": body}); err != nil {
			t.Fatal(err)
		}
	}
	ids, work := engine.RelIDsByTypePropTextWithWork("MENTIONS", "body", "CONTAINS", "graph database")
	if !reflect.DeepEqual(ids, []uint64{0, 2}) || work < 2 {
		t.Fatalf("relationship text candidates/work = %v/%d, want [0 2] and measured work", ids, work)
	}
	if got := engine.RelIDsByTypePropText("MENTIONS", "body", "ENDS WITH", "text"); !reflect.DeepEqual(got, []uint64{1}) {
		t.Fatalf("relationship ENDS WITH candidates = %v, want [1]", got)
	}
	if ids, work, measured := graph.RelIDsByTypePropTextWithWork("MENTIONS", "body", "CONTAINS", "graph database"); !measured || work <= 0 || !reflect.DeepEqual(ids, []uint64{0, 2}) {
		t.Fatalf("graph relationship text access = %v, work %d, measured %v", ids, work, measured)
	}
	if got := graph.RelIDsByTypePropText("MENTIONS", "body", "ENDS WITH", "text"); !reflect.DeepEqual(got, []uint64{1}) {
		t.Fatalf("graph relationship text compatibility wrapper = %v", got)
	}
	dense := NewWithEngine(NewDense())
	if _, work, measured := dense.NodeIDsByLabelPropTextWithWork("Doc", "title", "CONTAINS", "value"); measured || work != 0 {
		t.Fatalf("dense node fallback = work %d, measured %v", work, measured)
	}
	if _, work, measured := dense.RelIDsByTypePropTextWithWork("MENTIONS", "body", "CONTAINS", "value"); measured || work != 0 {
		t.Fatalf("dense relationship fallback = work %d, measured %v", work, measured)
	}
}

func TestMemoryTextPostingsInvalidateAfterEntityMutations(t *testing.T) {
	engine := NewInMemory()
	first, err := engine.AddNode([]string{"Doc"}, Properties{"title": "Graph database"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := engine.AddNode([]string{"Doc"}, Properties{"title": "other"})
	if err != nil {
		t.Fatal(err)
	}
	nodeIDs, _ := engine.NodeIDsByLabelPropTextWithWork("Doc", "title", "CONTAINS", "database")
	if !reflect.DeepEqual(nodeIDs, []uint64{first}) {
		t.Fatalf("initial node text candidates = %v", nodeIDs)
	}
	if err := engine.SetNodeProp(second, "title", "new database"); err != nil {
		t.Fatal(err)
	}
	nodeIDs, _ = engine.NodeIDsByLabelPropTextWithWork("Doc", "title", "CONTAINS", "database")
	if !reflect.DeepEqual(nodeIDs, []uint64{first, second}) {
		t.Fatalf("node text candidates after property update = %v", nodeIDs)
	}

	left, err := engine.AddNode([]string{"Endpoint"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	right, err := engine.AddNode([]string{"Endpoint"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	relID, err := engine.AddRel("MENTIONS", left, right, Properties{"body": "graph database"})
	if err != nil {
		t.Fatal(err)
	}
	relIDs, _ := engine.RelIDsByTypePropTextWithWork("MENTIONS", "body", "CONTAINS", "database")
	if !reflect.DeepEqual(relIDs, []uint64{relID}) {
		t.Fatalf("initial relationship text candidates = %v", relIDs)
	}
	if err := engine.SetRelProp(relID, "body", "other text"); err != nil {
		t.Fatal(err)
	}
	relIDs, _ = engine.RelIDsByTypePropTextWithWork("MENTIONS", "body", "CONTAINS", "database")
	if len(relIDs) != 0 {
		t.Fatalf("relationship text candidates after update = %v, want none", relIDs)
	}
}

func TestMemoryTextPostingConstructionAndIntersectionBranches(t *testing.T) {
	postings := memoryTextPostings{}
	addMemoryTextPostings(postings, "", 1)
	addMemoryTextPostings(postings, "é", 2)
	addMemoryTextPostings(postings, "ab", 3)
	addMemoryTextPostings(postings, "aaaa", 4)
	if !reflect.DeepEqual(postings["V"], []uint64{1, 2, 3, 4}) || !reflect.DeepEqual(postings["Cé"], []uint64{2}) || !reflect.DeepEqual(postings["Pab"], []uint64{3}) {
		t.Fatalf("text postings = %#v", postings)
	}
	if got, work := memoryTextPostingCandidates(postings, "CONTAINS", "missing"); len(got) != 0 || work <= 0 {
		t.Fatalf("missing-gram candidates/work = %v/%d", got, work)
	}
	if got, work := memoryTextPostingCandidates(postings, "CONTAINS", ""); !reflect.DeepEqual(got, []uint64{1, 2, 3, 4}) || work != 5 {
		t.Fatalf("empty-needle candidates/work = %v/%d", got, work)
	}
	if got, work := memoryTextPostingCandidates(postings, "UNSUPPORTED", ""); len(got) != 0 || work != 0 {
		t.Fatalf("unsupported empty-needle candidates/work = %v/%d", got, work)
	}
	if got, work := memoryTextPostingCandidates(postings, "UNSUPPORTED", "needle"); len(got) != 0 || work != 0 {
		t.Fatalf("unsupported non-empty-needle candidates/work = %v/%d", got, work)
	}
	if got, _ := memoryTextPostingCandidates(postings, "CONTAINS", "aaa"); !reflect.DeepEqual(got, []uint64{4}) {
		t.Fatalf("repeated gram candidates = %v, want [4]", got)
	}

	if got, comparisons := intersectSortedMemoryTextPostings([]uint64{1, 3, 5}, []uint64{2, 3, 6}); !reflect.DeepEqual(got, []uint64{3}) || comparisons != 4 {
		t.Fatalf("sorted posting intersection = %v after %d comparisons", got, comparisons)
	}
	if got, comparisons := intersectSortedMemoryTextPostings(nil, []uint64{1}); len(got) != 0 || comparisons != 0 {
		t.Fatalf("empty sorted posting intersection = %v after %d comparisons", got, comparisons)
	}
}

func TestMemoryTextPostingCachesAreSafeForConcurrentReaders(t *testing.T) {
	engine := NewInMemory()
	left, err := engine.AddNode([]string{"Endpoint"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	right, err := engine.AddNode([]string{"Endpoint"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 32; index++ {
		value := "graph database record"
		if _, err := engine.AddNode([]string{"Doc"}, Properties{"body": value}); err != nil {
			t.Fatal(err)
		}
		if _, err := engine.AddRel("MENTIONS", left, right, Properties{"body": value}); err != nil {
			t.Fatal(err)
		}
	}
	const readers = 12
	var wait sync.WaitGroup
	errors := make(chan string, readers)
	for reader := 0; reader < readers; reader++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			if ids, _ := engine.NodeIDsByLabelPropTextWithWork("Doc", "body", "CONTAINS", "graph database"); len(ids) != 32 {
				errors <- "node text index returned an incomplete candidate set"
			}
			if ids, _ := engine.RelIDsByTypePropTextWithWork("MENTIONS", "body", "CONTAINS", "graph database"); len(ids) != 32 {
				errors <- "relationship text index returned an incomplete candidate set"
			}
		}()
	}
	wait.Wait()
	close(errors)
	for message := range errors {
		t.Error(message)
	}
}
