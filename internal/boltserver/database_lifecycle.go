package boltserver

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gzigurella/GrafQLite/internal/cypher"
	"github.com/gzigurella/GrafQLite/internal/db"
)

var databaseWaitSuffixRE = regexp.MustCompile(`(?is)\s+(WAIT(?:\s+([0-9]+)(?:\s+SEC(?:OND(?:S)?)?)?)?|NOWAIT)\s*;?\s*$`)
var databaseLifecycleCommandRE = regexp.MustCompile(`(?is)^\s*(?:CREATE\s+(?:OR\s+REPLACE\s+)?(?:COMPOSITE\s+)?DATABASE|DROP\s+(?:COMPOSITE\s+)?DATABASE|START\s+DATABASE|STOP\s+DATABASE|ALTER\s+DATABASE)\b`)

type databaseWaitOption struct {
	mode    string
	timeout time.Duration
}

// normalizeCreateDatabaseTopologyOptions accepts Neo4j's documented
// TOPOLOGY-before-OPTIONS order and rewrites it to the legacy order used by
// createDatabaseRE. Keep this normalization shared by privilege checking and
// execution so accepted DDL cannot bypass authorization or get lost before
// the lifecycle dispatcher sees it.
func normalizeCreateDatabaseTopologyOptions(query string) string {
	match := createDatabaseTopologyOptionsRE.FindStringSubmatch(query)
	if match == nil {
		return query
	}
	var normalized strings.Builder
	normalized.WriteString("CREATE DATABASE ")
	normalized.WriteString(match[1])
	if match[2] != "" {
		normalized.WriteByte(' ')
		normalized.WriteString(match[2])
	}
	normalized.WriteString(" OPTIONS {")
	normalized.WriteString(match[5])
	normalized.WriteString("} TOPOLOGY ")
	normalized.WriteString(match[3])
	normalized.WriteString(" PRIMARY")
	if match[4] != "" {
		normalized.WriteByte(' ')
		normalized.WriteString(match[4])
		normalized.WriteString(" SECONDARIES")
	}
	if match[6] != "" {
		normalized.WriteByte(' ')
		normalized.WriteString(match[6])
	}
	return normalized.String()
}

func parseDatabaseWaitOption(query string) (databaseWaitOption, string, bool, error) {
	indices := databaseWaitSuffixRE.FindStringSubmatchIndex(query)
	if indices == nil {
		return databaseWaitOption{}, query, false, nil
	}
	whole := strings.ToUpper(strings.TrimSpace(query[indices[2]:indices[3]]))
	option := databaseWaitOption{mode: "WAIT", timeout: 300 * time.Second}
	if whole == "NOWAIT" {
		option.mode, option.timeout = "NOWAIT", 0
	} else if indices[4] >= 0 {
		seconds, err := strconv.ParseUint(query[indices[4]:indices[5]], 10, 64)
		if err != nil || seconds > uint64((time.Duration(1<<63-1))/time.Second) {
			return databaseWaitOption{}, "", true, fmt.Errorf("database WAIT timeout is out of range")
		}
		option.timeout = time.Duration(seconds) * time.Second
	}
	base := strings.TrimSpace(query[:indices[0]])
	base = strings.TrimSuffix(base, ";")
	return option, base, true, nil
}

func validateDatabaseLifecycleRequest(query string) error {
	for _, topologyCount := range []string{
		matchAdminCapture(createDatabaseRE, query, 4),
		matchAdminCapture(createOrReplaceDatabaseRE, query, 3),
		matchAdminCapture(alterDatabaseTopologyRE, query, 3),
	} {
		if topologyCount == "" {
			continue
		}
		if topologyCount != "1" {
			return fmt.Errorf("requested database topology requires %s primary allocation(s); this runtime supports one primary", topologyCount)
		}
	}
	return nil
}

func matchAdminCapture(pattern *regexp.Regexp, query string, group int) string {
	if pattern == nil {
		return ""
	}
	match := pattern.FindStringSubmatch(query)
	if group >= len(match) {
		return ""
	}
	return match[group]
}

func databaseLifecycleIdentity(query string, manager databaseManagerView) (name, databaseType, requested, state string) {
	for _, candidate := range []struct {
		pattern   *regexp.Regexp
		group     int
		typeName  string
		requested string
		current   string
	}{
		{createOrReplaceCompositeRE, 1, "composite", "online", "creating"},
		{createCompositeRE, 1, "composite", "online", "creating"},
		{createOrReplaceDatabaseRE, 1, "standard", "online", "creating"},
		{createDatabaseRE, 1, "standard", "online", "creating"},
		{dropCompositeRE, 1, "composite", "offline", "dropping"},
		{dropDatabaseRE, 1, "standard", "offline", "dropping"},
		{startDatabaseRE, 1, "standard", "online", "starting"},
		{stopDatabaseRE, 1, "standard", "offline", "stopping"},
		{alterDatabaseTopologyRE, 1, "standard", "online", "updating"},
		{alterAccessRE, 1, "standard", "online", "updating"},
		{alterDefaultLanguageRE, 1, "standard", "online", "updating"},
		{alterDatabaseOptionRE, 1, "standard", "online", "updating"},
		{removeDatabaseOptionRE, 1, "standard", "online", "updating"},
	} {
		if candidate.pattern == nil {
			continue
		}
		match := candidate.pattern.FindStringSubmatch(query)
		if len(match) <= candidate.group {
			continue
		}
		name = unquoteAdminIdentifier(match[candidate.group])
		databaseType, requested, state = candidate.typeName, candidate.requested, candidate.current
		if manager != nil && manager.IsCompositeDatabase(name) {
			databaseType = "composite"
		}
		return name, databaseType, requested, state
	}
	return "", "standard", "online", "updating"
}

type databaseManagerView interface {
	IsCompositeDatabase(name string) bool
}

func (s *Server) applyDatabaseLifecycleStates(result *cypher.Result) *cypher.Result {
	if result == nil {
		return result
	}
	s.lifecycleMu.Lock()
	states := make(map[string]databaseLifecycleState, len(s.lifecycleStates))
	for name, state := range s.lifecycleStates {
		states[name] = state
	}
	s.lifecycleMu.Unlock()
	if s.manager != nil {
		for _, status := range s.manager.DatabaseLifecycleStatuses() {
			if _, exists := states[status.Database]; exists {
				continue
			}
			states[status.Database] = databaseLifecycleState{
				jobID: status.JobID, databaseType: status.DatabaseType,
				requested: status.Requested, state: status.State, message: status.Message,
			}
		}
	}
	if len(states) == 0 {
		return result
	}
	out := *result
	out.Columns = append([]string(nil), result.Columns...)
	out.Rows = cloneAdminRows(result.Rows)
	out.RawRows = cloneAdminRows(result.RawRows)
	columns := make(map[string]int, len(out.Columns))
	for index, column := range out.Columns {
		columns[strings.ToLower(column)] = index
	}
	nameIndex, hasName := columns["name"]
	requestedIndex, hasRequested := columns["requestedstatus"]
	currentIndex, hasCurrent := columns["currentstatus"]
	messageIndex, hasMessage := columns["statusmessage"]
	if !hasName {
		return &out
	}
	seen := make(map[string]bool, len(states))
	for rowIndex, row := range out.Rows {
		if nameIndex >= len(row) {
			continue
		}
		name := fmt.Sprint(row[nameIndex])
		state, ok := states[name]
		if !ok {
			continue
		}
		seen[name] = true
		applyLifecycleStateToRow(row, state, requestedIndex, hasRequested, currentIndex, hasCurrent, messageIndex, hasMessage)
		out.Rows[rowIndex] = row
		if rowIndex < len(out.RawRows) {
			out.RawRows[rowIndex] = append([]any(nil), row...)
		}
	}
	for name, state := range states {
		if seen[name] {
			continue
		}
		row := make([]any, len(out.Columns))
		for field, index := range columns {
			switch field {
			case "name":
				row[index] = name
			case "type":
				row[index] = state.databaseType
			case "aliases":
				row[index] = []any{}
			case "access":
				row[index] = "read-write"
			case "role":
				row[index] = "primary"
			case "writer":
				row[index] = false
			case "default":
				row[index] = false
			case "options":
				row[index] = map[string]any{}
			case "defaultlanguage":
				row[index] = "CYPHER 5"
			}
		}
		applyLifecycleStateToRow(row, state, requestedIndex, hasRequested, currentIndex, hasCurrent, messageIndex, hasMessage)
		out.Rows = append(out.Rows, row)
		out.RawRows = append(out.RawRows, append([]any(nil), row...))
	}
	return &out
}

func applyLifecycleStateToRow(row []any, state databaseLifecycleState, requestedIndex int, hasRequested bool, currentIndex int, hasCurrent bool, messageIndex int, hasMessage bool) {
	if hasRequested && requestedIndex < len(row) {
		row[requestedIndex] = state.requested
	}
	if hasCurrent && currentIndex < len(row) {
		row[currentIndex] = state.state
	}
	if hasMessage && messageIndex < len(row) {
		row[messageIndex] = state.message
	}
}

func cloneAdminRows(rows [][]any) [][]any {
	if rows == nil {
		return nil
	}
	out := make([][]any, len(rows))
	for index, row := range rows {
		out[index] = append([]any(nil), row...)
	}
	return out
}

type databaseLifecycleJob struct {
	id           uint64
	database     string
	databaseType string
	requested    string
	state        string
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

// isDatabaseSettingCommand reports whether query only edits a database's
// catalog configuration. NOWAIT skips waiting for a database to change state;
// it does not defer the configuration commit, so these changes must be visible
// to every session once the statement returns.
func isDatabaseSettingCommand(query string) bool {
	return alterDefaultLanguageRE.MatchString(query) ||
		alterDatabaseOptionRE.MatchString(query) ||
		removeDatabaseOptionRE.MatchString(query)
}

// enqueueDatabaseLifecycle serializes management jobs while allowing callers
// to either wait for completion or return immediately. Jobs are not cancelled
// when a caller's WAIT deadline expires.
func (s *Server) enqueueDatabaseLifecycle(database, databaseType, requested, state string, run func() (*cypher.Result, bool, error)) (*databaseLifecycleJob, error) {
	return s.enqueueDatabaseJob(database, databaseType, requested, state, false, run)
}

// enqueueDatabaseJob orders lifecycle jobs globally. Setting jobs follow only
// earlier jobs for the same database, so a slow operation on another database
// cannot hold up a caller that needs the configuration committed.
func (s *Server) enqueueDatabaseJob(database, databaseType, requested, state string, setting bool, run func() (*cypher.Result, bool, error)) (*databaseLifecycleJob, error) {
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
	if s.lifecycleDatabaseTails == nil {
		s.lifecycleDatabaseTails = make(map[string]<-chan struct{})
	}
	s.lifecycleDatabaseTails[orderKey] = job.done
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
		s.lifecycleMu.Unlock()
		close(job.done)
	}()
	return job, nil
}

func (s *Server) executeDatabaseLifecycleWithWait(requester *connState, query string, params cypher.Params, option databaseWaitOption) (*cypher.Result, bool, error) {
	if s.manager == nil {
		return nil, true, fmt.Errorf("database administration requires a catalog server")
	}
	// The verified bearer is connection-scoped. Capture it before returning
	// from NOWAIT rather than retaining a mutable connection state pointer.
	var lifecycleRequester *connState
	if requester != nil {
		lifecycleRequester = &connState{remoteBearerToken: requester.remoteBearerToken}
	}
	var manager databaseManagerView
	if s.manager != nil {
		manager = s.manager
	}
	database, databaseType, requested, state := databaseLifecycleIdentity(query, manager)
	setting := isDatabaseSettingCommand(query)
	job, err := s.enqueueDatabaseJob(database, databaseType, requested, state, setting, func() (*cypher.Result, bool, error) {
		return s.executeAdminQueryCoreWithParams(lifecycleRequester, query, params)
	})
	if err != nil {
		return nil, true, err
	}
	if option.mode == "NOWAIT" {
		if setting {
			<-job.done
			if job.err != nil {
				return nil, true, job.err
			}
		}
		return &cypher.Result{}, true, nil
	}
	if option.timeout == 0 {
		select {
		case <-job.done:
			return s.completedDatabaseLifecycle(requester, job)
		default:
			return databaseLifecycleWaitResult(requester, false), true, nil
		}
	}
	timer := time.NewTimer(option.timeout)
	defer timer.Stop()
	select {
	case <-job.done:
		return s.completedDatabaseLifecycle(requester, job)
	case <-timer.C:
		return databaseLifecycleWaitResult(requester, false), true, nil
	}
}

func (s *Server) completedDatabaseLifecycle(requester *connState, job *databaseLifecycleJob) (*cypher.Result, bool, error) {
	if job.err != nil {
		return nil, true, job.err
	}
	return databaseLifecycleWaitResult(requester, true), true, nil
}

func databaseLifecycleWaitResult(requester *connState, success bool) *cypher.Result {
	address := "local"
	if requester != nil && requester.serverAddress != "" {
		address = requester.serverAddress
	}
	state, message := "Pending", "operation continues in the background after the WAIT timeout"
	if success {
		state, message = "CaughtUp", "caught up"
	}
	row := []any{address, state, message, success}
	return &cypher.Result{
		Columns: []string{"address", "state", "message", "success"},
		Rows:    [][]any{row},
		RawRows: [][]any{row},
	}
}
