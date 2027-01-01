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
)

// queryLog writes an entry for the start and for the end of each query, see
// cypher.QueryLogSettings. A nil queryLog writes nothing.
type queryLog struct {
	file        logFile
	reportsOnce sync.Once // that the file cannot be written
}

// OpenQueryLog makes the server write the file query.log in a directory, which
// need not exist. Call it before Serve.
func (s *Server) OpenQueryLog(directory string) error {
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("query log: %w", err)
	}
	log := &queryLog{file: logFile{path: filepath.Join(directory, "query.log"), limit: 20 << 20, kept: 7}}
	if _, err := log.file.Write(nil); err != nil {
		return fmt.Errorf("query log: %w", err)
	}
	s.queryLog = log
	return nil
}

// started logs the start of the current query of a connection. The returned
// function logs its end.
func (l *queryLog) started(cs *connState, database string) (ended func()) {
	if l == nil {
		return func() {}
	}
	cs.failure = ""
	// The query may end the transaction or change the session.
	entry := queryLogEntry{
		session: fmt.Sprintf("bolt-session\tbolt\t%s\t\tclient/%s\tserver/%s>\t%s - %s",
			cs.userAgent, cs.clientAddress, cs.serverAddress, database, cs.principal),
		transaction: fmt.Sprintf("id:%s - transaction id:%d", strings.TrimPrefix(cs.connectionID, "bolt-"), cs.transactionNumber.Load()),
		query:       cs.currentQuery, parameters: cs.currentParameters, metadata: cs.txMetadata,
		hasPassword: cs.currentQuery != cs.statement,
	}
	if settings := cypher.CurrentQueryLogSettings(); settings.Starts {
		l.write("INFO ", "Query started: "+entry.text(0, settings))
	}
	begin := time.Now()
	return func() {
		elapsed := time.Since(begin)
		settings := cypher.CurrentQueryLogSettings()
		switch {
		case !settings.Ends || elapsed < settings.Threshold:
		case cs.failure == "":
			l.write("INFO ", entry.text(elapsed, settings))
		case settings.HidesErrors || entry.hasPassword:
			l.write("ERROR", entry.text(elapsed, settings)+" - ******")
		default:
			l.write("ERROR", entry.text(elapsed, settings)+" - "+cs.failure)
		}
	}
}

type queryLogEntry struct {
	transaction, session, query string
	parameters, metadata        map[string]any
	hasPassword                 bool // which an error message can quote
}

func (e queryLogEntry) text(elapsed time.Duration, settings cypher.QueryLogSettings) string {
	text := fmt.Sprintf("%s - %d ms: %s - %s", e.transaction, elapsed.Milliseconds(), e.session, e.query)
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

func (l *queryLog) write(level, text string) {
	line := time.Now().UTC().Format("2006-01-02 15:04:05.000-0700") + " " + level + " " + oneLine.Replace(text) + "\n"
	if _, err := l.file.Write([]byte(line)); err != nil {
		l.reportsOnce.Do(func() { slog.Error("cannot write the query log", "error", err) })
	}
}
