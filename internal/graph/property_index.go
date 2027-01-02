package graph

import (
	"cmp"
	"math"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/tidwall/btree"
)

// propertyIndex finds the elements with a label or a type by the value of a
// property. Once built, it follows each write.
type propertyIndex struct {
	sharedTrees[propertyKey, *btree.BTreeG[posting]]
	built bool

	// The indexes for texts and points of a property exist from the first search
	// on. Then they follow each write too. Concurrent searches of a version use
	// the lock to look for an index and to add one.
	searching *sync.Mutex
	texts     sharedTrees[propertyKey, *textIndex]
	points    sharedTrees[propertyKey, *pointIndex]
	derived   map[string]*derivedIndex
}

type propertyKey struct{ token, property string }

// posting is an element in the index. The order is that of the values, and that
// of the IDs for equal values. Values without an order have the family 0, and
// follow their encoding.
type posting struct {
	family  int
	lowest  bool // stands before all values of the family, to seek
	value   any
	encoded string
	id      uint64
}

func postingLess(a, b posting) bool {
	if a.family != b.family {
		return a.family < b.family
	}
	if a.lowest || b.lowest {
		return a.lowest && !b.lowest
	}
	order := 0
	if a.family == 0 {
		order = strings.Compare(a.encoded, b.encoded)
	} else {
		order, _ = CompareIndexValues(a.value, b.value)
	}
	return cmp.Or(order, cmp.Compare(a.id, b.id)) < 0
}

func newPosting(value any, id uint64) posting {
	found := posting{family: propertyValueFamily(value), value: value, id: id}
	if found.family == 0 {
		found.encoded = string(appendComparable(nil, value, false))
	}
	return found
}

// sameValue returns whether the order has two postings next to each other.
func (p posting) sameValue(other posting) bool {
	p.id, other.id = 0, 0
	return !postingLess(p, other) && !postingLess(other, p)
}

// seekable returns whether all values that can be equal to the bound have its
// place in the order. Null in a list can be equal to any value.
func seekable(bound any) bool {
	switch bound := Expand(bound).(type) {
	case bool, UUID, SpatialValue:
		return true
	case []any:
		return !slices.ContainsFunc(bound, func(item any) bool {
			switch item.(type) {
			case bool, int64, float64, string:
				return false
			}
			return true
		})
	}
	return propertyValueFamily(bound) != 0
}

// withProperties returns the elements that have the same values as an element
// for some of the named properties: all elements with the same values for all
// of them, and perhaps others. It reads the properties in turn, so that one
// with few elements limits the work.
func (x *propertyIndex) withProperties(token string, names []string, properties Properties) []uint64 {
	type cursor struct {
		postings btree.IterG[posting]
		start    posting
		ids      []uint64
	}
	cursors := make([]*cursor, len(names))
	for i, name := range names {
		tree := x.trees[propertyKey{token, name}]
		if tree == nil {
			return nil
		}
		cursors[i] = &cursor{postings: tree.Iter(), start: newPosting(properties[name], 0)}
		if !cursors[i].postings.Seek(cursors[i].start) {
			return nil
		}
	}
	for len(cursors) > 0 {
		for _, c := range cursors {
			entry := c.postings.Item()
			if !entry.sameValue(c.start) {
				return c.ids
			}
			c.ids = append(c.ids, entry.id)
			if !c.postings.Next() {
				return c.ids
			}
		}
	}
	return nil
}

func newPostings() *btree.BTreeG[posting] {
	return btree.NewBTreeGOptions(postingLess, btree.Options{NoLocks: true})
}

func (x *propertyIndex) share() propertyIndex {
	x.searching.Lock()
	defer x.searching.Unlock()
	return propertyIndex{
		sharedTrees: x.sharedTrees.share(), built: x.built,
		searching: &sync.Mutex{}, texts: x.texts.share(), points: x.points.share(), derived: x.shareDerived(),
	}
}

// publish makes the next write to any of the trees copy it first.
func (x *propertyIndex) publish() { x.own, x.texts.own, x.points.own = nil, nil, nil }

func (x *propertyIndex) add(tokens []string, property string, value any, id uint64) {
	if value == nil {
		return
	}
	for _, token := range tokens {
		key := propertyKey{token, property}
		if x.built {
			x.writable(key, newPostings).Set(newPosting(value, id))
		}
		x.changeSearches(key, value, id, true)
	}
}

func (x *propertyIndex) remove(tokens []string, property string, value any, id uint64) {
	if value == nil {
		return
	}
	for _, token := range tokens {
		key := propertyKey{token, property}
		if x.built {
			x.writable(key, newPostings).Delete(newPosting(value, id))
			x.dropEmpty(key)
		}
		x.changeSearches(key, value, id, false)
	}
}

func (x *propertyIndex) addAll(tokens []string, properties Properties, id uint64) {
	for property, value := range properties {
		x.add(tokens, property, value, id)
	}
}

func (x *propertyIndex) removeAll(tokens []string, properties Properties, id uint64) {
	for property, value := range properties {
		x.remove(tokens, property, value, id)
	}
}

// build fills the index from the postings of all elements.
func (x *propertyIndex) build(postings map[propertyKey][]posting) {
	x.trees, x.own, x.built = make(map[propertyKey]*btree.BTreeG[posting], len(postings)), nil, true
	var building sync.WaitGroup
	free := make(chan struct{}, runtime.GOMAXPROCS(0))
	for key, list := range postings {
		tree := newPostings()
		x.trees[key] = tree
		free <- struct{}{}
		building.Go(func() {
			defer func() { <-free }()
			slices.SortFunc(list, func(a, b posting) int {
				switch {
				case postingLess(a, b):
					return -1
				case postingLess(b, a):
					return 1
				}
				return 0
			})
			for _, entry := range list {
				tree.Load(entry)
			}
		})
	}
	building.Wait()
}

func (s *InMemoryStorage) buildNodeIndex() {
	if s.nodeIndex.built {
		return
	}
	postings := map[propertyKey][]posting{}
	s.nodes.tree.Scan(func(id uint64, node *Node) bool {
		for property, value := range node.Props {
			if value == nil {
				continue
			}
			entry := newPosting(value, id)
			for _, label := range node.Labels {
				key := propertyKey{label, property}
				postings[key] = append(postings[key], entry)
			}
		}
		return true
	})
	s.nodeIndex.build(postings)
}

func (s *InMemoryStorage) buildRelIndex() {
	if s.relIndex.built {
		return
	}
	postings := map[propertyKey][]posting{}
	s.rels.tree.Scan(func(id uint64, relationship *Relationship) bool {
		for property, value := range relationship.Props {
			if value != nil {
				key := propertyKey{relationship.Type, property}
				postings[key] = append(postings[key], newPosting(value, id))
			}
		}
		return true
	})
	s.relIndex.build(postings)
}

// equal returns the elements whose value can be equal to the bound, in the order
// of their IDs.
func (x *propertyIndex) equal(token, property string, bound any) []uint64 {
	tree := x.trees[propertyKey{token, property}]
	if tree == nil {
		return nil
	}
	var ids []uint64
	if seekable(bound) {
		start := newPosting(bound, 0)
		tree.Ascend(start, func(entry posting) bool {
			if !entry.sameValue(start) {
				return false
			}
			ids = append(ids, entry.id)
			return true
		})
		return ids
	}
	tree.Ascend(posting{lowest: true}, func(entry posting) bool {
		if entry.family == 0 && indexValuesEqual(entry.value, bound) {
			ids = append(ids, entry.id)
		}
		return entry.family == 0
	})
	slices.Sort(ids)
	return ids
}

// PropertyRange is a condition on the value of a property that finds its
// elements next to each other in the order of the values.
type PropertyRange struct {
	Operator       string // <, <=, >, >=, STARTS WITH, ENDS WITH or CONTAINS
	Bound          any
	SecondOperator string // a further condition, or ""
	SecondBound    any
	Descending     bool // from the highest value to the lowest
	Count          int  // the most elements to return, or 0 for all
}

type rangeCondition struct {
	operator string
	bound    any
}

func (c rangeCondition) matches(value any) bool {
	switch c.operator {
	case "STARTS WITH", "ENDS WITH", "CONTAINS":
		text, isText := value.(string)
		part, _ := c.bound.(string)
		switch c.operator {
		case "STARTS WITH":
			return isText && strings.HasPrefix(text, part)
		case "ENDS WITH":
			return isText && strings.HasSuffix(text, part)
		}
		return isText && strings.Contains(text, part)
	}
	order, comparable := CompareIndexValues(value, c.bound)
	return comparable && IndexComparisonMatches(order, c.operator)
}

// isLower and isUpper tell whether no value below, or above, one that does not
// match can match.
func (c rangeCondition) isLower() bool { return strings.HasPrefix(c.operator, ">") }
func (c rangeCondition) isUpper() bool { return strings.HasPrefix(c.operator, "<") }

// inRange returns the elements whose value matches, in the order of the values.
func (x *propertyIndex) inRange(token, property string, wanted PropertyRange) []uint64 {
	conditions := []rangeCondition{{wanted.Operator, wanted.Bound}}
	if wanted.SecondOperator != "" {
		conditions = append(conditions, rangeCondition{wanted.SecondOperator, wanted.SecondBound})
	}
	tree, family := x.trees[propertyKey{token, property}], propertyValueFamily(wanted.Bound)
	if tree == nil || family == 0 {
		return nil
	}
	// The seek starts at the bound where the walk begins, and ends at the first
	// value beyond the other one.
	start := posting{family: family, lowest: true}
	if wanted.Descending {
		start = posting{family: family + 1, lowest: true}
	}
	for _, condition := range conditions {
		if propertyValueFamily(condition.bound) != family {
			return nil
		}
		if _, isText := condition.bound.(string); !isText && !condition.isLower() && !condition.isUpper() {
			return nil
		}
		at := posting{family: family, value: condition.bound}
		switch condition.operator {
		case ">", "<=":
			at.id = math.MaxUint64
		}
		switch {
		case !wanted.Descending && (condition.isLower() || condition.operator == "STARTS WITH") && postingLess(start, at),
			wanted.Descending && condition.isUpper() && postingLess(at, start):
			start = at
		}
	}
	var ids []uint64
	visit := func(entry posting) bool {
		if entry.family != family {
			return entry.family > family && wanted.Descending
		}
		for _, condition := range conditions {
			if condition.matches(entry.value) {
				continue
			}
			if _, comparable := CompareIndexValues(entry.value, condition.bound); !comparable {
				return true // NaN has a place in the order, but no comparison.
			}
			beyond := condition.isUpper()
			if wanted.Descending {
				beyond = condition.isLower()
			}
			if condition.operator == "STARTS WITH" {
				after, _ := CompareIndexValues(entry.value, condition.bound)
				beyond = after > 0 != wanted.Descending
			}
			return !beyond
		}
		ids = append(ids, entry.id)
		return len(ids) != wanted.Count
	}
	if wanted.Descending {
		tree.Descend(start, visit)
	} else {
		tree.Ascend(start, visit)
	}
	return ids
}

// NodeIDsByLabelProp returns the nodes with a label whose property can be equal
// to the value. Callers must still verify any remaining constraints.
func (s *InMemoryStorage) NodeIDsByLabelProp(label, key string, value any) []uint64 {
	s.buildNodeIndex()
	return s.nodeIndex.equal(label, key, value)
}

// NodeIDsByLabelPropRange returns candidates in ascending property-value order,
// allowing a matching ORDER BY to consume the index order.
func (s *InMemoryStorage) NodeIDsByLabelPropRange(label, key, operator string, bound any) []uint64 {
	s.buildNodeIndex()
	return s.nodeIndex.inRange(label, key, PropertyRange{Operator: operator, Bound: bound})
}

func (s *InMemoryStorage) NodeIDsInRange(label, key string, wanted PropertyRange) []uint64 {
	s.buildNodeIndex()
	return s.nodeIndex.inRange(label, key, wanted)
}

func (s *InMemoryStorage) RelIDsByTypeProp(typ, key string, value any) []uint64 {
	s.buildRelIndex()
	return s.relIndex.equal(typ, key, value)
}

func (s *InMemoryStorage) RelIDsByTypePropRange(typ, key, operator string, bound any) []uint64 {
	s.buildRelIndex()
	return s.relIndex.inRange(typ, key, PropertyRange{Operator: operator, Bound: bound})
}

func (s *InMemoryStorage) RelIDsInRange(typ, key string, wanted PropertyRange) []uint64 {
	s.buildRelIndex()
	return s.relIndex.inRange(typ, key, wanted)
}
