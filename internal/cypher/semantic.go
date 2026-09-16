package cypher

// Semantic analysis: compile-time checks matching Neo4j's front-end so that
// queries which must fail (undefined variables, already-bound entities,
// column-name conflicts, …) are rejected even when the failing clause would
// see zero rows at runtime.

type semVar struct {
	kind string // "node", "rel", "value", "path"
}

type semScope struct {
	vars map[string]semVar
}

func newSemScope() *semScope { return &semScope{vars: map[string]semVar{}} }

func (s *semScope) has(name string) bool { _, ok := s.vars[name]; return ok }

// knownFunctions mirrors the scalar + aggregate functions dispatch so the
// front-end can raise UnknownFunction before execution.
var knownFunctions = buildKnownFunctionSet()

func buildKnownFunctionSet() map[string]bool {
	m := map[string]bool{}
	for name := range aggFunctions {
		m[name] = true
	}
	for _, name := range []string{
		"abs", "acos", "asin", "atan", "atan2", "btrim", "ceil", "char_length",
		"coalesce", "collflatten", "collindexof", "collinsert", "collmax",
		"collmin", "collremove", "collsort", "cos", "cosh", "cot", "coth", "date",
		"datetime", "degrees", "distance", "duration", "e", "elementid", "endnode",
		"exp", "floor", "format", "haversin", "head", "id", "isempty", "isnan",
		"keys", "labels", "last", "left", "length", "ln", "localdatetime",
		"localtime", "log", "log10", "ltrim", "nodes", "normalize", "nullif", "pi",
		"point", "point.distance", "properties", "radians", "rand", "randomuuid", "range",
		"relationships", "replace", "reverse", "right", "round", "rtrim", "sign",
		"sin", "sinh", "size", "split", "sqrt", "startnode", "stringindexof",
		"stringjoin", "stringregexreplace", "substring", "tail", "tan", "tanh",
		"time", "timestamp", "toboolean", "tobooleanlist", "tobooleanornull",
		"tofloat", "tofloatlist", "tofloatornull", "tointeger", "tointegerlist",
		"tointegerornull", "tolower", "tostring", "tostringlist", "tostringornull",
		"toupper", "trim", "type", "valuetype", "withinbbox", "durationbetween",
		"collflatten", "collindexof", "collinsert", "collmax", "collmin",
		"collremove", "collsort", "celldistinct", "celldistinctalias", "upper",
		"lower", "zoneddatetime", "zonedtime", "all", "any", "none", "single",
		"date.truncate",
		"datetime.truncate", "localdatetime.truncate", "localtime.truncate",
		"time.truncate", "duration.between", "duration.inseconds", "duration.indays", "duration.inmonths",
		"date.statement", "date.fromclock", "date.transaction",
		"datetime.fromclock", "localdatetime.fromclock", "localtime.fromclock",
		"time.fromclock", "date.realtime", "datetime.realtime",
		"date.transaction", "datetime.transaction", "datetime.statement",
		"datetime.realtime", "localtime.transaction", "localtime.statement",
		"localtime.realtime", "time.transaction", "time.statement", "time.realtime",
		"localdatetime.transaction", "localdatetime.statement", "localdatetime.realtime",
		"datetime.fromepoch",
		"localdatetime.fromepoch", "datetime.fromepochmillis",
		"localdatetime.fromepochmillis", "datetime.fromepochseconds",
		"localdatetime.fromepochseconds", "datetime.frommicroseconds",
		"localdatetime.frommicroseconds", "date.year", "date.quarter", "date.month",
		"date.week", "date.dayofquarter", "date.dayofweek", "date.dayofyear",
		"date.ordinalday", "date.weekday",
	} {
		m[name] = true
	}
	return m
}

// AnalyzeQuery runs compile-time semantic checks over a parsed query.
