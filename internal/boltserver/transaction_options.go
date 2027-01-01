package boltserver

import (
	"bufio"
	"math"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// transactionOptions reads what RUN and BEGIN say about a new transaction.
func transactionOptions(options any) (timeout time.Duration, metadata map[string]any, err error) {
	given, _ := options.(map[string]any)
	wrong := func(field, expected string) error {
		return newStatementError("Neo.ClientError.Request.Invalid",
			`Illegal value for field "metadata": Illegal value for field "`+field+`": Expected `+expected)
	}
	metadata, ok := given["tx_metadata"].(map[string]any)
	if !ok && given["tx_metadata"] != nil {
		return 0, nil, wrong("tx_metadata", "dictionary")
	}
	milliseconds, ok := given["tx_timeout"].(int64)
	if !ok && given["tx_timeout"] != nil {
		return 0, nil, wrong("tx_timeout", "long")
	}
	if metadata == nil {
		metadata = map[string]any{}
	}
	switch {
	case !ok:
		timeout = cypher.TransactionTimeout()
	case milliseconds <= math.MaxInt64/int64(time.Millisecond): // others are longer than any transaction
		timeout = time.Duration(milliseconds) * time.Millisecond
	}
	return timeout, metadata, nil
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
	given, _ := options.(map[string]any)
	cs.onlyReads = given["mode"] == "r"
	return timeout, true
}
