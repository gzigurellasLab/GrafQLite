package metrics

import (
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Process measures the process of the server. The zero value is ready.
type Process struct {
	mu                 sync.Mutex
	measured           time.Time
	used, busy, passed float64 // the processor time of this process, of all, and the one that has passed
	load, systemLoad   float64
}

const (
	heapObjects = "/memory/classes/heap/objects:bytes"
	heapUnused  = "/memory/classes/heap/unused:bytes"
	heapFree    = "/memory/classes/heap/free:bytes"
	collecting  = "/cpu/classes/gc/total:cpu-seconds"
	collections = "/gc/cycles/total:gc-cycles"
)

// Metrics returns the metrics of the process. Those that only Linux has are
// missing elsewhere.
func (p *Process) Metrics() []Metric {
	samples := []metrics.Sample{{Name: heapObjects}, {Name: heapUnused}, {Name: heapFree}, {Name: collecting}, {Name: collections}}
	metrics.Read(samples)
	size := func(i int) float64 { return float64(samples[i].Value.Uint64()) }
	var pauses debug.GCStats
	debug.ReadGCStats(&pauses)
	found := []Metric{
		{"dbms.vm.heap.used", Gauge, "Bytes of the objects in memory.", size(0), Distribution{}},
		{"dbms.vm.heap.committed", Gauge, "Bytes that the server has reserved for objects.", size(0) + size(1) + size(2), Distribution{}},
		{"dbms.vm.heap.max", Gauge, "The limit of the memory in bytes.", float64(debug.SetMemoryLimit(-1)), Distribution{}},
		{"dbms.vm.gc.time.go", Counter, "Milliseconds of processor time for garbage collection.", samples[3].Value.Float64() * 1000, Distribution{}},
		{"dbms.vm.gc.count.go", Counter, "The number of garbage collections.", size(4), Distribution{}},
		{"dbms.vm.pause_time", Counter, "Milliseconds in which garbage collection stopped the server.", float64(pauses.PauseTotal) / 1e6, Distribution{}},
		{"dbms.vm.threads.virtual", Gauge, "The number of goroutines.", float64(runtime.NumGoroutine()), Distribution{}},
	}
	add := func(name, help string, value float64) {
		found = append(found, Metric{Name: name, Kind: Gauge, Help: help, Value: value})
	}
	if open, err := os.ReadDir("/proc/self/fd"); err == nil {
		add("dbms.vm.file.descriptors.count", "The number of open files and connections.", float64(len(open)))
	}
	if limit, known := openFileLimit(); known {
		add("dbms.vm.file.descriptors.maximum", "How many files and connections can be open.", limit)
	}
	if status := processStatus(); status != nil {
		add("dbms.vm.threads", "The number of threads.", status[17])
		process, system := p.loads(status[11] + status[12])
		add("dbms.vm.cpu_load.process", "The part of all processors that the server uses, from 0 to 1.", process)
		add("dbms.vm.cpu_load.system", "The part of all processors that is in use, from 0 to 1.", system)
	}
	return found
}

// processStatus returns the fields of /proc/self/stat after the name of the
// program, or nil.
func processStatus() []float64 {
	data, err := os.ReadFile(filepath.Join("/proc", "self", "stat"))
	text := string(data)
	if err != nil || !strings.Contains(text, ") ") {
		return nil
	}
	fields := strings.Fields(text[strings.LastIndex(text, ") ")+2:])
	if len(fields) < 20 {
		return nil
	}
	return numbers(fields)
}

func numbers(fields []string) []float64 {
	values := make([]float64, len(fields))
	for i, field := range fields {
		values[i], _ = strconv.ParseFloat(field, 64)
	}
	return values
}

func openFileLimit() (limit float64, known bool) {
	data, _ := os.ReadFile("/proc/self/limits")
	_, rest, found := strings.Cut(string(data), "Max open files")
	if fields := strings.Fields(rest); found && len(fields) != 0 {
		value, err := strconv.ParseFloat(fields[0], 64)
		return value, err == nil
	}
	return 0, false
}

// loads returns the loads since the last measurement, which lasts at least a
// second. The first one is since the start of the system.
func (p *Process) loads(used float64) (process, system float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if time.Since(p.measured) < time.Second {
		return p.load, p.systemLoad
	}
	data, err := os.ReadFile("/proc/stat")
	first, _, _ := strings.Cut(string(data), "\n")
	fields := strings.Fields(first)
	if err != nil || len(fields) < 9 {
		return 0, 0
	}
	passed := 0.0
	times := numbers(fields[1:9]) // those after them are parts of these
	for _, one := range times {
		passed += one
	}
	busy := passed - times[3] - times[4] // idle, and waiting for disks
	if since := passed - p.passed; since > 0 {
		p.load = min(max((used-p.used)/since, 0), 1)
		p.systemLoad = min(max((busy-p.busy)/since, 0), 1)
	}
	p.measured, p.used, p.busy, p.passed = time.Now(), used, busy, passed
	return p.load, p.systemLoad
}
