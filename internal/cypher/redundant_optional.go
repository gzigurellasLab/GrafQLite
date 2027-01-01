package cypher

// noteOptional keeps what is to report about the OPTIONAL of a call that ends
// at p.pos, if the call returns no rows that could be missing.
func (p *parser) noteOptional(offset int, status func(version string) map[string]any) {
	if p.optionals != nil {
		p.optionals[offset] = deprecatedUse{offset: offset, status: status}
	}
}

func redundantOptionalProcedure(name string) func(string) map[string]any {
	return func(version string) map[string]any {
		procedure, found := ProcedureForCypherVersion(name, version)
		if !found || len(procedure.Outs) != 0 {
			return nil
		}
		return map[string]any{
			"gql_status":         "03N61",
			"neo4j_code":         "Neo.ClientNotification.Statement.RedundantOptionalProcedure",
			"title":              "The use of `OPTIONAL` is redundant when `CALL` is a void procedure.",
			"description":        "The use of `OPTIONAL` is redundant as `CALL " + procedure.Name + "` is a void procedure.",
			"status_description": "info: redundant optional procedure. The use of `OPTIONAL` is redundant as `CALL " + procedure.Name + "()` is a void procedure.",
		}
	}
}

func redundantOptionalSubquery(clauses []Clause) func(string) map[string]any {
	return func(string) map[string]any {
		if returnsRows(clauses) {
			return nil
		}
		const description = "The use of `OPTIONAL` is redundant as `CALL` is a unit subquery."
		return map[string]any{
			"gql_status":         "03N62",
			"neo4j_code":         "Neo.ClientNotification.Statement.RedundantOptionalSubquery",
			"title":              "The use of `OPTIONAL` is redundant when `CALL` is a unit subquery.",
			"description":        description,
			"status_description": "info: redundant optional subquery. " + description,
		}
	}
}

// returnsRows tells whether the clauses of a subquery end with RETURN.
func returnsRows(clauses []Clause) bool {
	if len(clauses) == 0 {
		return false
	}
	switch last := clauses[len(clauses)-1].(type) {
	case ReturnClause:
		return true
	case UnionClause:
		return returnsRows(last.Query.Clauses)
	case ConditionalClause:
		return returnsRows(last.Branches[0].Query.Clauses)
	}
	return false
}
