package boltserver

import (
	"bufio"
	"math"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/bolt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// transactionOptions reads what RUN and BEGIN say about a new transaction.
func transactionOptions(dialect bolt.Dialect, options any) (timeout time.Duration, metadata map[string]any, err error) {
	given, _ := options.(map[string]any)
	wrong := func(field, expected string) error {
		return newStatementError("Neo.ClientError.Request.Invalid",
			`Illegal value for field "metadata": Illegal value for field "`+field+`": Expected `+expected)
	}
	metadata, ok := given["tx_metadata"].(map[string]any)
	if !ok && given["tx_metadata"] != nil {
		return 0, nil, wrong("tx_metadata", "dictionary")
	}
	decoded, err := dialect.Decode(metadata)
	if err != nil {
		return 0, nil, newStatementError("Neo.ClientError.Request.Invalid",
			`Illegal value for field "metadata": Illegal value for field "tx_metadata": `+err.Error())
	}
	metadata, _ = decoded.(map[string]any)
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
	timeout, metadata, err := transactionOptions(cs.dialect, options)
	if err != nil {
		s.sendError(w, cs, err)
		cs.failed = false // as after malformed bookmarks
		return 0, false
	}
	cs.txMetadata = metadata
	given, _ := options.(map[string]any)
	cs.onlyReads = given["mode"] == "r"
	cs.notifications = notificationFilter{}.asks(cs.hello).asks(options)
	return timeout, true
}
