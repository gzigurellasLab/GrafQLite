package db

import (
	"strings"

	"github.com/gzigurella/GrafQLite/internal/cypher"
)

// queryAdministration handles the SHOW table sources and their projections.
// These commands are intentionally kept outside the Cypher execution path.
func (d *DB) queryAdministration(src string, p cypher.Params) (*cypher.Result, bool, error) {
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(src, ";")), "SHOW CONSTRAINTS") {
		return d.showConstraints(), true, nil
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(src, ";")), "SHOW INDEXES") {
		return d.showIndexes(), true, nil
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(src, ";")), "SHOW FULLTEXT INDEXES") {
		return d.showIndexesByType("FULLTEXT"), true, nil
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(src, ";")), "SHOW VECTOR INDEXES") {
		return d.showIndexesByType("VECTOR"), true, nil
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(src, ";")), "SHOW RANGE INDEXES") {
		return d.showIndexesByType("RANGE"), true, nil
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(src, ";")), "SHOW TEXT INDEXES") {
		return d.showIndexesByType("TEXT"), true, nil
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(src, ";")), "SHOW LOOKUP INDEXES") {
		return d.showIndexesByType("LOOKUP"), true, nil
	}
	if result, handled, err := showAdminPipeline(src, "SHOW PROCEDURES YIELD ", d.showProcedures()); handled {
		return result, true, err
	}
	if result, handled, err := showAdminPipeline(src, "SHOW DATABASES YIELD ", d.showDatabases()); handled {
		return result, true, err
	}
	for _, view := range []struct {
		prefix string
		result *cypher.Result
	}{
		{"SHOW CONSTRAINTS YIELD ", d.showConstraints()},
		{"SHOW INDEXES YIELD ", d.showIndexes()},
		{"SHOW FULLTEXT INDEXES YIELD ", d.showIndexesByType("FULLTEXT")},
		{"SHOW VECTOR INDEXES YIELD ", d.showIndexesByType("VECTOR")},
		{"SHOW RANGE INDEXES YIELD ", d.showIndexesByType("RANGE")},
		{"SHOW TEXT INDEXES YIELD ", d.showIndexesByType("TEXT")},
		{"SHOW LOOKUP INDEXES YIELD ", d.showIndexesByType("LOOKUP")},
	} {
		if result, handled, err := showAdminPipeline(src, view.prefix, view.result); handled {
			return result, true, err
		}
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(src, ";")), "SHOW DATABASES") {
		return d.showDatabases(), true, nil
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(src, ";")), "SHOW PROCEDURES") {
		return d.showProcedures(), true, nil
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(src, ";")), "SHOW TRANSACTIONS") {
		return d.showTransactions(p), true, nil
	}
	if match := showTransactionsByIDRE.FindStringSubmatch(src); match != nil {
		ids, err := parseTransactionIDs(match[1])
		if err != nil {
			return &cypher.Result{}, true, err
		}
		filtered := make(cypher.Params, len(p)+1)
		for key, value := range p {
			filtered[key] = value
		}
		filtered["__gql.transactionIDs"] = ids
		return d.showTransactions(filtered), true, nil
	}
	if result, handled, err := showAdminPipeline(src, "SHOW TRANSACTIONS YIELD ", d.showTransactions(p)); handled {
		return result, true, err
	}
	return nil, false, nil
}
