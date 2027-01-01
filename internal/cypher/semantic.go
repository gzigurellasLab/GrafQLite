package cypher

// Semantic analysis: compile-time checks matching Neo4j's front-end so that
// queries which must fail (undefined variables, already-bound entities,
// column-name conflicts, …) are rejected even when the failing clause would
// see zero rows at runtime.

type semVar struct {
	kind         string // "node", "rel", "value", "path", or "list"
	groupElement string // "node" or "rel" when a list is a quantified-pattern group variable
	cypherType   string // expression type when statically known
	created      bool   // whether the clause that is checked creates it, see creation
}

type semScope struct {
	vars          map[string]semVar
	imported      map[string]semVar // scope-clause variables are global within their CALL subquery
	cypherVersion string
	params        Params // whose types are known, see parameterType
	// redeclarable holds the outer variables that a FOREACH body has not used.
	redeclarable map[string]bool
	owners       ownerTypes // see noteOwner
	// deprecations has what the types show to be deprecated, if it is not nil.
	deprecations map[int]deprecatedUse
	creation     *creation // the clause whose properties are checked
	aggregates   aggregateUse
	forgotten    forgottenVariables
}

func newSemScope() *semScope {
	return &semScope{vars: map[string]semVar{}, imported: map[string]semVar{}}
}

func cloneSemScope(source *semScope) *semScope {
	clone := newSemScope()
	if source == nil {
		return clone
	}
	clone.params = source.params
	clone.cypherVersion, clone.owners, clone.deprecations = source.cypherVersion, source.owners, source.deprecations
	clone.creation, clone.forgotten = source.creation, source.forgotten
	for name, value := range source.vars {
		clone.vars[name] = value
	}
	for name, value := range source.imported {
		clone.imported[name] = value
	}
	return clone
}

func childSemScope(source *semScope) *semScope {
	child := newSemScope()
	if source != nil {
		child.params = source.params
		child.cypherVersion, child.owners, child.deprecations = source.cypherVersion, source.owners, source.deprecations
		child.creation, child.forgotten = source.creation, source.forgotten
	}
	return child
}

// foreachSemScope is the scope of a FOREACH body. It sees the outer variables,
// and can declare each one again until it uses it.
func foreachSemScope(source *semScope, loopVariable string) *semScope {
	scope := cloneSemScope(source)
	scope.redeclarable = make(map[string]bool, len(source.vars))
	for name := range source.vars {
		scope.redeclarable[name] = true
	}
	scope.vars[loopVariable] = semVar{kind: "value"}
	delete(scope.redeclarable, loopVariable)
	return scope
}

// redeclare hides the outer variables that the patterns declare again.
func (s *semScope) redeclare(patterns ...Pattern) {
	for _, name := range declaredVariables(patterns...) {
		if s.redeclarable[name] {
			delete(s.redeclarable, name)
			delete(s.vars, name)
			delete(s.imported, name)
		}
	}
}

// DeclaredVariables returns the variables that a CREATE or MERGE clause always
// declares. In a FOREACH body they hide outer variables with the same name.
func DeclaredVariables(clause Clause) []string {
	switch value := clause.(type) {
	case CreateClause:
		return declaredVariables(value.Patterns...)
	case MergeClause:
		return declaredVariables(value.Pattern)
	}
	return nil
}

// declaredVariables returns the variables that patterns of CREATE or MERGE
// always declare. A node that is part of a longer pattern can be a reference.
func declaredVariables(patterns ...Pattern) []string {
	var names []string
	for _, pattern := range patterns {
		if pattern.PathVar != "" {
			names = append(names, pattern.PathVar)
		}
		for _, element := range pattern.Elements {
			switch value := element.(type) {
			case NodeElem:
				if value.Var != "" && len(pattern.Elements) == 1 {
					names = append(names, value.Var)
				}
			case RelElem:
				if value.Var != "" {
					names = append(names, value.Var)
				}
			}
		}
	}
	return names
}

func (s *semScope) has(name string) bool { _, ok := s.vars[name]; return ok }

// knownFunctions mirrors the built-in scalar + aggregate dispatch. User-defined
// functions are resolved dynamically through the concurrency-safe registry.
var knownFunctions = buildKnownFunctionSet()

func buildKnownFunctionSet() map[string]bool {
	m := map[string]bool{}
	for name := range aggFunctions {
		m[name] = true
	}
	for name := range scalarFns {
		m[name] = true
	}
	for name := range ctxFns {
		m[name] = true
	}
	// These names are evaluated without an entry in the tables.
	for _, name := range []string{
		"date.truncate", "datetime.truncate", "localdatetime.truncate", "localtime.truncate", "time.truncate",
		"timestamp", "allreduce", "__stringinterpolate", pathValue,
		"abac.native.user_tags", "abac.plugin.user_tags", "abac.oidc.user_attribute",
	} {
		m[name] = true
	}
	return m
}

// AnalyzeQuery runs compile-time semantic checks over a parsed query.
