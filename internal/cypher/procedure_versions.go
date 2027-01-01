package cypher

import (
	"maps"
	"slices"
	"strings"
)

// procedureInCypher25 is what differs from Cypher 5 for one procedure.
type procedureInCypher25 struct {
	removed      bool
	deprecatedBy string
	description  string
	args         []ProcParam
}

var proceduresInCypher25 = map[string]procedureInCypher25{
	"db.create.setVectorProperty":          {removed: true},
	"db.index.vector.createNodeIndex":      {removed: true},
	"dbms.cluster.readReplicaToggle":       {removed: true},
	"dbms.cluster.uncordonServer":          {removed: true},
	"dbms.quarantineDatabase":              {removed: true},
	"dbms.upgrade":                         {removed: true},
	"dbms.upgradeStatus":                   {removed: true},
	"db.index.fulltext.queryNodes":         {deprecatedBy: "SEARCH"},
	"db.index.fulltext.queryRelationships": {deprecatedBy: "SEARCH"},
	"db.index.vector.queryNodes":           {deprecatedBy: "SEARCH"},
	"db.index.vector.queryRelationships":   {deprecatedBy: "SEARCH"},
	"db.prepareForReplanning": {
		description: "Triggers an index resample and waits for its completion. If the wait time is 0, it skips waiting. After that, the procedure clears query caches. Once the process is complete, queries are planned using the latest database statistics.",
	},
	"db.schema.visualization": {
		description: schemaVisualizationDescription + "Set the flag to false to get more accurate results. Setting the flag to false could affect performance.",
		args: []ProcParam{{Name: "estimate", Type: "BOOLEAN", Optional: true, HasDefault: true, Default: true,
			Description: "Toggles a scan of the database for a more correct schema, can affect performance"}},
	},
}

// lookupProcedureForVersion returns a procedure as a version of Cypher has it.
func lookupProcedureForVersion(name, version string) (*Procedure, bool) {
	procedure, ok := lookupProcedure(name)
	if !ok || !procedure.engineOwned {
		return procedure, ok
	}
	if !strings.HasPrefix(version, "25") {
		if newer := func(out ProcOut) bool { return out.inCypher25 }; slices.ContainsFunc(procedure.Outs, newer) {
			older := *procedure
			older.Outs = slices.DeleteFunc(slices.Clone(older.Outs), newer)
			return &older, true
		}
		return procedure, true
	}
	differs, ok := proceduresInCypher25[name]
	if !ok {
		return procedure, true
	}
	if differs.removed {
		return nil, false
	}
	adjusted := *procedure
	if differs.deprecatedBy != "" {
		adjusted.IsDeprecated, adjusted.DeprecatedBy = true, differs.deprecatedBy
		adjusted.Options = map[string]any{"deprecated": true}
	}
	if differs.description != "" {
		adjusted.Description = differs.description
	}
	if differs.args != nil {
		adjusted.Args = differs.args
	}
	return &adjusted, true
}

// ProcedureForCypherVersion returns a copy of a procedure as a version of
// Cypher has it.
func ProcedureForCypherVersion(name, version string) (Procedure, bool) {
	procedure, ok := lookupProcedureForVersion(name, version)
	if !ok {
		return Procedure{}, false
	}
	copied := *procedure
	copied.Options = maps.Clone(procedure.Options)
	return copied, true
}

// RegisteredProceduresForCypherVersion returns the procedures of a version of
// Cypher, by name.
func RegisteredProceduresForCypherVersion(version string) []Procedure {
	procMu.RLock()
	names := slices.Sorted(maps.Keys(procs))
	procMu.RUnlock()
	procedures := make([]Procedure, 0, len(names))
	for _, name := range names {
		if procedure, ok := ProcedureForCypherVersion(name, version); ok {
			procedures = append(procedures, procedure)
		}
	}
	return procedures
}
