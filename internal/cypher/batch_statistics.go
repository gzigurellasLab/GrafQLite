package cypher

import (
	"strings"
	"sync"
	"time"
)

// batchStatistics tells how many batches of CALL { ... } IN CONCURRENT
// TRANSACTIONS ran and waited at the same time. A nil value counts nothing.
type batchStatistics struct {
	limit int

	mu                      sync.Mutex
	running, peakRunning    int
	queued, peakQueued      int
	firstQueued, firstStart time.Time
	lastEnd                 time.Time
	ran                     time.Duration // by all batches that ended
	waited                  time.Duration // by all batches until queueChanged
	queueChanged            time.Time
	gaps, peakGap           time.Duration
	enqueued, started       int64
	committed, retries      int64
}

// enqueue counts batches that are complete and wait to start.
func (s *batchStatistics) enqueue(batches int, now time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.changeQueue(batches, now)
}

func (s *batchStatistics) changeQueue(batches int, now time.Time) {
	if s.firstQueued.IsZero() {
		s.firstQueued, s.queueChanged = now, now
	}
	s.waited += time.Duration(s.queued) * now.Sub(s.queueChanged)
	s.queueChanged = now
	s.queued += batches
	s.peakQueued = max(s.peakQueued, s.queued)
	s.enqueued += int64(max(batches, 0))
}

// start counts an attempt to run a batch that was queued at some time, and
// returns when it begins. A batch that runs again was not in the queue.
func (s *batchStatistics) start(queued, now time.Time, again bool) time.Time {
	if s == nil {
		return now
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if again {
		s.retries++
		s.changeQueue(1, now)
	}
	s.changeQueue(-1, now)
	if s.firstStart.IsZero() {
		s.firstStart = now
	}
	s.started++
	s.running++
	s.peakRunning = max(s.peakRunning, s.running)
	s.gaps += now.Sub(queued)
	s.peakGap = max(s.peakGap, now.Sub(queued))
	return now
}

// end counts the end of an attempt that began at some time.
func (s *batchStatistics) end(began, now time.Time, committed bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running--
	s.ran += now.Sub(began)
	s.lastEnd = now
	if committed {
		s.committed++
	}
}

// clear removes the batches that will not run because of an error.
func (s *batchStatistics) clear(now time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.queued > 0 {
		s.changeQueue(-s.queued, now)
	}
}

// average returns how many batches there were on average between two times, if
// this is how long all of them were there.
func average(all time.Duration, from, to time.Time) float64 {
	if from.IsZero() || !to.After(from) {
		return 0
	}
	return float64(all) / float64(to.Sub(from))
}

// profile returns the statistics under the names that they have in PROFILE.
func (s *batchStatistics) profile() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	gap := 0.0
	if s.started > 0 {
		gap = float64(s.gaps) / float64(s.started)
	}
	return map[string]any{
		"concurrencyLimit": int64(s.limit), "peakConcurrency": int64(s.peakRunning), "avgConcurrency": average(s.ran, s.firstStart, s.lastEnd),
		"peakQueuedBatches": int64(s.peakQueued), "avgQueuedBatches": average(s.waited, s.firstQueued, s.lastEnd),
		"peakStartGapNanos": int64(s.peakGap), "avgStartGapNanos": gap,
		"batchesQueued": s.enqueued, "batchesStarted": s.started,
		"innerTransactionsStarted": s.started, "innerTransactionsCommitted": s.committed, "retries": s.retries,
	}
}

// batchStatisticsList has the statistics of the subqueries of a query.
type batchStatisticsList []*batchStatistics

// progress returns the statistics of a query under the names that they have in
// SHOW TRANSACTIONS. It returns nil for a query without such a subquery.
func (l batchStatisticsList) progress(now time.Time) map[string]any {
	if len(l) == 0 {
		return nil
	}
	var all batchStatistics
	earliest := func(a, b time.Time) time.Time {
		if a.IsZero() || !b.IsZero() && b.Before(a) {
			return b
		}
		return a
	}
	var queueEnd time.Time
	for _, s := range l {
		s.mu.Lock()
		all.limit, all.peakRunning, all.peakQueued = max(all.limit, s.limit), max(all.peakRunning, s.peakRunning), max(all.peakQueued, s.peakQueued)
		all.ran, all.retries = all.ran+s.ran, all.retries+s.retries
		all.firstStart, all.firstQueued = earliest(all.firstStart, s.firstStart), earliest(all.firstQueued, s.firstQueued)
		end := s.lastEnd
		if s.running > 0 || s.queued > 0 {
			end = now
		}
		all.waited += s.waited + time.Duration(s.queued)*now.Sub(s.queueChanged)
		if s.lastEnd.After(all.lastEnd) {
			all.lastEnd = s.lastEnd
		}
		if end.After(queueEnd) {
			queueEnd = end
		}
		s.mu.Unlock()
	}
	return map[string]any{
		"concurrentTransactionsConcurrencyLimit":  int64(all.limit),
		"concurrentTransactionsPeakConcurrency":   int64(all.peakRunning),
		"concurrentTransactionsAvgConcurrency":    average(all.ran, all.firstStart, all.lastEnd),
		"concurrentTransactionsPeakQueuedBatches": int64(all.peakQueued),
		"concurrentTransactionsAvgQueuedBatches":  average(all.waited, all.firstQueued, queueEnd),
		"concurrentTransactionsRetries":           all.retries,
	}
}

// profileConcurrency adds the statistics to the operators of a profile. They
// have the order in which the subqueries began.
func profileConcurrency(plan map[string]any, statistics batchStatisticsList) batchStatisticsList {
	children, _ := plan["children"].([]any)
	for _, child := range children {
		if child, ok := child.(map[string]any); ok {
			statistics = profileConcurrency(child, statistics)
		}
	}
	operator, _ := plan["operatorType"].(string)
	args, _ := plan["args"].(map[string]any)
	details, _ := args["Details"].(string)
	if len(statistics) == 0 || !strings.HasPrefix(operator, "Transaction") || strings.HasPrefix(details, "IN TRANSACTIONS") {
		return statistics
	}
	args["concurrent-transactions"] = statistics[0].profile()
	return statistics[1:]
}
