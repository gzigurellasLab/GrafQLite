package boltserver

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/rotate"
)

// serverLog is one of the log files of the server.
type serverLog struct {
	file        rotate.File
	reportsOnce sync.Once // that the file cannot be written
}

// queryLog writes an entry for the start and for the end of each query, see
// cypher.QueryLogSettings. A nil queryLog writes nothing.
type queryLog struct{ *serverLog }

// OpenLogs makes the server write the file query.log in a directory, which need
// not exist, also security.log if it has users, and http.log if the settings ask
// for it. Call it before Serve.
func (s *Server) OpenLogs(directory string) error {
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("directory for logs: %w", err)
	}
	queries, err := openLog(directory, "query.log")
	if err != nil {
		return err
	}
	if s.authEnabled() {
		security, err := openLog(directory, "security.log")
		if err != nil {
			return err
		}
		s.securityLog = &securityLog{security}
	}
	if cypher.LogsRequests() {
		if s.httpLog, err = openLog(directory, "http.log"); err != nil {
			return err
		}
	}
	s.queryLog = &queryLog{queries}
	return nil
}

func openLog(directory, name string) (*serverLog, error) {
	log := &serverLog{file: rotate.File{Path: filepath.Join(directory, name), Limit: 20 << 20, Kept: 7}}
	if _, err := log.file.Write(nil); err != nil {
		return nil, fmt.Errorf("log: %w", err)
	}
	return log, nil
}

// started logs the start of the current query of a connection. The returned
// function logs its end.
func (l *queryLog) started(cs *connState, database string) (ended func()) {
	if l == nil {
		return func() {}
	}
	// The query may end the transaction or change the session.
	entry := queryLogEntry{
		logContext: contextOf(cs, database),
		query:      cs.currentQuery, parameters: cs.currentParameters, hasPassword: cs.hasPassword,
	}
	if settings := cypher.CurrentQueryLogSettings(); settings.Queries.Starts {
		l.write("INFO ", "Query started: "+entry.text(0, settings))
	}
	begin := time.Now()
	return func() {
		elapsed := time.Since(begin)
		settings := cypher.CurrentQueryLogSettings()
		switch {
		case !settings.Queries.Ends || elapsed < settings.Queries.Threshold:
		case cs.failure == "":
			l.write("INFO ", entry.text(elapsed, settings))
		case settings.HidesErrors || entry.hasPassword:
			l.write("ERROR", entry.text(elapsed, settings)+" - ******")
		default:
			l.write("ERROR", entry.text(elapsed, settings)+" - "+cs.failure)
		}
	}
}

// transactionStarted logs the start of the current transaction of a
// connection. The returned function logs its end.
func (l *queryLog) transactionStarted(cs *connState, database string) (ended func()) {
	if l == nil {
		return func() {}
	}
	context := contextOf(cs, database)
	write := func(event string, elapsed time.Duration) {
		l.write("INFO ", fmt.Sprintf("Transaction %s: %s - %s", event, context.text(elapsed), cypher.LiteralText(context.metadata)))
	}
	if cypher.CurrentQueryLogSettings().Transactions.Starts {
		write("started", 0)
	}
	begin := time.Now()
	return func() {
		elapsed := time.Since(begin)
		if settings := cypher.CurrentQueryLogSettings().Transactions; settings.Ends && elapsed >= settings.Threshold {
			write("ended", elapsed)
		}
	}
}

// logContext is what all entries of a transaction have.
type logContext struct {
	transaction, session string
	metadata             map[string]any
}

func contextOf(cs *connState, database string) logContext {
	metadata := cs.txMetadata
	if metadata == nil {
		metadata = map[string]any{}
	}
	return logContext{
		session: fmt.Sprintf("bolt-session\tbolt\t%s\t\tclient/%s\tserver/%s>\t%s - %s",
			cs.userAgent, cs.clientAddress, cs.serverAddress, database, cs.principal),
		transaction: fmt.Sprintf("id:%s - transaction id:%d", strings.TrimPrefix(cs.connectionID, "bolt-"), cs.transactionNumber.Load()),
		metadata:    metadata,
	}
}

func (c logContext) text(elapsed time.Duration) string {
	return fmt.Sprintf("%s - %d ms: %s", c.transaction, elapsed.Milliseconds(), c.session)
}

type queryLogEntry struct {
	logContext
	query       string
	parameters  map[string]any
	hasPassword bool // which an error message can quote
}

func (e queryLogEntry) text(elapsed time.Duration, settings cypher.QueryLogSettings) string {
	text := e.logContext.text(elapsed) + " - " + e.query
	if settings.Parameters {
		text += " - " + cypher.LiteralMap(e.parameters, func(value any) string {
			literal := []rune(cypher.LiteralText(value))
			if len(literal) > settings.ParameterLength {
				return string(literal[:max(settings.ParameterLength, 0)]) + "..."
			}
			return string(literal)
		})
	}
	return text + " - " + cypher.LiteralText(e.metadata)
}

// oneLine keeps a query from adding entries of its own.
var oneLine = strings.NewReplacer("\n", `\n`, "\r", `\r`)

func (l *serverLog) write(level, text string) {
	line := time.Now().UTC().Format("2006-01-02 15:04:05.000-0700") + " " + level + " " + oneLine.Replace(text) + "\n"
	if _, err := l.file.Write([]byte(line)); err != nil {
		l.reportsOnce.Do(func() { slog.Error("cannot write a log", "file", l.file.Path, "error", err) })
	}
}
