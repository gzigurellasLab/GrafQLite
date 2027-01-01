package boltserver

import (
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// userDatabases describes every database but system, and names this server.
func (s *Server) userDatabases() (statuses []db.DatabaseStatus, serverID string) {
	switch {
	case s.manager != nil:
		statuses = s.applyDatabaseLifecycleStates(s.manager.DatabaseStatuses())
		if s.catalog != nil {
			statuses = s.catalog.applyTo(statuses)
		}
		return statuses, s.manager.LocalServerID()
	case s.db != nil:
		status := s.db.Status()
		status.ServerID = standaloneServerID(status.ID)
		return []db.DatabaseStatus{status}, status.ServerID
	}
	return nil, ""
}

// databaseStatuses describes the databases that a user can see.
func (s *Server) databaseStatuses(requester *connState) []db.DatabaseStatus {
	principal := ""
	if requester != nil {
		principal = requester.principal
	}
	s.usersMu.RLock()
	home := s.homeGraphLocked(principal)
	s.usersMu.RUnlock()
	statuses, serverID := s.userDatabases()
	systems := []db.DatabaseStatus{db.SystemDatabaseStatus(serverID, statuses)}
	language := cypher.DefaultLanguage()
	if s.manager != nil {
		systems = s.manager.SystemStatuses(statuses)
		language = s.manager.DefaultLanguage("system")
	}
	if language != "" {
		for i := range systems {
			systems[i].DefaultLanguage = "CYPHER " + language
		}
	}
	if requester != nil && s.restricts(requester) {
		statuses = slices.DeleteFunc(statuses, func(status db.DatabaseStatus) bool {
			return !s.databaseNameVisibleTo(requester, status.Name)
		})
	}
	// Every user can see the system database.
	statuses = append(statuses, systems...)
	slices.SortStableFunc(statuses, func(a, b db.DatabaseStatus) int { return strings.Compare(a.Name, b.Name) })
	for index := range statuses {
		status := &statuses[index]
		status.Home = strings.EqualFold(status.Name, home)
		if status.Address == "" && status.ServerID == serverID && status.CurrentStatus == "online" && requester != nil {
			status.Address = requester.serverAddress
		}
	}
	return statuses
}

func (s *Server) showDatabases(requester *connState, command cypher.ShowDatabasesCommand, params cypher.Params) (*cypher.Result, bool, error) {
	statuses, err := db.SelectDatabases(s.databaseStatuses(requester), command, params)
	if err != nil {
		return nil, true, err
	}
	version, _ := params[cypher.CypherVersionParam].(string)
	table := db.DatabaseTable(statuses, command, version)
	if command.Yield == "" {
		return db.DefaultShowView(table, command.Noun()), true, nil
	}
	return s.showPipelineWithSelectedDatabase(requester, "SHOW DATABASES YIELD "+command.Yield, "SHOW DATABASES YIELD ", table, params)
}
