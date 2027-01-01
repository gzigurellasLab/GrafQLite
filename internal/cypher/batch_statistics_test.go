package cypher

import (
	"reflect"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestBatchStatistics(t *testing.T) {
	begin := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(seconds int) time.Time { return begin.Add(time.Duration(seconds) * time.Second) }
	s := &batchStatistics{limit: 2}
	s.enqueue(3, at(0))
	first := s.start(at(0), at(0), false)
	second := s.start(at(0), at(1), false)
	if got := (batchStatisticsList{s}).progress(at(2)); got["concurrentTransactionsAvgConcurrency"] != 0.0 || got["concurrentTransactionsPeakConcurrency"] != int64(2) ||
		got["concurrentTransactionsAvgQueuedBatches"] != 1.5 {
		t.Errorf("progress before the first batch ends = %v", got)
	}
	s.end(first, at(4), true)
	third := s.start(at(0), at(4), false)
	s.end(second, at(5), false)
	second = s.start(at(6), at(6), true) // after an error and a pause
	s.end(second, at(8), true)
	s.end(third, at(8), true)
	want := map[string]any{
		"concurrencyLimit": int64(2), "peakConcurrency": int64(2), "avgConcurrency": 14.0 / 8, // 4 + 4 + 2 + 4 seconds
		"peakQueuedBatches": int64(3), "avgQueuedBatches": 5.0 / 8, // 0 + 1 + 4 seconds
		"peakStartGapNanos": int64(4e9), "avgStartGapNanos": 5e9 / 4,
		"batchesQueued": int64(4), "batchesStarted": int64(4),
		"innerTransactionsStarted": int64(4), "innerTransactionsCommitted": int64(3), "retries": int64(1),
	}
	if got := s.profile(); !reflect.DeepEqual(got, want) {
		t.Errorf("profile = %v\nwant %v", got, want)
	}
	if got, want := (batchStatisticsList{s, {limit: 5}}).progress(at(20)), map[string]any{
		"concurrentTransactionsConcurrencyLimit": int64(5), "concurrentTransactionsPeakConcurrency": int64(2), "concurrentTransactionsAvgConcurrency": 14.0 / 8,
		"concurrentTransactionsPeakQueuedBatches": int64(3), "concurrentTransactionsAvgQueuedBatches": 5.0 / 8, "concurrentTransactionsRetries": int64(1),
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("progress = %v\nwant %v", got, want)
	}
}

// statisticsOf returns the statistics in a profile, from the first subquery to
// the last.
func statisticsOf(plan map[string]any) []map[string]any {
	var found []map[string]any
	children, _ := plan["children"].([]any)
	for _, child := range children {
		found = append(found, statisticsOf(child.(map[string]any))...)
	}
	if args, _ := plan["args"].(map[string]any); args["concurrent-transactions"] != nil {
		found = append(found, args["concurrent-transactions"].(map[string]any))
	}
	return found
}

func TestProfileOfConcurrentTransactions(t *testing.T) {
	for query, want := range map[string][][4]int64{ // limit, batches, committed, retries
		`UNWIND range(1, 500) AS i CALL (i) { CREATE (:N {i: i}) } IN 3 CONCURRENT TRANSACTIONS OF 100 ROWS`:                                      {{3, 5, 5, 0}},
		`UNWIND [1, 0, 2] AS i CALL (i) { RETURN 1 / i AS x } IN 2 CONCURRENT TRANSACTIONS OF 1 ROW ON ERROR CONTINUE RETURN x`:                   {{2, 3, 2, 0}},
		`UNWIND [] AS i CALL (i) { CREATE (:N {i: i}) } IN 2 CONCURRENT TRANSACTIONS`:                                                             {{2, 0, 0, 0}},
		`UNWIND range(1, 500) AS i CALL (i) { CREATE (:N {i: i}) } IN TRANSACTIONS OF 100 ROWS`:                                                   nil,
		`UNWIND [1, 2] AS i CALL (i) { CREATE (:N) } IN 3 CONCURRENT TRANSACTIONS OF 1 ROW CALL (i) { CREATE (:N) } IN 4 CONCURRENT TRANSACTIONS`: {{3, 2, 2, 0}, {4, 1, 1, 0}},
	} {
		result, err := Exec(graph.New(), mustParse(t, "CYPHER 25 PROFILE "+query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
			continue
		}
		var got [][4]int64
		for _, s := range statisticsOf(result.Profile) {
			got = append(got, [4]int64{s["concurrencyLimit"].(int64), s["batchesStarted"].(int64), s["innerTransactionsCommitted"].(int64), s["retries"].(int64)})
			if peak := s["peakConcurrency"].(int64); peak > s["concurrencyLimit"].(int64) || s["avgConcurrency"].(float64) > float64(peak) || (peak == 0) != (s["batchesStarted"] == int64(0)) {
				t.Errorf("%s: %v", query, s)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", query, got, want)
		}
	}
}

func TestProgressOfConcurrentTransactions(t *testing.T) {
	progress := NewQueryProgress()
	query := mustParse(t, `UNWIND range(1, 500) AS i CALL (i) { CREATE (:N {i: i}) } IN 3 CONCURRENT TRANSACTIONS OF 100 ROWS`)
	if _, err := ExecParams(graph.New(), query, Params{QueryProgressParam: progress}); err != nil {
		t.Fatal(err)
	}
	if got := progress.Snapshot(); got["concurrentTransactionsConcurrencyLimit"] != int64(3) || got["concurrentTransactionsRetries"] != int64(0) || len(got) != 17 {
		t.Errorf("progress = %v", got)
	}
}
