package boltserver

import (
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

var showDatabaseStatusRE = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:(?:DEFAULT|HOME)\s+)?DATABASES?\b`)
var databaseNameTokenRE = regexp.MustCompile(`[\p{L}\p{N}_][\p{L}\p{N}_.\-]*`)

// databaseJobStates returns what SHOW DATABASES shows while a command runs.
func databaseJobStates(command *cypher.DatabaseCommand) (requested, state string) {
	switch command.Verb {
	case "CREATE":
		return "online", "creating"
	case "DROP":
		return "offline", "dropping"
	case "START":
		return "online", "starting"
	case "STOP":
		return "offline", "stopping"
	}
	return "online", "updating"
}

func (s *Server) applyDatabaseLifecycleStates(statuses []db.DatabaseStatus) []db.DatabaseStatus {
	s.lifecycleMu.Lock()
	states := maps.Clone(s.lifecycleStates)
	s.lifecycleMu.Unlock()
	if states == nil {
		states = map[string]databaseLifecycleState{}
	}
	for _, status := range s.manager.DatabaseLifecycleStatuses() {
		if _, exists := states[status.Database]; !exists {
			states[status.Database] = databaseLifecycleState{
				jobID: status.JobID, databaseType: status.DatabaseType,
				requested: status.Requested, state: status.State, message: status.Message,
			}
		}
	}
	for index := range statuses {
		if state, ok := states[statuses[index].Name]; ok {
			state.applyTo(&statuses[index])
		}
	}
	for _, status := range statuses {
		delete(states, status.Name)
	}
	for _, name := range slices.Sorted(maps.Keys(states)) {
		status := db.DatabaseStatus{Name: name, Type: states[name].databaseType, Role: "primary"}
		states[name].applyTo(&status)
		statuses = append(statuses, status)
	}
	return statuses
}

func (state databaseLifecycleState) applyTo(status *db.DatabaseStatus) {
	status.RequestedStatus, status.CurrentStatus, status.StatusMessage = state.requested, state.state, state.message
}

type databaseLifecycleJob struct {
	id           uint64
	database     string
	databaseType string
	requested    string
	state        string
	queued       bool // behind another job
	done         chan struct{}
	result       *cypher.Result
	err          error
}

type databaseLifecycleState struct {
	jobID        uint64
	databaseType string
	requested    string
	state        string
	message      string
}

// enqueueDatabaseLifecycle serializes management jobs while allowing callers
// to either wait for completion or return immediately. Jobs are not cancelled
// when a caller's WAIT deadline expires.
func (s *Server) enqueueDatabaseLifecycle(database, databaseType, requested, state string, run func() (*cypher.Result, bool, error)) (*databaseLifecycleJob, error) {
	return s.enqueueDatabaseJob(database, databaseType, requested, state, false, changesDatabaseAvailability(state), run)
}

// enqueueDatabaseJob orders lifecycle jobs globally. Setting jobs follow only
// earlier jobs for the same database, so a slow operation on another database
// cannot hold up a caller that needs the configuration committed. Later
// statements that use the database wait for an awaited job; see
// awaitPendingDatabases.
func (s *Server) enqueueDatabaseJob(database, databaseType, requested, state string, setting, awaited bool, run func() (*cypher.Result, bool, error)) (*databaseLifecycleJob, error) {
	if s.manager != nil {
		database = s.manager.FoldName(database)
	}
	orderKey := database
	if s.manager != nil {
		orderKey = s.manager.CanonicalName(database)
	}
	job := &databaseLifecycleJob{
		database: database, databaseType: databaseType, requested: requested,
		state: state, done: make(chan struct{}),
	}
	s.lifecycleMu.Lock()
	s.lifecycleNextID++
	job.id = s.lifecycleNextID
	if s.lifecycleStates == nil {
		s.lifecycleStates = make(map[string]databaseLifecycleState)
	}
	s.lifecycleStates[database] = databaseLifecycleState{
		jobID: job.id, databaseType: databaseType, requested: requested,
		state: state, message: "lifecycle operation is queued or running",
	}
	if database != "" && s.manager != nil {
		if err := s.manager.SetDatabaseLifecycleStatus(db.DatabaseLifecycleStatus{
			JobID: job.id, Database: database, DatabaseType: databaseType,
			Requested: requested, State: state, Message: "lifecycle operation is queued or running",
		}); err != nil {
			delete(s.lifecycleStates, database)
			s.lifecycleMu.Unlock()
			return nil, err
		}
	}
	previous := []<-chan struct{}{s.lifecycleDatabaseTails[orderKey]}
	if !setting {
		previous = append(previous, s.lifecycleTail)
		s.lifecycleTail = job.done
	}
	for _, done := range previous {
		if done == nil {
			continue
		}
		select {
		case <-done:
		default:
			job.queued = true
		}
	}
	if s.lifecycleDatabaseTails == nil {
		s.lifecycleDatabaseTails = make(map[string]<-chan struct{})
	}
	s.lifecycleDatabaseTails[orderKey] = job.done
	if awaited && database != "" {
		if s.lifecyclePending == nil {
			s.lifecyclePending = make(map[string]<-chan struct{})
		}
		s.lifecyclePending[database] = job.done
	}
	s.lifecycleMu.Unlock()
	go func() {
		for _, done := range previous {
			if done != nil {
				<-done
			}
		}
		var handled bool
		job.result, handled, job.err = run()
		if job.err == nil && !handled {
			job.err = fmt.Errorf("unsupported database lifecycle command")
		}
		if database != "" && s.manager != nil {
			failure := ""
			if job.err != nil {
				failure = job.err.Error()
			}
			if err := s.manager.FinishDatabaseLifecycleStatus(database, job.id, failure); err != nil {
				if job.err == nil {
					job.err = err
				} else {
					job.err = fmt.Errorf("%v; %w", job.err, err)
				}
				_ = s.manager.FinishDatabaseLifecycleStatus(database, job.id, job.err.Error())
			}
		}
		s.activity.commandEnded(state, job.err)
		s.lifecycleMu.Lock()
		if current, exists := s.lifecycleStates[database]; exists && current.jobID == job.id {
			if job.err != nil {
				current.state = "failed"
				current.message = job.err.Error()
				s.lifecycleStates[database] = current
			} else {
				delete(s.lifecycleStates, database)
			}
		}
		if s.lifecycleDatabaseTails[orderKey] == job.done {
			delete(s.lifecycleDatabaseTails, orderKey)
		}
		if s.lifecyclePending[database] == job.done {
			delete(s.lifecyclePending, database)
		}
		s.lifecycleMu.Unlock()
		close(job.done)
	}()
	return job, nil
}

// changesDatabaseAvailability reports whether a job in this state decides what
// a database name resolves to. Statements that use the name must follow it.
func changesDatabaseAvailability(state string) bool {
	return state == "creating" || state == "dropping" || state == "starting"
}

// awaitPendingDatabases blocks until every CREATE, DROP, START, or SET ACCESS
// that had already returned for one of names has finished. NOWAIT frees its caller
// from waiting for the operation; it does not let a later statement that uses
// the database overtake it. Names may be aliases. Statements that use other
// databases are not held up.
func (s *Server) awaitPendingDatabases(names ...string) {
	if s.manager == nil {
		return
	}
	s.lifecycleMu.Lock()
	pending := make(map[string]<-chan struct{}, len(s.lifecyclePending))
	for name, done := range s.lifecyclePending {
		pending[name] = done
	}
	s.lifecycleMu.Unlock()
	if len(pending) == 0 {
		return
	}
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			name = s.manager.DefaultName()
		}
		for _, candidate := range []string{name, s.manager.CanonicalName(name)} {
			if done := pending[candidate]; done != nil {
				<-done
			}
		}
	}
}

// awaitStatementDatabases applies awaitPendingDatabases to the session database
// and to every name in an autocommit statement. Matching any identifier or
// string, rather than parsing each statement form, covers alias and privilege
// DDL as well as nested USE clauses; a coincidental match only delays the
// statement until the pending operation ends.
func (s *Server) awaitStatementDatabases(sessionDatabase, query string, params map[string]any) {
	s.lifecycleMu.Lock()
	idle := len(s.lifecyclePending) == 0
	s.lifecycleMu.Unlock()
	if idle || s.manager == nil {
		return
	}
	if stripped, err := cypher.StripComments(query); err == nil {
		query = stripped
	}
	// SHOW DATABASES must report pending operations, and lifecycle commands are
	// already ordered by the job queue. Neither uses the session database, but
	// it still has to exist for the session to be accepted.
	command := databaseCommandOf(query)
	if showDatabaseStatusRE.MatchString(query) || command != nil && !changesOnlySettings(command) {
		if _, err := s.manager.Session(sessionDatabase); err != nil {
			s.awaitPendingDatabases(sessionDatabase)
		}
		return
	}
	names := []string{sessionDatabase}
	for _, name := range databaseNameTokenRE.FindAllString(query, -1) {
		names = append(names, name)
		if strings.Contains(name, ".") {
			for _, part := range strings.Split(name, ".") {
				if part != "" {
					names = append(names, part)
				}
			}
		}
	}
	for _, value := range params {
		if name, ok := value.(string); ok && strings.TrimSpace(name) != "" {
			names = append(names, name)
		}
	}
	s.awaitPendingDatabases(names...)
}

// executeDatabaseCommand executes a command on a database in the order of the
// commands before it. A command that a client sends without WAIT continues in
// the background.
func (s *Server) executeDatabaseCommand(requester *connState, command *databaseCommand) (*cypher.Result, error) {
	if s.manager == nil {
		return nil, errNoCatalog
	}
	fromClient := requester != nil && requester.connectionID != ""
	if command.Wait == nil && !command.NoWait && !fromClient {
		return &cypher.Result{}, s.changeDatabase(requester, command)
	}
	if done, err := command.check(s.expectedKindOfName); err != nil {
		return nil, err
	} else if done {
		if command.Wait == nil {
			return &cypher.Result{}, nil
		}
		ready := make(chan struct{})
		go func() {
			s.awaitPendingDatabases(command.name)
			close(ready)
		}()
		return databaseLifecycleWaitResult(requester, endsInTime(ready, *command.Wait)), nil
	}
	// The verified bearer is connection-scoped. Capture it before returning
	// from NOWAIT rather than retaining a mutable connection state pointer.
	var jobRequester *connState
	if requester != nil {
		jobRequester = &connState{remoteBearerToken: requester.remoteBearerToken}
	}
	started, before := time.Now(), s.manager.CopiesOf(command.name)
	databaseType := standardDatabase
	if command.Composite || command.Verb != "CREATE" && s.expectedKindOfName(command.name) == compositeDatabase {
		databaseType = compositeDatabase
	}
	requested, state := databaseJobStates(command.DatabaseCommand)
	setting := changesOnlySettings(command.DatabaseCommand)
	// An access-mode change waits for running queries, so its caller does not
	// wait for it, but later statements must already see the new mode.
	access := command.Access != ""
	awaited := access || changesDatabaseAvailability(state)
	ordered := !setting && (!access || command.HasTopology())
	capture := command.Verb == "ALTER" && len(command.options)+len(command.Removed) != 0 // the only option is about it
	job, err := s.enqueueDatabaseJob(command.name, string(databaseType), requested, state, !ordered, awaited, func() (*cypher.Result, bool, error) {
		return &cypher.Result{}, true, s.changeDatabase(jobRequester, command)
	})
	if err != nil {
		return nil, err
	}
	if command.Wait == nil {
		if setting {
			<-job.done
		} else if !job.queued {
			// Most commands end at once, and nobody would see a later error.
			select {
			case <-job.done:
			case <-time.After(time.Second):
				return &cypher.Result{}, nil
			}
		} else {
			return &cypher.Result{}, nil
		}
		return &cypher.Result{}, s.jobError(job)
	}
	if !endsInTime(job.done, *command.Wait) {
		return databaseLifecycleWaitResult(requester, false), nil
	}
	if err := s.jobError(job); err != nil {
		return nil, err
	}
	if s.manager.InCluster() && databaseType == standardDatabase && (ordered || capture) {
		return s.awaitServers(*command.Wait, started, before, s.manager.CopiesOf(command.name)), nil
	}
	return databaseLifecycleWaitResult(requester, true), nil
}

// awaitServers waits until the servers of a cluster have the copies that the
// catalogs want, and returns a row for each server that had something to do. The
// IDs are those of the copies before and after the command.
func (s *Server) awaitServers(seconds int64, started time.Time, ids ...string) *cypher.Result {
	deadline := started.Add(time.Duration(min(seconds, int64(math.MaxInt64/time.Second))) * time.Second)
	slices.Sort(ids)
	ids = slices.DeleteFunc(slices.Compact(ids), func(id string) bool { return id == "" })
	involved := map[string]bool{}
	for {
		result := &cypher.Result{Columns: databaseWaitColumns}
		done := map[string]bool{}
		complete := true
		var order []db.ServerProgress
		for i, id := range ids {
			for _, server := range s.manager.ClusterProgress(id) {
				involved[server.Server] = involved[server.Server] || server.Copy
				done[server.Server] = server.Done && (i == 0 || done[server.Server])
				if i == len(ids)-1 {
					order = append(order, server)
				}
			}
		}
		for _, server := range order {
			if involved[server.Server] {
				result.Rows = append(result.Rows, databaseWaitRow(server.Address, done[server.Server]))
				result.Statuses = append(result.Statuses, serverProgress(server, done[server.Server]))
				complete = complete && done[server.Server]
			}
		}
		if complete || !time.Now().Before(deadline) {
			result.RawRows = result.Rows
			return result
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// endsInTime waits for the end of a job, but no longer than the time limit in
// seconds.
func endsInTime(done <-chan struct{}, seconds int64) bool {
	if seconds == 0 {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	timer := time.NewTimer(time.Duration(min(seconds, int64(math.MaxInt64/time.Second))) * time.Second)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// jobError returns the error of a command that has ended. SHOW DATABASES shows
// only the errors that no client got.
func (s *Server) jobError(job *databaseLifecycleJob) error {
	if job.err == nil {
		return nil
	}
	s.lifecycleMu.Lock()
	if s.lifecycleStates[job.database].jobID == job.id {
		delete(s.lifecycleStates, job.database)
	}
	s.lifecycleMu.Unlock()
	if err := s.manager.FinishDatabaseLifecycleStatus(job.database, job.id, ""); err != nil {
		return fmt.Errorf("%w; %v", job.err, err)
	}
	return job.err
}

func databaseLifecycleWaitResult(requester *connState, success bool) *cypher.Result {
	address := "local"
	if requester != nil && requester.serverAddress != "" {
		address = requester.serverAddress
	}
	row := databaseWaitRow(address, success)
	return &cypher.Result{Columns: databaseWaitColumns, Rows: [][]any{row}, RawRows: [][]any{row}}
}

// databaseWaitColumns are the columns of a command with WAIT.
var databaseWaitColumns = []string{"address", "state", "message", "success"}

func databaseWaitRow(address string, success bool) []any {
	if success {
		return []any{address, "CaughtUp", "caught up", true}
	}
	return []any{address, "Pending", "operation continues in the background after the WAIT timeout", false}
}
