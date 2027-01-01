package cypher

import (
	"maps"
	"strings"
	"sync"
	"time"
)

// mostWaitingEvents is how many events wait for a slow client before the
// queries wait for it.
const mostWaitingEvents = 1000

// debugStream brings events of queries to the connection of a client.
type debugStream struct {
	leave func() // takes the stream from where the events come

	mu      sync.Mutex
	changed chan struct{} // closes at the next change
	events  []map[string]any
	lost    int64 // the events for which there was no room
	late    bool  // nobody waits for the client until it has read events
	ended   bool
}

func newDebugStream() *debugStream { return &debugStream{changed: make(chan struct{})} }

func (s *debugStream) wake() {
	close(s.changed)
	s.changed = make(chan struct{})
}

// send adds an event. If there is no room, it waits until the client has read
// events, and drops the event if that takes too long. A limit below 0 is none.
func (s *debugStream) send(event map[string]any, limit time.Duration, cancel Cancellation) error {
	started := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for !s.ended {
		if len(s.events) < mostWaitingEvents {
			if s.lost != 0 {
				s.events = append(s.events, map[string]any{"type": "EventsLost", "events": s.lost})
			}
			s.events, s.lost, s.late = append(s.events, event), 0, false
			s.wake()
			return nil
		}
		if limit == 0 || s.late || limit > 0 && time.Since(started) >= limit {
			s.lost++
			s.late = s.late || limit != 0
			return nil
		}
		changed, wait := s.changed, 20*time.Millisecond
		if limit > 0 {
			wait = min(wait, limit)
		}
		s.mu.Unlock()
		select {
		case <-changed:
		case <-time.After(wait):
		}
		cancelled := cancel != nil && cancel.IsCancelled()
		s.mu.Lock()
		if cancelled {
			return ErrQueryTerminated
		}
	}
	return nil
}

func endOfStream(reason string) map[string]any {
	return map[string]any{"type": "EndOfStream", "stopReason": reason}
}

// end sends the last event.
func (s *debugStream) end(last map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	if s.lost != 0 {
		s.events = append(s.events, map[string]any{"type": "EventsLost", "events": s.lost})
	}
	s.events = append(s.events, last)
	s.ended = true
	s.wake()
}

// next returns the events that wait, or those that come within a time, and
// whether there can be more.
func (s *debugStream) next(wait time.Duration) (rows [][]any, more bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.events) == 0 && !s.ended {
		changed := s.changed
		s.mu.Unlock()
		select {
		case <-changed:
		case <-time.After(wait):
		}
		s.mu.Lock()
	}
	for _, event := range s.events {
		rows = append(rows, []any{event})
	}
	if len(rows) != 0 {
		s.events = nil
		s.wake()
	}
	return rows, !s.ended
}

// LiveResultsParam tells that the caller can read Result.Live.
const LiveResultsParam = "__gql.liveResults"

// LiveRows are the rows of a query that come while the client reads them.
type LiveRows struct {
	call *liveCall
	run  func() (*Result, error)
}

// liveCall is the call of a procedure whose rows come one after the other. The
// query runs again for the rows that have come.
type liveCall struct {
	source *debugStream
	rows   [][]any
}

const liveCallParam = "__gql.liveCall"

// Next returns the rows that come within a time, and whether there can be more.
func (l *LiveRows) Next(wait time.Duration) ([][]any, bool, error) {
	rows, more := l.call.source.next(wait)
	if len(rows) == 0 {
		return nil, more, nil
	}
	l.call.rows = rows
	result, err := l.run()
	if err != nil {
		l.Close()
		return nil, false, err
	}
	return result.WireRows(), more, nil
}

// Close ends the rows. The caller must do this once it reads no more.
func (l *LiveRows) Close() { l.call.source.leave() }

// execLive runs a query so that its result can be live.
func execLive(q *Query, params Params, execute func(Params) (*Result, error)) (*Result, error) {
	params = maps.Clone(params)
	delete(params, LiveResultsParam)
	if !canBeLive(q) {
		return execute(params)
	}
	call := &liveCall{}
	params[liveCallParam] = call
	run := func() (*Result, error) { return execute(maps.Clone(params)) }
	result, err := run()
	if call.source == nil {
		return result, err
	}
	if err != nil {
		call.source.leave()
		return nil, err
	}
	result.Live = &LiveRows{call, run}
	return result, nil
}

// canBeLive reports whether a query only passes the rows of a debug stream.
func canBeLive(q *Query) bool {
	if q.Union != nil || q.NextQuery != nil || q.Explain || q.Profile || q.Options[debugSessionOption] != "" || len(q.Clauses) == 0 {
		return false
	}
	call, ok := q.Clauses[0].(CallClause)
	if !ok || call.Optional || !isDebugStream(call.Proc) {
		return false
	}
	for index, clause := range q.Clauses[1:] {
		returned, last := clause.(ReturnClause)
		if last && index == len(q.Clauses)-2 {
			clause = WithClause{Projection: returned.Projection}
		}
		if !passesRows(clause) || readsGraph(clause) {
			return false
		}
	}
	return true
}

func isDebugStream(procedure string) bool {
	return strings.EqualFold(procedure, "debug.event.stream") || strings.EqualFold(procedure, "debug.query.stream")
}

// rowsOfStream returns the rows of a procedure that opens a stream. If its
// query is not live, it waits for the end of the stream.
func (t *Tx) rowsOfStream(open func() (*debugStream, error)) ([][]any, error) {
	call, live := t.params[liveCallParam].(*liveCall)
	if live && call.source != nil {
		return call.rows, nil
	}
	source, err := open()
	if err != nil {
		return nil, err
	}
	if live {
		call.source = source
		return nil, nil
	}
	defer source.leave()
	var all [][]any
	for {
		rows, more := source.next(20 * time.Millisecond)
		if all = append(all, rows...); !more {
			return all, nil
		}
		if err := t.CheckCancelled(); err != nil {
			return nil, err
		}
	}
}

// tell sends an event to who follows the session, without waiting for them.
func (s *debugSession) tell(event map[string]any) {
	for _, stream := range s.events {
		_ = stream.send(event, 0, nil)
	}
}

func (s *debugSession) closeEvents(user, reason string) bool {
	stream := s.events[user]
	if stream == nil {
		return false
	}
	delete(s.events, user)
	stream.end(endOfStream(reason))
	return true
}

// tell sends the events of a query, and waits for who reads them too slowly.
func (q *debuggedQuery) tell(events ...map[string]any) error {
	if len(events) == 0 || q.session == nil {
		return nil
	}
	debugSessions.Lock()
	streams := make([]*debugStream, 0, len(q.session.events))
	for _, stream := range q.session.events {
		streams = append(streams, stream)
	}
	limit := q.session.config.readerTimeout()
	debugSessions.Unlock()
	for _, event := range events {
		for _, stream := range streams {
			if err := stream.send(event, limit, q.cancel); err != nil {
				return err
			}
		}
	}
	return nil
}

func registerDebugStreamsLocked() {
	registerDebugProcedure("event.stream", "Attach to the debug session event stream.",
		[]ProcParam{{Name: "sessionId", Type: "STRING", Description: "The id of the session to get the event stream from."}},
		[]ProcOut{{Name: "event", Type: "MAP", Description: "An event, as a map with the event type in the `type` key."}},
		func(tx *Tx, args []any) ([][]any, error) {
			id, _ := args[0].(string)
			return tx.rowsOfStream(func() (stream *debugStream, err error) {
				user := tx.user()
				err = inDebugSession(id, user, controllerRole, func(session *debugSession) error {
					if session.events[user] != nil {
						return argumentError("The user already has an event stream of the debug session. `debug.event.closeStream()` closes it.")
					}
					stream = newDebugStream()
					stream.leave = func() {
						debugSessions.Lock()
						defer debugSessions.Unlock()
						if session.events[user] == stream {
							session.closeEvents(user, "closed")
						}
					}
					session.events[user] = stream
					return nil
				})
				return stream, err
			})
		})
	registerDebugProcedure("event.closeStream", "Close the caller's event stream of a debug session, so that a new one can be opened.",
		[]ProcParam{{Name: "sessionId", Type: "STRING", Description: "The id of the session to close the event stream of."}}, nil,
		func(tx *Tx, args []any) ([][]any, error) {
			id, _ := args[0].(string)
			return nil, inDebugSession(id, tx.user(), controllerRole, func(session *debugSession) error {
				if !session.closeEvents(tx.user(), "closed") {
					return argumentError("The user has no event stream of the debug session.")
				}
				return nil
			})
		})
}
