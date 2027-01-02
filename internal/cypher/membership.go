package cypher

import (
	"math"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// membership keeps lists that the predicate IN reads again and again.
type membership struct {
	constants map[*Expr]*constantList // by the first part of their expression
	recent    [4]recentList
	next      int // the place in recent for a new list
}

// constantList is the value of a list expression, if it is the same for all rows.
type constantList struct {
	constant, known bool
	value           any
}

// recentList counts how often IN looks in a list.
type recentList struct {
	first *any
	count int
	uses  int
	set   *listSet
}

// shortList is the number of elements up to which reading a list is fast enough.
const shortList = 16

// evalIn is the predicate IN.
func (c *EvalCtx) evalIn(r row, in BinExpr) (any, error) {
	value, err := evalExpr(r, c, in.L)
	if err != nil {
		return nil, err
	}
	list, steady, err := c.listOfIn(r, in.R)
	if err != nil || list == nil {
		return nil, err
	}
	items := itemsOf(list)
	if steady && len(items) > shortList {
		if set := c.membership.setOf(items); set != nil {
			return set.contains(value), nil
		}
	}
	return listContains(items, value), nil
}

// listOfIn returns the value of a list expression, and whether other rows
// probably have the same one.
func (c *EvalCtx) listOfIn(r row, expression Expr) (list any, steady bool, err error) {
	var first *Expr
	switch value := expression.(type) {
	case VarExpr, ParamExpr:
		steady = true
	case ListExpr:
		if len(value.Elems) != 0 {
			first = &value.Elems[0]
		}
	case CallExpr:
		if len(value.Args) != 0 {
			first = &value.Args[0]
		}
	}
	if first == nil {
		list, err = evalExpr(r, c, expression)
		return list, steady, err
	}
	kept := c.membership.constants[first]
	if kept == nil {
		kept = &constantList{constant: givesSameValue(expression) && len(referencedVariables(expression)) == 0}
		if c.membership.constants == nil {
			c.membership.constants = map[*Expr]*constantList{}
		}
		c.membership.constants[first] = kept
	}
	if kept.known {
		return kept.value, true, nil
	}
	list, err = evalExpr(r, c, expression)
	if err == nil && kept.constant {
		kept.known, kept.value = true, list
	}
	return list, kept.constant, err
}

// setOf returns a set for a list that it has seen before, or nil.
func (m *membership) setOf(list []any) *listSet {
	for i := range m.recent {
		known := &m.recent[i]
		if known.first != &list[0] || known.count != len(list) {
			continue
		}
		if known.uses++; known.set == nil && known.uses > 2 {
			known.set = newListSet(list)
		}
		return known.set
	}
	m.recent[m.next] = recentList{first: &list[0], count: len(list), uses: 1}
	m.next = (m.next + 1) % len(m.recent)
	return nil
}

// listSet finds simple values in a list without reading all of it.
type listSet struct {
	list   []any
	simple map[any][]any // the elements with the same key
	others []any
}

func newListSet(list []any) *listSet {
	set := &listSet{list: list, simple: make(map[any][]any, len(list))}
	for _, element := range list {
		if key, ok := simpleKey(element); ok {
			set.simple[key] = append(set.simple[key], element)
		} else {
			set.others = append(set.others, element)
		}
	}
	return set
}

// simpleKey returns a key that equal values have in common. Other values can
// have it too.
func simpleKey(value any) (key any, ok bool) {
	switch value := value.(type) {
	case int64:
		return float64(value), true
	case float64:
		return value, !math.IsNaN(value)
	case string, bool:
		return value, true
	case *graph.Node:
		return elementKey{'n', value.Source, value.ID}, true
	case *graph.Relationship:
		return elementKey{'r', value.Source, value.ID}, true
	}
	return nil, false
}

type elementKey struct {
	kind   rune
	source uint32
	id     uint64
}

// contains is listContains.
func (s *listSet) contains(value any) any {
	key, ok := simpleKey(value)
	if !ok {
		return listContains(s.list, value)
	}
	if found := s.simple[key]; len(found) != 0 && listContains(found, value) == true {
		return true
	}
	return listContains(s.others, value)
}
