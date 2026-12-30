package boltserver

import (
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// databaseStatuses describes the databases that a user can see.
func (s *Server) databaseStatuses(requester *connState) []db.DatabaseStatus {
	home := ""
	if requester != nil && requester.principal != "" {
		s.usersMu.RLock()
		home = s.users[requester.principal].HomeDatabase
		s.usersMu.RUnlock()
	}
	var statuses []db.DatabaseStatus
	serverID := ""
	switch {
	case s.manager != nil:
		statuses = s.applyDatabaseLifecycleStates(s.manager.DatabaseStatuses())
		serverID = s.manager.LocalServerID()
		if home == "" {
			home = s.manager.DefaultName()
		}
		home = s.manager.CanonicalName(home)
	case s.db != nil:
		statuses = []db.DatabaseStatus{s.db.Status()}
		serverID = standaloneServerID(statuses[0].ID)
		statuses[0].ServerID = serverID
		if home == "" {
			home = statuses[0].Name
		}
	}
	if requester != nil && s.authEnabled() {
		statuses = slices.DeleteFunc(statuses, func(status db.DatabaseStatus) bool {
			return !s.databaseNameVisibleTo(requester, status.Name)
		})
	}
	// Every user can see the system database.
	statuses = append(statuses, db.SystemDatabaseStatus(serverID, statuses))
	slices.SortFunc(statuses, func(a, b db.DatabaseStatus) int { return strings.Compare(a.Name, b.Name) })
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
