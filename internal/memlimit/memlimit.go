// Package memlimit stops queries before the process runs out of memory. Without
// it, one query with a huge list ends the whole server.
package memlimit

import (
	"bufio"
	"bytes"
	"fmt"
	"math"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

const (
	gibibyte = 1 << 30
	// checkInterval is the time between two reads of the memory in use.
	checkInterval = 20 * time.Millisecond
	// smallAllocation does not need a check of its own.
	smallAllocation = 64 << 20
)

// Error is the error of a query that needs more memory than there is.
type Error struct{ message string }

func (e *Error) Error() string                { return "cypher: " + e.message }
func (e *Error) GQLStatus() *gqlstatus.Status { return gqlstatus.New("51N72") }

var (
	lastCheck atomic.Int64
	collect   sync.Mutex // one garbage collection at a time is enough
	total     = sync.OnceValue(totalMemory)
	// testLimit replaces the limit of the machine in tests.
	testLimit atomic.Uint64
)

// SetForTest sets the limit for the memory of all values, until the returned
// function runs.
func SetForTest(limit uint64) func() {
	testLimit.Store(limit)
	return func() { testLimit.Store(0) }
}

// Start makes the garbage collector work harder near the limit. A server calls it
// once; a program that embeds the database keeps its own settings.
func Start() { debug.SetMemoryLimit(int64(min(heapLimit(), math.MaxInt64))) }

// Check returns an error if the memory is almost full. It is cheap enough for
// loops, because it reads the memory in use at most every 20 milliseconds.
func Check() error {
	now, last := time.Now().UnixNano(), lastCheck.Load()
	if now-last < int64(checkInterval) || !lastCheck.CompareAndSwap(last, now) {
		return nil
	}
	return reserve(0)
}

// Reserve returns an error if there is no room for a value of this size.
func Reserve(size uint64) error {
	if size < smallAllocation && testLimit.Load() == 0 {
		return nil
	}
	return reserve(size)
}

func reserve(size uint64) error {
	limit := heapLimit()
	if used := heapInUse(); fits(used, size, limit) && !machineIsFull(size, 1) {
		return nil
	}
	collect.Lock()
	defer collect.Unlock()
	debug.FreeOSMemory() // collects the garbage first
	used := heapInUse()
	// The collection must have freed a good part, or the next check would
	// collect again.
	if fits(used, size, limit/5*4) && !machineIsFull(size, 1.5) {
		return nil
	}
	if size == 0 {
		return &Error{fmt.Sprintf("The query needs too much memory. The limit is %s. Currently using %s.", readable(limit), readable(used))}
	}
	return &Error{fmt.Sprintf("The allocation of an extra %s would use more than the limit %s. Currently using %s.",
		readable(size), readable(limit), readable(used))}
}

// Limit returns how much memory all values can take.
func Limit() uint64 { return heapLimit() }

// PoolIsFull returns the error of a value without room in a part of the memory
// that has its own limit.
func PoolIsFull(pool string, size, limit uint64) error {
	return &Error{fmt.Sprintf("The allocation of an extra %s would use more than the limit %s of the memory pool `%s`.", readable(size), readable(limit), pool)}
}

// OverLimit returns the error of a transaction without room in the memory that a
// setting gives it.
func OverLimit(setting string, size, limit, used uint64) error {
	return &Error{fmt.Sprintf("The allocation of an extra %s would use more than the limit %s. Currently using %s. The setting %s has the limit.",
		readable(size), readable(limit), readable(used), setting)}
}

func fits(used, size, limit uint64) bool { return used <= limit && size <= limit-used }

// heapLimit leaves a quarter of the memory, but at most 4 GiB, for everything
// that is not a value. GOMEMLIMIT can set a lower limit.
func heapLimit() uint64 {
	if limit := testLimit.Load(); limit != 0 {
		return limit
	}
	limit := uint64(math.MaxUint64)
	if memory := total(); memory != 0 {
		limit = memory - min(memory/4, 4*gibibyte)
	}
	return min(limit, uint64(debug.SetMemoryLimit(-1)))
}

// machineIsFull reports whether other programs have left too little memory. The
// factor raises the part that must stay free.
func machineIsFull(size uint64, factor float64) bool {
	available, memory := meminfo("MemAvailable:"), total()
	if available == 0 || memory == 0 || testLimit.Load() != 0 {
		return false
	}
	// A small process is not the one that fills the memory.
	if size == 0 && heapInUse() < memory/10 {
		return false
	}
	reserved := uint64(factor * float64(min(memory/10, gibibyte)))
	return !fits(reserved, size, available)
}

func heapInUse() uint64 {
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(sample)
	if sample[0].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	return sample[0].Value.Uint64()
}

// totalMemory is the memory of the machine or of the container, or zero if the
// system does not tell.
func totalMemory() uint64 {
	if runtime.GOOS != "linux" {
		return 0
	}
	memory := meminfo("MemTotal:")
	for _, file := range []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"} {
		text, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		limit, err := strconv.ParseUint(strings.TrimSpace(string(text)), 10, 64)
		if err == nil && limit != 0 && (memory == 0 || limit < memory) {
			memory = limit
		}
	}
	return memory
}

// meminfo reads a line of /proc/meminfo, or returns zero.
func meminfo(name string) uint64 {
	text, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for lines := bufio.NewScanner(bytes.NewReader(text)); lines.Scan(); {
		fields := strings.Fields(lines.Text())
		if len(fields) >= 2 && fields[0] == name {
			kibibytes, _ := strconv.ParseUint(fields[1], 10, 64)
			return kibibytes << 10
		}
	}
	return 0
}

func readable(size uint64) string {
	value := float64(size) / (1 << 20)
	unit := "MiB"
	if value >= 1024 {
		value, unit = value/1024, "GiB"
	}
	return fmt.Sprintf("%.1f %s", value, unit)
}
