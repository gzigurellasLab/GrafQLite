package cypher

// readVariable keeps a use of a variable. A parser of a part of the text does
// not know the positions, and keeps none.
func (p *parser) readVariable(name string, t token) {
	if p.variables != nil {
		p.variables[t.start] = name
	}
}

// firstUses returns where a subquery, whose text lies between the offsets, uses
// each variable for the first time, if the text before it has the name, too.
func (p *parser) firstUses(start, end int) map[string]int {
	before := map[string]bool{}
	for offset, name := range p.variables {
		before[name] = before[name] || offset < start
	}
	uses := map[string]int{}
	for offset, name := range p.variables {
		if offset < start || offset >= end || !before[name] {
			continue
		}
		if first, found := uses[name]; !found || offset < first {
			uses[name] = offset
		}
	}
	p.deprecatedByType = p.deprecatedByType || len(uses) != 0
	return uses
}

// noteShadowed reports the variables of a CALL subquery that have the name of
// an outer variable which the subquery does not import.
func (s *semScope) noteShadowed(subquery SubqueryClause, inner *semScope) {
	if s.deprecations == nil {
		return
	}
	call := "CALL"
	if subquery.Optional {
		call = "OPTIONAL CALL"
	}
	for name, offset := range subquery.firstUses {
		_, outer := s.vars[name]
		_, imported := s.imported[name]
		if _, known := inner.vars[name]; known || !outer || imported {
			continue
		}
		s.deprecations[offset] = deprecatedUse{offset: offset, status: func(string) map[string]any {
			return map[string]any{
				"gql_status": "03N60",
				"neo4j_code": "Neo.ClientNotification.Statement.SubqueryVariableShadowing",
				"title":      "Variable in subquery is shadowing a variable with the same name from the outer scope.",
				"description": "Variable in subquery is shadowing a variable with the same name from the outer scope. If you want to use that variable instead, " +
					"it must be imported into the subquery using a variable scope clause. (the shadowing variable is: " + writtenName(name) + ")",
				"status_description": "info: subquery variable shadowing. The variable `" + writtenName(name) + "` in the subquery uses the same name as a variable from the outer query. " +
					"Use '" + call + " (`" + writtenName(name) + "`)' to import the one from the outer scope unless you want it to be a new variable.",
			}
		}}
	}
}

// noteShadowingIndexName reports the index of a SEARCH whose name is that of a
// variable: an index is never taken from a variable.
func (s *semScope) noteShadowingIndexName(search *SearchClause) {
	if _, found := s.vars[search.IndexName]; !found || s.deprecations == nil || search.nameAt == 0 {
		return
	}
	offset := int(search.nameAt) - 1
	s.deprecations[offset] = deprecatedUse{offset: offset, status: func(string) map[string]any {
		name, clause := "`"+writtenName(search.IndexName)+"`", search.Kind+" INDEX"
		const rest = " clause has the same name as a variable in scope. Regardless of what the variable evaluates to, it is the literal "
		return map[string]any{
			"gql_status":         "03N63",
			"neo4j_code":         "Neo.ClientNotification.Statement.IdentifierShadowingVariable",
			"title":              "An identifier is shadowing a variable in scope.",
			"description":        "The identifier " + name + " in the `" + clause + "`" + rest + name + " that will be used.",
			"status_description": "info: identifier shadowing variable. The identifier " + name + " in the " + clause + rest + name + " that will be used.",
		}
	}}
}
