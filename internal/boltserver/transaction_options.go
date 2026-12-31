package boltserver

import (
	"bufio"
	"math"
	"time"
)

// transactionOptions reads what RUN and BEGIN say about a new transaction.
func transactionOptions(options any) (timeout time.Duration, metadata map[string]any, err error) {
	given, _ := options.(map[string]any)
	wrong := func(field, expected string) error {
		return &statementError{"Neo.ClientError.Request.Invalid",
			`Illegal value for field "metadata": Illegal value for field "` + field + `": Expected ` + expected}
	}
	metadata, ok := given["tx_metadata"].(map[string]any)
	if !ok && given["tx_metadata"] != nil {
		return 0, nil, wrong("tx_metadata", "dictionary")
	}
	milliseconds, ok := given["tx_timeout"].(int64)
	if !ok && given["tx_timeout"] != nil {
		return 0, nil, wrong("tx_timeout", "long")
	}
	if milliseconds > math.MaxInt64/int64(time.Millisecond) {
		milliseconds = 0 // longer than any transaction
	}
	if metadata == nil {
		metadata = map[string]any{}
	}
	return time.Duration(milliseconds) * time.Millisecond, metadata, nil
}

// receiveOptions reads the options of a new transaction. If they are not valid
// it answers the message and returns false.
func (s *Server) receiveOptions(w *bufio.Writer, cs *connState, options any) (time.Duration, bool) {
	timeout, metadata, err := transactionOptions(options)
	if err != nil {
		s.sendError(w, cs, err)
		cs.failed = false // as after malformed bookmarks
		return 0, false
	}
	cs.txMetadata = metadata
	return timeout, true
}
