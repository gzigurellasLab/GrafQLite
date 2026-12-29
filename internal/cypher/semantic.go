package cypher

// Semantic analysis: compile-time checks matching Neo4j's front-end so that
// queries which must fail (undefined variables, already-bound entities,
// column-name conflicts, …) are rejected even when the failing clause would
// see zero rows at runtime.

type semVar struct {
	kind         string // "node", "rel", "value", "path", or "list"
	groupElement string // "node" or "rel" when a list is a quantified-pattern group variable
	cypherType   string // expression type when statically known
}

type semScope struct {
	vars          map[string]semVar
	imported      map[string]semVar // scope-clause variables are global within their CALL subquery
	cypherVersion string
	// redeclarable holds the outer variables that a FOREACH body has not used.
	redeclarable map[string]bool
}

func newSemScope() *semScope {
	return &semScope{vars: map[string]semVar{}, imported: map[string]semVar{}}
}

func cloneSemScope(source *semScope) *semScope {
	clone := newSemScope()
	if source == nil {
		return clone
	}
	clone.cypherVersion = source.cypherVersion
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
		child.cypherVersion = source.cypherVersion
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
	for _, name := range []string{
		"abs", "acos", "asin", "atan", "atan2", "btrim", "ceil", "char_length",
		"coalesce", "collflatten", "collindexof", "collinsert", "collmax", "coll.distinct",
		"coll.flatten", "coll.indexof", "coll.insert", "coll.max", "coll.min", "coll.remove", "coll.sort",
		"collmin", "collremove", "collsort", "cos", "cosh", "cot", "coth", "date",
		"datetime", "degrees", "distance", "duration", "e", "elementid", "endnode",
		"exp", "floor", "format", "haversin", "head", "id", "isempty", "isnan",
		"keys", "labels", "last", "left", "length", "ln", "localdatetime",
		"localtime", "log", "log10", "ltrim", "nodes", "normalize", "nullif", "pi",
		"point", "point.distance", "point.withinbbox", "properties", "radians", "rand", "randomuuid", "range",
		"relationships", "replace", "reverse", "right", "round", "rtrim", "sign", "cardinality",
		"sin", "sinh", "size", "split", "sqrt", "startnode", "stringindexof",
		"stringjoin", "stringregexreplace", "substring", "tail", "tan", "tanh",
		"time", "timestamp", "toboolean", "tobooleanlist", "tobooleanornull",
		"tofloat", "tofloatlist", "tofloatornull", "tointeger", "tointegerlist",
		"tointegerornull", "tolower", "tostring", "tostringlist", "tostringornull",
		"toupper", "trim", "type", "valuetype", "withinbbox", "durationbetween",
		"collflatten", "collindexof", "collinsert", "collmax", "collmin",
		"collremove", "collsort", "celldistinct", "celldistinctalias", "upper",
		"lower", "zoneddatetime", "zonedtime", "zoned_datetime", "local_date_time", "local_time", "zoned_time", "duration_between", "all", "allreduce", "any", "none", "single",
		"date.truncate",
		"datetime.truncate", "localdatetime.truncate", "localtime.truncate",
		"time.truncate", "duration.between", "duration.inseconds", "duration.indays", "duration.inmonths",
		"date.statement", "date.fromclock", "date.transaction",
		"datetime.fromclock", "localdatetime.fromclock", "localtime.fromclock",
		"time.fromclock", "date.realtime", "datetime.realtime",
		"__stringinterpolate",
		"date.transaction", "datetime.transaction", "datetime.statement",
		"datetime.realtime", "localtime.transaction", "localtime.statement",
		"localtime.realtime", "time.transaction", "time.statement", "time.realtime",
		"localdatetime.transaction", "localdatetime.statement", "localdatetime.realtime",
		"datetime.fromepoch",
		"datetime.fromepochmillis", "date.year", "date.quarter", "date.month",
		"date.week", "date.dayofquarter", "date.dayofweek", "date.dayofyear",
		"abac.native.user_tags", "abac.oidc.user_attribute",
		"date.ordinalday", "date.weekday",
	} {
		m[name] = true
	}
	return m
}

// AnalyzeQuery runs compile-time semantic checks over a parsed query.
