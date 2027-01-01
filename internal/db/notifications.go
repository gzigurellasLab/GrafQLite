package db

import "github.com/gzigurellasLab/GrafQLite/internal/cypher"

// Notifications returns the notifications that follow from the text of a query:
// what is deprecated or slow in it, and the names that the database lacks. The
// database can be nil if it is not known.
func (d *DB) Notifications(query string, params cypher.Params) []any {
	parsed, err := cypher.Parse(query)
	if err != nil {
		return nil
	}
	version, _ := params[cypher.CypherVersionParam].(string)
	out := append(cypher.DeprecationWarnings(parsed, version), cypher.CartesianProductWarnings(parsed, version)...)
	out = append(out, cypher.ShortestPathWarnings(parsed)...)
	out = append(out, cypher.ExhaustiveShortestPathWarnings(parsed)...)
	out = append(out, cypher.UnmatchableTypeWarnings(parsed)...)
	out = append(out, cypher.RepeatedRelationshipWarnings(parsed)...)
	out = append(out, cypher.RuntimeWarnings(parsed)...)
	out = append(out, cypher.MissingParameterWarnings(parsed, params)...)
	if d == nil {
		return out
	}
	out = append(out, cypher.UnknownNameWarnings(parsed, version, d, d.databaseName)...)
	out = append(out, cypher.DynamicPropertyWarnings(parsed, d.IndexCatalog())...)
	_, committed := d.ds.Snapshot()
	return append(out, cypher.LoadCSVWarnings(parsed, committed, params)...)
}
