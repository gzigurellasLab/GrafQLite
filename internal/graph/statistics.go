package graph

import (
	"fmt"
	"sync"
)

const (
	// directStatistic is the number of elements that a statistic may read each
	// time that it is needed.
	directStatistic = 1000
	// statisticDivergence is the part of these elements, as a divisor, that can
	// change before a statistic is read again.
	statisticDivergence = 10
	maximumStatistics   = 4096
)

// statistics keeps numbers for the planner that need a read of many elements.
// All versions of a graph share them: they are estimates, and can be older than
// the version that uses them.
type statistics struct {
	mu     sync.Mutex
	values map[string]statistic
}

type statistic struct {
	value  any
	writes uint64
}

// storesStatistics is an engine that keeps statistics. The number of its writes
// tells how old they are.
type storesStatistics interface {
	statistics() (*statistics, uint64)
}

func (s *InMemoryStorage) statistics() (*statistics, uint64) {
	return s.stats, s.nodes.writes + s.rels.writes
}

// Statistic returns the result of read, which counts something among the given
// number of elements. The key identifies what it counts. For a large number the
// result can be from an earlier call, until a tenth of the elements changed.
func Statistic[T any](g *Graph, elements int, read func() T, key ...any) T {
	engine, keeps := g.e.(storesStatistics)
	if !keeps || elements < directStatistic {
		return read()
	}
	kept, writes := engine.statistics()
	name := fmt.Sprintf("%#v", key)
	kept.mu.Lock()
	known, exists := kept.values[name]
	kept.mu.Unlock()
	if age := max(known.writes, writes) - min(known.writes, writes); exists && age <= uint64(elements/statisticDivergence) {
		return known.value.(T)
	}
	value := read()
	kept.mu.Lock()
	defer kept.mu.Unlock()
	if kept.values == nil || len(kept.values) >= maximumStatistics {
		kept.values = map[string]statistic{}
	}
	kept.values[name] = statistic{value, writes}
	return value
}
