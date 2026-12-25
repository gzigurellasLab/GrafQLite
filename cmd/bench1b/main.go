// Command bench1b loads a large directed graph into GrafQLite's compact CSR (DenseStorage) engine and traverses all of its
// edges through the real Cypher executor, reporting wall-clock time and peak RSS. It is used to compare single-instance
// edge-traversal performance against Neo4j at 1B-node / 1B-edge scale.
//
// Usage: bench1b [nodes] [edges]   (defaults: 1e9 nodes, 1e9 edges)
package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// mix is splitmix64 — a fast deterministic scramble used to choose each edge's target so the graph is a random functional
// digraph (avg out-degree 1, realistic locality) rather than an ordered ring.
func mix(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

// peakRSSMB reads the process's high-water-mark resident set size from /proc/self/status.
func peakRSSMB() int64 {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return -1
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "VmHWM:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				v, _ := strconv.ParseInt(fields[1], 10, 64)
				return v / 1024 // kB -> MB
			}
		}
	}
	return -1
}

func main() {
	n := uint64(1_000_000_000)
	m := uint64(1_000_000_000)
	if len(os.Args) > 1 {
		v, err := strconv.ParseUint(os.Args[1], 10, 64)
		if err != nil || v == 0 {
			fmt.Fprintln(os.Stderr, "usage: bench1b [nodes] [edges]")
			os.Exit(2)
		}
		n = v
	}
	if len(os.Args) > 2 {
		v, err := strconv.ParseUint(os.Args[2], 10, 64)
		if err != nil || v == 0 {
			fmt.Fprintln(os.Stderr, "usage: bench1b [nodes] [edges]")
			os.Exit(2)
		}
		m = v
	}

	// --- Build the dense graph in one tight pass. -------------------------------
	tLoad := time.Now()
	dense := graph.NewDense()
	dense.ReserveNodes(int(n))
	// Nodes are intentionally left unlabeled (the scan uses an anonymous start node), so no per-node payload arrays are
	// allocated — peak memory stays at the size of the edge arrays alone.
	for i := 0; i < int(m); i++ {
		dense.AddEdge("E", uint64(i), mix(uint64(i))%n)
	}
	dense.BuildCSR()
	loadSecs := time.Since(tLoad).Seconds()

	g := graph.NewWithEngine(dense)

	// --- Traverse all edges through the real Cypher executor (streaming fast path). ---
	q, err := cypher.Parse(`MATCH ()-[r:E]->() RETURN count(r) AS total`)
	if err != nil {
		fmt.Fprintln(os.Stderr, "parse error:", err)
		os.Exit(1)
	}

	tScan := time.Now()
	res, err := cypher.ExecParams(g, q, nil)
	scanSecs := time.Since(tScan).Seconds()
	if err != nil {
		fmt.Fprintln(os.Stderr, "exec error:", err)
		os.Exit(1)
	}

	var total int64 = -1
	if len(res.Rows) > 0 && len(res.Rows[0]) > 0 {
		switch v := res.Rows[0][0].(type) {
		case int64:
			total = v
		case int:
			total = int64(v)
		}
	}

	fmt.Printf("nodes=%d edges=%d\n", n, m)
	fmt.Printf("load_time=%.2fs\n", loadSecs)
	fmt.Printf("scan_time=%.3fs  (%.0f edges/s)\n", scanSecs, float64(m)/scanSecs)
	fmt.Printf("count(r)=%d (expected %d)%s\n", total, m, okMark(total == int64(m)))
	fmt.Printf("peak_rss_mb=%d\n", peakRSSMB())
}

func okMark(b bool) string {
	if b {
		return "  [OK]"
	}
	return "  [MISMATCH!]"
}
