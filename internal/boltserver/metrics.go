package boltserver

import (
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/metrics"
)

// serverActivity counts what happens in the server since its start. It knows
// nothing of connections from other servers of a cluster.
type serverActivity struct {
	opened, closed, running          atomic.Int64 // connections
	received, started, done, failed  atomic.Int64 // messages
	processing                       atomic.Int64 // nanoseconds
	local, passed, abroad            atomic.Int64 // queries
	created, startedDatabases        atomic.Int64
	stopped, dropped, failedCommands atomic.Int64
	process                          metrics.Process
}

func gauge[N int | int64 | uint64](name, help string, value N) metrics.Metric {
	return metrics.Metric{Name: name, Kind: metrics.Gauge, Help: help, Value: float64(value)}
}

func counter[N int | int64 | uint64](name, help string, value N) metrics.Metric {
	return metrics.Metric{Name: name, Kind: metrics.Counter, Help: help, Value: float64(value)}
}

// handle measures how the server handles a message.
func (a *serverActivity) handle(cs *connState, message func() bool) (goOn bool) {
	if cs.relayed {
		return message()
	}
	failed, begin := cs.failed, time.Now()
	a.started.Add(1)
	a.running.Add(1)
	goOn = message()
	a.running.Add(-1)
	a.processing.Add(int64(time.Since(begin)))
	a.done.Add(1)
	if cs.failed && !failed {
		a.failed.Add(1)
	}
	return goOn
}

// commandEnded counts a command for databases.
func (a *serverActivity) commandEnded(state string, err error) {
	switch {
	case err != nil:
		a.failedCommands.Add(1)
	case state == "creating":
		a.created.Add(1)
	case state == "starting":
		a.startedDatabases.Add(1)
	case state == "stopping":
		a.stopped.Add(1)
	case state == "dropping":
		a.dropped.Add(1)
	}
}

// Metrics returns the metrics of the server and of its databases.
func (s *Server) Metrics() []metrics.Metric {
	a := &s.activity
	// Closed first: another one can be closed in between.
	closed, running := a.closed.Load(), a.running.Load()
	opened := a.opened.Load()
	found := append(a.process.Metrics(),
		counter("dbms.bolt.connections_opened", "The number of connections from clients so far.", opened),
		counter("dbms.bolt.connections_closed", "The number of those that have ended.", closed),
		gauge("dbms.bolt.connections_running", "The number of connections with a message that the server handles now.", running),
		gauge("dbms.bolt.connections_idle", "The number of the other open connections.", max(opened-closed-running, 0)),
		counter("dbms.bolt.messages_received", "The number of messages from clients.", a.received.Load()),
		counter("dbms.bolt.messages_started", "The number of messages that the server has begun to handle.", a.started.Load()),
		counter("dbms.bolt.messages_done", "The number of messages that the server has handled.", a.done.Load()),
		counter("dbms.bolt.messages_failed", "The number of messages with an error.", a.failed.Load()),
		counter("dbms.bolt.accumulated_processing_time", "The milliseconds in which the server handled messages.", a.processing.Load()/int64(time.Millisecond)),
		counter("dbms.routing.query.count.local", "The number of queries that this server executed.", a.local.Load()),
		counter("dbms.routing.query.count.remote_internal", "The number of queries that another server of the cluster executed.", a.passed.Load()),
		counter("dbms.routing.query.count.remote_external", "The number of queries on remote databases.", a.abroad.Load()),
		counter("dbms.db.operation.count.create", "The number of databases that this server created.", a.created.Load()),
		counter("dbms.db.operation.count.start", "The number of databases that a command started.", a.startedDatabases.Load()),
		counter("dbms.db.operation.count.stop", "The number of databases that a command stopped.", a.stopped.Load()),
		counter("dbms.db.operation.count.drop", "The number of databases that a command dropped.", a.dropped.Load()),
		counter("dbms.db.operation.count.failed", "The number of commands for databases that failed.", a.failedCommands.Load()),
	)
	return append(found, s.databaseMetrics()...)
}

func (s *Server) databaseMetrics() (found []metrics.Metric) {
	statuses := s.ownDatabaseStatuses()
	hosted, failed, desired := 0, 0, 0
	for _, status := range statuses {
		switch status.CurrentStatus {
		case "online":
			hosted++
		case "failed", "dirty", "quarantined":
			failed++
		}
		if status.RequestedStatus == "online" {
			desired++
		}
		if status.Type == "composite" {
			continue
		}
		add := func(all ...metrics.Metric) {
			for _, metric := range all {
				metric.Name = "database." + status.Name + "." + metric.Name
				found = append(found, metric)
			}
		}
		add(s.transactions.of(status.Name).metrics()...)
		if status.Type == "system" {
			continue
		}
		if database, err := s.databaseNamed(status.Name); err == nil && status.CurrentStatus == "online" {
			add(graphMetrics(database)...)
		}
	}
	return append(found,
		gauge("dbms.db.state.count.hosted", "The number of databases that run on this server.", hosted),
		gauge("dbms.db.state.count.failed", "The number of databases of this server that failed.", failed),
		gauge("dbms.db.state.count.desired_started", "The number of databases that should run on this server.", desired))
}

// ownDatabaseStatuses describes the databases that this server has.
func (s *Server) ownDatabaseStatuses() []db.DatabaseStatus {
	statuses, id := s.userDatabases()
	systems := []db.DatabaseStatus{db.SystemDatabaseStatus(id, statuses)}
	if s.manager != nil {
		systems = s.manager.SystemStatuses(statuses)
	}
	return slices.DeleteFunc(append(statuses, systems...), func(status db.DatabaseStatus) bool { return status.ServerID != id })
}

func graphMetrics(database *db.DB) []metrics.Metric {
	stats := database.Stats()
	version, _ := database.Version()
	all, graph := storeSize(database.Path())
	return []metrics.Metric{
		gauge("neo4j.count.node", "The number of nodes.", stats.Nodes),
		gauge("neo4j.count.relationship", "The number of relationships.", stats.Relationships),
		gauge("neo4j.count.relationship_types", "The number of relationship types.", len(stats.Types)),
		gauge("ids_in_use.node", "The number of nodes.", stats.Nodes),
		gauge("ids_in_use.relationship", "The number of relationships.", stats.Relationships),
		gauge("ids_in_use.relationship_type", "The number of relationship types.", len(stats.Types)),
		gauge("ids_in_use.property", "The number of property names.", database.PropertyKeyCount()),
		counter("transaction.last_committed_tx_id", "The number of the last transaction that wrote.", version),
		counter("transaction.last_closed_tx_id", "The number of the last transaction that wrote.", version),
		gauge("store.size.full", "The bytes of all files.", all),
		gauge("store.size.database", "The bytes of the files without separate transaction logs.", graph),
	}
}

// storeSize returns the size of a database, which is a file or a directory.
func storeSize(path string) (all, withoutLog int64) {
	_ = filepath.WalkDir(path, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil // it may be gone by now
		}
		if info, err := entry.Info(); err == nil {
			all += info.Size()
			if !strings.Contains(name[len(path):], string(filepath.Separator)+"wal"+string(filepath.Separator)) {
				withoutLog += info.Size()
			}
		}
		return nil
	})
	return all, withoutLog
}
