package graph

import (
	"maps"

	"github.com/tidwall/btree"
)

// derivedIndex is an index that a user of the graph makes of its elements.
type derivedIndex struct {
	index   any
	changed *btree.Set[uint64] // the elements that can differ from the index
}

// touch tells the derived indexes that an element changes. An index that lags
// behind too far is forgotten, as a new one costs less.
func (x *propertyIndex) touch(id uint64) {
	for name, kept := range x.derived {
		if kept.changed.Insert(id); kept.changed.Len() > maxDerivedChanges {
			delete(x.derived, name)
		}
	}
}

const maxDerivedChanges = 10_000

func (x *propertyIndex) shareDerived() map[string]*derivedIndex {
	shared := maps.Clone(x.derived)
	for name, kept := range shared {
		shared[name] = &derivedIndex{kept.index, kept.changed.Copy()}
	}
	return shared
}

// derive returns the derived index with a name, up to date.
func (x *propertyIndex) derive(name string, all func() []uint64, update func(index any, changed []uint64) (any, error)) (any, error) {
	x.searching.Lock()
	defer x.searching.Unlock()
	kept := x.derived[name]
	if kept != nil && kept.changed.Len() == 0 {
		return kept.index, nil
	}
	var index any
	var err error
	if kept != nil {
		index, err = update(kept.index, kept.changed.Keys())
	} else {
		index, err = update(nil, all())
	}
	if err != nil {
		return nil, err
	}
	if x.derived == nil {
		x.derived = map[string]*derivedIndex{}
	}
	x.derived[name] = &derivedIndex{index, newIDs()}
	return index, nil
}

func (s *InMemoryStorage) DerivedNodeIndex(name string, update func(index any, changed []uint64) (any, error)) (any, error) {
	return s.nodeIndex.derive(name, s.AllNodeIDs, update)
}

func (s *InMemoryStorage) DerivedRelIndex(name string, update func(index any, changed []uint64) (any, error)) (any, error) {
	return s.relIndex.derive(name, s.AllRelIDs, update)
}
