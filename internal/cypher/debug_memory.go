package cypher

import (
	"strconv"
	"sync/atomic"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/memlimit"
)

// debuggerMemory is about how many bytes the events take that wait for their
// clients. They have a limit of their own, so that who debugs a query does not
// take the memory from the others.
var debuggerMemory atomic.Int64

var debuggerMemoryLimit = func() int64 { return int64(min(memlimit.Limit()/10, 1<<62)) }

func takeDebuggerMemory(size int64) error {
	if limit := debuggerMemoryLimit(); debuggerMemory.Add(size) > limit {
		debuggerMemory.Add(-size)
		return memlimit.PoolIsFull("Cypher Debugger", uint64(size), uint64(limit))
	}
	return nil
}

// memoryOf returns about how many bytes an event or a value in it takes.
func memoryOf(value any) int64 {
	const header = 48
	switch value := value.(type) {
	case string:
		return 16 + int64(len(value))
	case []any:
		size := int64(header)
		for _, item := range value {
			size += memoryOf(item)
		}
		return size
	case PathValue:
		return memoryOf([]any(value))
	case map[string]any:
		size := int64(header)
		for key, item := range value {
			size += memoryOf(key) + memoryOf(item)
		}
		return size
	case *graph.Node:
		size := header + memoryOf(value.Props)
		for _, label := range value.Labels {
			size += memoryOf(label)
		}
		return size
	case *graph.Relationship:
		return header + memoryOf(value.Type) + memoryOf(value.Props)
	case graph.ByteArray:
		return header + int64(len(value))
	}
	return header // also for the temporal values
}

func debuggerMemoryPool() []any {
	limit := uint64(debuggerMemoryLimit())
	used := uint64(max(debuggerMemory.Load(), 0))
	free := limit - min(used, limit)
	number := func(bytes uint64) string { return strconv.FormatUint(bytes, 10) }
	return []any{
		"Cypher Debugger", nil, formatRuntimeMemory(used), number(used), formatRuntimeMemory(0), number(0),
		formatRuntimeMemory(free), number(free), formatRuntimeMemory(limit), number(limit),
	}
}
