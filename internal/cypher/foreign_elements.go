package cypher

import (
	"sync"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// ForeignElementsParam has the *ForeignElements of a query.
const ForeignElementsParam = "__gql.foreignElements"

// ForeignElements knows the element ids of nodes and relationships that a query
// has from other databases than its own.
type ForeignElements struct {
	mu  sync.Mutex
	ids map[any]ElementIDs // by *graph.Node or *graph.Relationship
}

// ElementIDs are the ids of an element, and of the nodes of a relationship.
type ElementIDs struct{ Element, Start, End string }

func idsIn(database string, element any) ElementIDs {
	switch element := element.(type) {
	case *graph.Node:
		return ElementIDs{Element: ElementID(database, element.ID)}
	case *graph.Relationship:
		return ElementIDs{ElementID(database, element.ID), ElementID(database, element.Start), ElementID(database, element.End)}
	}
	return ElementIDs{}
}

// IDsIn returns the ids of an element for a query on a database.
func (f *ForeignElements) IDsIn(database string, element any) ElementIDs {
	if f != nil {
		f.mu.Lock()
		defer f.mu.Unlock()
		if ids, foreign := f.ids[element]; foreign {
			return ids
		}
	}
	return idsIn(database, element)
}

// Add remembers the ids of an element, unless it is known.
func (f *ForeignElements) Add(element any, ids ElementIDs) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ids == nil {
		f.ids = make(map[any]ElementIDs)
	}
	if _, known := f.ids[element]; !known {
		f.ids[element] = ids
	}
}

// AddResult remembers the elements in the result of another query.
func (f *ForeignElements) AddResult(result *Result) {
	if result == nil {
		return
	}
	var add func(any)
	add = func(value any) {
		switch value := value.(type) {
		case *graph.Node, *graph.Relationship:
			f.Add(value, result.Foreign.IDsIn(result.Database, value))
		case PathValue:
			for _, element := range value {
				add(element)
			}
		case []any:
			for _, item := range value {
				add(item)
			}
		case map[string]any:
			for _, item := range value {
				add(item)
			}
		}
	}
	for _, values := range result.WireRows() {
		for _, value := range values {
			add(value)
		}
	}
}
