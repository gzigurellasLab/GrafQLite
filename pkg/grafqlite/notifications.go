package grafqlite

import (
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// Notification is a hint about a query that has run, such as a deprecated
// function or a label that the database does not have.
type Notification struct {
	Code        string // such as "Neo.ClientNotification.Statement.CartesianProduct"
	GQLStatus   string // such as "03N90"
	Title       string
	Description string
	Severity    string // WARNING or INFORMATION
	Category    string // such as DEPRECATION, PERFORMANCE or SCHEMA
	// Line and Column are the place in the query. They count from 1 and are 0
	// if the notification has no place.
	Line, Column int
}

// source is the query that a result comes from.
type source struct {
	database *db.DB
	query    string
	params   cypher.Params
	statuses []any // from running the query
}

// Notifications returns the notifications that Neo4j sends with the result. It
// looks for them when it is called, so queries do not take longer.
func (r Result) Notifications() []Notification {
	if r.source == nil {
		return nil
	}
	var out []Notification
	for _, value := range append(r.source.statuses[:len(r.source.statuses):len(r.source.statuses)], r.source.database.Notifications(r.source.query, r.source.params)...) {
		status, _ := value.(map[string]any)
		text := func(from map[string]any, name string) string {
			value, _ := from[name].(string)
			return value
		}
		record, _ := status["diagnostic_record"].(map[string]any)
		place, _ := record["_position"].(map[string]any)
		number := func(name string) int {
			value, _ := place[name].(int64)
			return int(value)
		}
		out = append(out, Notification{
			Code: text(status, "neo4j_code"), GQLStatus: text(status, "gql_status"),
			Title: text(status, "title"), Description: text(status, "description"),
			Severity: text(record, "_severity"), Category: text(record, "_classification"),
			Line: number("line"), Column: number("column"),
		})
	}
	return out
}
