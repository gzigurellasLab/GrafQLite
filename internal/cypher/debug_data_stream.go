package cypher

// dataStream sends the rows of a debugged query to a client.
type dataStream struct {
	*debugStream
	user         string
	filter       *streamFilter
	rows, errors int64 // with the filters before
}

// sendRow sends a row to the client that follows the query. It is called with
// the lock of the query, which it gives back while it waits for the client.
func (q *debuggedQuery) sendRow(ctx *EvalCtx, operator *watchedOperator, number int64, values row) error {
	data := q.data
	if data == nil {
		return nil
	}
	event, err := data.filter.event(ctx, operator, number, values, "properties")
	if err != nil || event == nil {
		return err
	}
	event["queryId"] = q.id
	if data.filter.full() {
		defer func() {
			if q.data == data && data.filter.full() {
				q.endData("limit", nil)
			}
		}()
	}
	q.mu.Unlock()
	defer q.mu.Lock()
	debugSessions.Lock()
	limit := q.session.config.readerTimeout()
	debugSessions.Unlock()
	return data.send(event, limit, q.cancel)
}

// endData ends the data stream, if there is one.
func (q *debuggedQuery) endData(reason string, failure any) {
	if q.data == nil {
		return
	}
	last := endOfStream(reason)
	last["queryId"], last["undefined"] = q.id, int64(0)
	last["rows"], last["errors"] = q.data.rows+q.data.filter.sent, q.data.errors+q.data.filter.errors
	if failure != nil {
		last["error"] = failure
	}
	q.data.end(last)
	q.data = nil
}

func (q *debuggedQuery) closeData(user string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.data != nil && q.data.user == user {
		q.endData("closed", nil)
	}
}

func (q *debuggedQuery) openData(user string, filter *streamFilter) (*debugStream, error) {
	if q.data != nil {
		return nil, argumentError("The query `%s` already has a data stream.", q.id)
	}
	data := &dataStream{debugStream: newDebugStream(), user: user, filter: filter}
	data.leave = func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.data == data {
			q.endData("closed", nil)
		}
	}
	plan := planEvent(q.operators)
	plan["queryId"] = q.id
	if err := data.send(plan, 0, nil); err != nil {
		return nil, err
	}
	q.data = data
	if filter.limit == 0 {
		q.endData("limit", nil)
	}
	return data.debugStream, nil
}

// setFilter replaces the filter of the data stream.
func (q *debuggedQuery) setFilter(filter *streamFilter) error {
	if q.data == nil {
		return argumentError("The query `%s` has no data stream.", q.id)
	}
	before := q.data.filter
	q.data.rows, q.data.errors = q.data.rows+before.sent, q.data.errors+before.errors
	filter.version = before.version + 1
	q.data.filter = filter
	if filter.limit == 0 {
		q.endData("limit", nil)
	}
	return nil
}

func registerDataStreams(one queryProcedure) {
	one("setStreamFilter", "Replace the filter of the data stream attached to a query. An invalid filter keeps the old one.", "", "",
		[]ProcParam{{Name: "filter", Type: "MAP", Description: "The new stream filter."}}, nil,
		func(query *debuggedQuery, args []any) ([][]any, error) {
			given, _ := args[0].(map[string]any)
			filter, err := readStreamFilter(given, query.operators, -1)
			if err != nil {
				return nil, err
			}
			return nil, query.setFilter(filter)
		})
	registerDebugProcedure("query.stream", "Attach to the query intermediate data stream. The filter map selects operators, row ranges and variables, "+
		"filters rows with per-operator predicates, and limits the number of rows.",
		[]ProcParam{
			{Name: "sessionId", Type: "STRING", Description: "The id of the session."},
			{Name: "queryId", Type: "STRING", Description: "The id of the query to stream intermediate data from."},
			{Name: "filter", Type: "MAP", Optional: true, Default: map[string]any{}, HasDefault: true, Description: "The stream filter."},
		},
		[]ProcOut{{Name: "event", Type: "MAP", Description: "An event, as a map with the event type in the `type` key."}},
		func(tx *Tx, args []any) ([][]any, error) {
			id, _ := args[0].(string)
			var given map[string]any
			if len(args) > 2 {
				given, _ = args[2].(map[string]any)
			}
			return tx.rowsOfStream(func() (stream *debugStream, err error) {
				err = inDebugSession(id, tx.user(), controllerRole, func(session *debugSession) error {
					query, err := session.queryNamed(args[1])
					if err != nil {
						return err
					}
					query.mu.Lock()
					defer query.mu.Unlock()
					filter, err := readStreamFilter(given, query.operators, -1)
					if err == nil {
						stream, err = query.openData(tx.user(), filter)
					}
					return err
				})
				return stream, err
			})
		})
}
