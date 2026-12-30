package cypher

import (
	"sort"
	"strings"
)

// FunctionInfo is the introspection view of one function the expression
// evaluator can call. The catalog is derived from the same registries used by
// evalCall, so SHOW FUNCTIONS cannot advertise an unimplemented dispatcher key.
type FunctionInfo struct {
	Name                  string
	Category              string
	Description           string
	Signature             string
	IsBuiltIn             bool
	ArgumentDescription   []any
	ReturnDescription     string
	Aggregating           bool
	RolesExecution        []string
	RolesBoostedExecution []string
	IsDeprecated          bool
	DeprecatedBy          any
}

// RegisteredFunctions returns a stable catalog of built-in functions exposed
// by the evaluator. Internal spelling aliases are reported using their
// Cypher-facing names and duplicate aliases are collapsed.
func RegisteredFunctions() []FunctionInfo {
	names := make(map[string]bool)
	for name := range aggFunctions {
		addFunctionName(names, name)
	}
	for name := range scalarFns {
		addFunctionName(names, name)
	}
	for name := range ctxFns {
		addFunctionName(names, name)
	}
	for _, name := range []string{"all", "allReduce", "allShortestPaths", "any", "exists", "none", "reduce", "shortestPath", "single", "timestamp", "date.truncate", "datetime.truncate", "localdatetime.truncate", "localtime.truncate", "time.truncate"} {
		addFunctionName(names, name)
	}
	for _, name := range []string{"uuid", "uuid.mostSignificantBits", "uuid.leastSignificantBits", "abac.native.user_tags", "abac.oidc.user_attribute"} {
		addFunctionName(names, name)
	}
	userFunctions := userFunctionInfo()

	ordered := make([]string, 0, len(names))
	for name := range names {
		ordered = append(ordered, name)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if strings.EqualFold(ordered[i], ordered[j]) {
			return ordered[i] < ordered[j]
		}
		return strings.ToLower(ordered[i]) < strings.ToLower(ordered[j])
	})

	entries := make([]FunctionInfo, 0, len(ordered))
	for _, name := range ordered {
		aggregating := aggFunctions[strings.ToLower(name)]
		category := functionCategory(name, aggregating)
		description, signature, returnDescription := functionCatalogMetadata(name, category)
		if name == "allReduce" {
			description = "Evaluates `expression` against each element of `LIST<ANY>`, with the result stored in `accumulator`. Returns true if `predicate` holds for each iteration of `accumulator`."
		} else if name == "collect_list" {
			description = "Returns the collected values as a list; an alias of collect()."
		} else if name == "percentile_cont" {
			description = "Returns a percentile using linear interpolation; an alias of percentileCont()."
		} else if name == "percentile_disc" {
			description = "Returns a discrete percentile; an alias of percentileDisc()."
		} else if name == "coll.distinct" {
			description = "Returns the input list with duplicate values removed, preserving first-occurrence order."
		} else if name == "cardinality" {
			description = "Returns the number of entries in a list or map, or elements in a path."
		}
		isDeprecated := strings.EqualFold(name, "id")
		var deprecatedBy any
		entry := FunctionInfo{
			Name: name, Category: category, Description: description,
			Signature: signature, IsBuiltIn: true,
			ArgumentDescription: functionArgumentMetadata(name), ReturnDescription: returnDescription, Aggregating: aggregating,
			RolesExecution: nil, RolesBoostedExecution: nil, IsDeprecated: isDeprecated, DeprecatedBy: deprecatedBy,
		}
		entries = append(entries, functionSignatureOverloads(entry)...)
	}
	entries = append(entries, userFunctions...)
	sort.Slice(entries, func(i, j int) bool {
		if strings.EqualFold(entries[i].Name, entries[j].Name) {
			return entries[i].Name < entries[j].Name
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	return entries
}

// RegisteredFunctionsForCypherVersion returns the callable catalog as it is
// exposed by the requested Cypher language profile. The unqualified catalog
// remains aligned with the Neo4j 5 compatibility reference; Cypher 25 adds
// newer type support and signatures whose runtime is explicitly version-gated.
func RegisteredFunctionsForCypherVersion(version string) []FunctionInfo {
	functions := RegisteredFunctions()
	version = strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(version), "CYPHER")))
	if version != "25" {
		// Neo4j Enterprise's current Cypher 5 catalog exposes the canonical
		// mixed-case spellings in addition to the legacy lowercase names used by
		// Community 5.26. Both are callable aliases in this evaluator, so retain
		// the Community rows and publish the Enterprise spellings as well.
		functions = appendStandardDeviationCanonicalAliases(functions)
		for index := range functions {
			switch functions[index].Name {
			case "graph.names":
				functions[index].Description = "Lists the names of graphs in the current database."
			case "graph.propertiesByName":
				functions[index].Description = "Returns the `MAP` of properties associated with a graph."
				functions[index].Signature = "graph.propertiesByName(graphName :: STRING) :: MAP"
				functions[index].ReturnDescription = "MAP"
				functions[index].ArgumentDescription = []any{map[string]any{
					"name": "graphName", "type": "STRING",
					"description":  "The name of the graph from which all associated properties will be returned.",
					"isDeprecated": false,
				}}
			case "db.nameFromElementId":
				functions[index].Description = "Resolves the database name for the given element id"
				functions[index].ArgumentDescription = []any{map[string]any{
					"name": "elementId", "type": "STRING",
					"description":  "An element id of a node or relationship.",
					"isDeprecated": false,
				}}
			}
		}
		return functions
	}
	functions = cypher25CatalogOverloads(functions)
	for index := range functions {
		switch functions[index].Name {
		case "stdev":
			functions[index].Name = "stDev"
			functions[index].Signature = "stDev(input :: FLOAT) :: FLOAT"
		case "stdevp":
			functions[index].Name = "stDevP"
			functions[index].Signature = "stDevP(input :: FLOAT) :: FLOAT"
		}
		switch functions[index].Name {
		case "toString":
			functions[index].Description = "Converts a value to a `STRING`."
		case "toStringOrNull":
			functions[index].Description = "Converts a value to a `STRING` using the same conversion rules as `toString()`, returning null instead of raising an error for any input it cannot convert."
		case "vector_norm":
			functions[index].Description = "Returns a `FLOAT` representing the distance between the given vector and an origin vector, which is a vector with the same dimension with all coordinates set to zero, calculated using the specified `vectorDistanceMetric`."
			functions[index].Signature = "vector_norm(vector :: VECTOR, vectorDistanceMetric :: [EUCLIDEAN, MANHATTAN]) :: FLOAT"
			functions[index].ArgumentDescription = []any{
				map[string]any{"name": "vector", "description": "A vector for which the norm to the origin vector will be computed.", "isDeprecated": false, "type": "VECTOR"},
				map[string]any{"name": "vectorDistanceMetric", "description": "The vector distance algorithm to calculate the distance by.", "isDeprecated": false, "type": "[EUCLIDEAN, MANHATTAN]"},
			}
		case "format":
			functions[index].Category = "Temporal"
		case "coll.flatten":
			functions[index].Category = "List"
		case "graph.propertiesByName":
			functions[index].Description = "Returns the `MAP` of properties associated with a graph."
			functions[index].Signature = "graph.propertiesByName(graphName :: STRING) :: MAP"
			functions[index].Category = "Graph"
			functions[index].ReturnDescription = "MAP"
			functions[index].ArgumentDescription = []any{map[string]any{"name": "graphName", "type": "STRING", "description": "The name of the graph from which all associated properties will be returned.", "isDeprecated": false}}
		case "path_length":
			functions[index].Description = "Returns the length of a `PATH`."
			functions[index].ArgumentDescription = []any{map[string]any{"name": "input", "type": "PATH", "description": "A path whose relationships will be counted.", "isDeprecated": false}}
		case "property_exists":
			functions[index].Description = "Returns true if the given node or relationship has a property with the given key, otherwise false. Returns null if the first argument is null."
			functions[index].Signature = "property_exists(element :: NODE | RELATIONSHIP, propertyKeyName :: STRING) :: BOOLEAN"
			functions[index].Category = "Predicate"
			functions[index].ReturnDescription = "BOOLEAN"
			functions[index].ArgumentDescription = []any{
				map[string]any{"name": "element", "type": "NODE | RELATIONSHIP", "description": "A node or relationship to check for the property.", "isDeprecated": false},
				map[string]any{"name": "propertyKeyName", "type": "STRING", "description": "The name of the property to check for.", "isDeprecated": false},
			}
		case "cosh", "coth", "sinh", "tanh":
			functions[index].Category = "Trigonometric"
			word := map[string]string{"cosh": "cosine", "coth": "cotangent", "sinh": "sine", "tanh": "tangent"}[functions[index].Name]
			functions[index].Description = "Returns the hyperbolic " + word + " of a `FLOAT`."
			functions[index].ArgumentDescription = []any{map[string]any{"name": "input", "type": "FLOAT", "description": "A value.", "isDeprecated": false}}
		case "ln":
			functions[index].Description = "Returns the natural logarithm of a `FLOAT`."
			functions[index].ArgumentDescription = []any{map[string]any{"name": "input", "type": "FLOAT", "description": "A value for which the natural logarithm will be returned.", "isDeprecated": false}}
		case "ceiling":
			functions[index].ArgumentDescription = []any{map[string]any{"name": "input", "type": "FLOAT", "description": "A value to be rounded to the nearest higher integer.", "isDeprecated": false}}
		case "coalesce":
			functions[index].Signature = "coalesce(input :: ANY ...) :: ANY"
		case "coll.distinct":
			functions[index].Description = "Returns the given list with all duplicate values removed."
			functions[index].ArgumentDescription = []any{map[string]any{"name": "list", "type": "LIST<ANY>", "description": "A list to be deduplicated.", "isDeprecated": false}}
		case "coll.sort":
			functions[index].Description = "Returns a sorted list."
			functions[index].ArgumentDescription = []any{map[string]any{"name": "list", "type": "LIST<ANY>", "description": "A list to be sorted.", "isDeprecated": false}}
		case "coll.min":
			functions[index].Description = "Returns the smallest value present in the given list."
			functions[index].ArgumentDescription = []any{map[string]any{"name": "list", "type": "LIST<ANY>", "description": "A list to be searched.", "isDeprecated": false}}
		case "coll.max":
			functions[index].Description = "Returns the largest value present in the given list.."
			functions[index].ArgumentDescription = []any{map[string]any{"name": "list", "type": "LIST<ANY>", "description": "A list to be searched.", "isDeprecated": false}}
		case "coll.indexOf":
			functions[index].Description = "Returns the index for the first match of a value in the given list or -1 if the value is not present."
			functions[index].ArgumentDescription = []any{
				map[string]any{"name": "list", "type": "LIST<ANY>", "description": "A list to be searched.", "isDeprecated": false},
				map[string]any{"name": "value", "type": "ANY", "description": "A value to search for.", "isDeprecated": false},
			}
		case "coll.insert":
			functions[index].Description = "Returns a list with the given value inserted at the given index."
			functions[index].ArgumentDescription = []any{
				map[string]any{"name": "list", "type": "LIST<ANY>", "description": "A list to add to.", "isDeprecated": false},
				map[string]any{"name": "index", "type": "INTEGER", "description": "The index to add the given value at.", "isDeprecated": false},
				map[string]any{"name": "value", "type": "ANY", "description": "The value to add into the list.", "isDeprecated": false},
			}
		case "coll.remove":
			functions[index].ArgumentDescription = []any{
				map[string]any{"name": "list", "type": "LIST<ANY>", "description": "A list to remove a value from.", "isDeprecated": false},
				map[string]any{"name": "index", "type": "INTEGER", "description": "The index of the value to be removed.", "isDeprecated": false},
			}
		case "graph.names":
			functions[index].Description = "Lists the names of graphs in the current database."
		case "db.nameFromElementId":
			functions[index].Description = "Resolves the database name for the given element id"
			functions[index].ArgumentDescription = []any{map[string]any{"name": "elementId", "type": "STRING", "description": "An element id of a node or relationship.", "isDeprecated": false}}
		case "cardinality":
			functions[index].Description = "Returns the number of keys in a `MAP`, the number of elements in a `LIST`, or the number of nodes and relationships in a `PATH`."
			functions[index].ArgumentDescription = []any{map[string]any{"name": "input", "type": "MAP | LIST<ANY> | PATH", "description": "A map, list or path whose cardinality is to be calculated.", "isDeprecated": false}}
		case "duration_between":
			functions[index].Description = "Computes the `DURATION` between the `from` instant (inclusive) and the `to` instant (exclusive) in logical units."
			functions[index].ArgumentDescription = []any{
				map[string]any{"name": "from", "type": "ANY", "description": "A temporal instant type (`DATE`, `LOCAL TIME`, `ZONED TIME`, `LOCAL DATETIME`, `ZONED DATETIME`) representing the starting instant.", "isDeprecated": false},
				map[string]any{"name": "to", "type": "ANY", "description": "A temporal instant type (`DATE`, `LOCAL TIME`, `ZONED TIME`, `LOCAL DATETIME`, `ZONED DATETIME`) representing the ending instant.", "isDeprecated": false},
			}
		case "collect_list":
			functions[index].Description = "Returns a list containing the values returned by an expression."
			functions[index].ArgumentDescription = []any{map[string]any{"name": "input", "type": "ANY", "description": "A value aggregated into a list.", "isDeprecated": false}}
		case "percentile_cont", "percentile_disc":
			if functions[index].Name == "percentile_cont" {
				functions[index].Description = "Returns the percentile of a value over a group using linear interpolation."
			} else {
				functions[index].Description = "Returns the nearest `INTEGER` or `FLOAT` value to the given percentile over a group using a rounding method."
			}
			functions[index].ArgumentDescription = []any{
				map[string]any{"name": "input", "type": map[string]string{"percentile_cont": "FLOAT", "percentile_disc": "INTEGER | FLOAT"}[functions[index].Name], "description": "A value to be aggregated.", "isDeprecated": false},
				map[string]any{"name": "percentile", "type": "FLOAT", "description": "A percentile between 0.0 and 1.0.", "isDeprecated": false},
			}
		case "stdev_samp", "stdev_pop":
			if functions[index].Name == "stdev_samp" {
				functions[index].Description = "Returns the standard deviation for the given value over a group for a sample of a population."
			} else {
				functions[index].Description = "Returns the standard deviation for the given value over a group for an entire population."
			}
			description := "The value to calculate the standard deviation of."
			if functions[index].Name == "stdev_pop" {
				description = "The value to calculate the population standard deviation of."
			}
			functions[index].ArgumentDescription = []any{map[string]any{"name": "input", "type": "FLOAT", "description": description, "isDeprecated": false}}
		case "string.indexOf":
			functions[index].Description = "Returns the index of the first occurrence of the given `value` within the `input` `STRING`, or -1 if no match is found."
			functions[index].ArgumentDescription = []any{
				map[string]any{"name": "input", "type": "STRING", "description": "The string to be searched.", "isDeprecated": false},
				map[string]any{"name": "value", "type": "STRING", "description": "A value to search for.", "isDeprecated": false},
			}
		case "string.join":
			functions[index].Description = "Concatenates the elements in `input`, inserting `delimiter` between each element, and returns the resulting `STRING`."
			functions[index].ArgumentDescription = []any{
				map[string]any{"name": "input", "type": "LIST<STRING>", "description": "A list of strings to be joined.", "isDeprecated": false},
				map[string]any{"name": "delimiter", "type": "STRING", "description": "The joining delimiter", "isDeprecated": false},
			}
		case "string.regexReplace":
			functions[index].Description = "Returns a `STRING` where all matches of `regex` in the `original` `STRING` are replaced with the `replacement` `STRING`."
			functions[index].ArgumentDescription = []any{
				map[string]any{"name": "original", "type": "STRING", "description": "The string to be modified.", "isDeprecated": false},
				map[string]any{"name": "regex", "type": "STRING", "description": "The regex pattern to replace in the original `STRING`.", "isDeprecated": false},
				map[string]any{"name": "replacement", "type": "STRING", "description": "The value to be inserted in the original string.", "isDeprecated": false},
			}
		case "toFloatList", "toIntegerList":
			typeName := "FLOAT"
			functionName := "toFloatList"
			if functions[index].Name == "toIntegerList" {
				typeName = "INTEGER"
				functionName = "toIntegerList"
			}
			functions[index].Signature = functionName + "(input :: VECTOR | LIST<ANY>) :: LIST<" + typeName + ">"
			functions[index].Description = "Converts a `LIST<ANY> | VECTOR` to a `LIST<" + typeName + ">` values. If any values are not convertible to `" + typeName + "` they will be null in the `LIST<" + typeName + ">` returned."
			functions[index].ArgumentDescription = []any{map[string]any{"name": "input", "type": "VECTOR | LIST<ANY>", "description": "A list of values or vector to be converted into a list of " + strings.ToLower(typeName) + "s.", "isDeprecated": false}}
		case "uuid":
			switch functions[index].Signature {
			case "uuid() :: UUID":
				functions[index].Description = "Returns a randomly generated `UUID`."
			case "uuid(name :: STRING) :: UUID":
				functions[index].Description = "Converts a `STRING` value to a `UUID`."
				functions[index].ArgumentDescription = []any{map[string]any{"name": "name", "type": "STRING", "description": "The `STRING` must be 32 hexadecimal digits displayed in 5 groups, separated by 4 hyphens.", "isDeprecated": false}}
			case "uuid(mostSigBits :: INTEGER, leastSigBits :: INTEGER) :: UUID":
				functions[index].Description = "Converts two `INTEGER` values to a `UUID`."
				functions[index].ArgumentDescription = []any{
					map[string]any{"name": "mostSigBits", "type": "INTEGER", "description": "The most significant bits.", "isDeprecated": false},
					map[string]any{"name": "leastSigBits", "type": "INTEGER", "description": "The least significant bits.", "isDeprecated": false},
				}
			}
		case "uuid.mostSignificantBits", "uuid.leastSignificantBits":
			which := "least"
			if functions[index].Name == "uuid.mostSignificantBits" {
				which = "most"
			}
			functions[index].Description = "Returns the " + which + " significant bits from the given `UUID`."
			functions[index].ArgumentDescription = []any{map[string]any{"name": "uuid", "type": "UUID", "description": "The `UUID` to return the " + which + " significant bits from.", "isDeprecated": false}}
		case "date":
			functions[index].Signature = "date(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY, pattern = DEFAULT_TEMPORAL_ARGUMENT :: STRING) :: DATE"
			functions[index].Description = "Creates a `DATE` instant."
			functions[index].ArgumentDescription = append(functionArgumentMetadata("date"), map[string]any{
				"name": "pattern", "type": "STRING", "description": "A pattern used to parse a date value. If the pattern is not provided the value will be parsed according to default patterns.",
				"isDeprecated": false, "default": "DefaultParameterValue{value=DEFAULT_TEMPORAL_ARGUMENT, type=STRING}",
			})
		case "replace":
			arguments := []any{
				map[string]any{"name": "original", "type": "STRING", "description": "The string to be modified.", "isDeprecated": false},
				map[string]any{"name": "search", "type": "STRING", "description": "The value to replace in the original string.", "isDeprecated": false},
				map[string]any{"name": "replace", "type": "STRING", "description": "The value to be inserted in the original string.", "isDeprecated": false},
				map[string]any{"name": "limit", "type": "INTEGER", "description": "The maximum amount of times the search value should be replaced in the string, starting from the left.", "isDeprecated": false},
			}
			if !strings.Contains(functions[index].Signature, "limit :: INTEGER") {
				arguments = arguments[:3]
			}
			functions[index].ArgumentDescription = arguments
		case "vector":
			functions[index].Category = "Scalar"
			functions[index].Description = "Constructs a `VECTOR` value."
			functions[index].ArgumentDescription = []any{
				map[string]any{"name": "vectorValue", "type": "STRING | LIST<INTEGER | FLOAT>", "description": "The numeric values to create the vector coordinates from.", "isDeprecated": false},
				map[string]any{"name": "dimension", "type": "INTEGER", "description": "The dimension (number of coordinates) of the vector.", "isDeprecated": false},
				map[string]any{"name": "coordinateType", "type": "[INTEGER64, INTEGER32, INTEGER16, INTEGER8, FLOAT64, FLOAT32]", "description": "The type of each coordinate in the vector.", "isDeprecated": false},
			}
		case "vector_dimension_count":
			functions[index].Description = "Returns the dimension of a `VECTOR`."
			functions[index].Signature = "vector_dimension_count(input :: VECTOR) :: INTEGER"
			functions[index].ArgumentDescription = []any{map[string]any{"name": "input", "type": "VECTOR", "description": "The vector to calculate the dimension of.", "isDeprecated": false}}
		case "vector_distance":
			functions[index].Description = "Returns a `FLOAT` representing the distance between the two vector values based on the selected `vectorDistanceMetric` algorithm."
			functions[index].Signature = "vector_distance(vector1 :: VECTOR, vector2 :: VECTOR, coordinateType :: [EUCLIDEAN, EUCLIDEAN_SQUARED, MANHATTAN, COSINE, DOT, HAMMING]) :: FLOAT"
			functions[index].ArgumentDescription = []any{
				map[string]any{"name": "vector1", "type": "VECTOR", "description": "The first vector.", "isDeprecated": false},
				map[string]any{"name": "vector2", "type": "VECTOR", "description": "The second vector.", "isDeprecated": false},
				map[string]any{"name": "vectorDistanceMetric", "type": "[EUCLIDEAN, EUCLIDEAN_SQUARED, MANHATTAN, COSINE, DOT, HAMMING]", "description": "The vector distance algorithm to calculate the distance by.", "isDeprecated": false},
			}
		case "datetime", "localdatetime", "time", "localtime":
			name := functions[index].Name
			typeName := map[string]string{
				"datetime": "ZONED DATETIME", "localdatetime": "LOCAL DATETIME",
				"time": "ZONED TIME", "localtime": "LOCAL TIME",
			}[name]
			functions[index].Description = "Creates a `" + typeName + "` instant."
			functions[index].Signature = name + "(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY, pattern = DEFAULT_TEMPORAL_ARGUMENT :: STRING) :: " + typeName
			componentFields := map[string]string{
				"datetime":      "'year', 'month', 'day', 'hour', 'minute', 'second', 'millisecond', 'microsecond', 'nanosecond', 'timezone', 'epochSeconds', 'epochMillis'",
				"localdatetime": "'year', 'month', 'day', 'hour', 'minute', 'second', 'millisecond', 'microsecond', 'nanosecond'",
				"time":          "'hour', 'minute', 'second', 'millisecond', 'microsecond', 'nanosecond', 'timezone'",
				"localtime":     "'hour, 'minute', 'second', 'millisecond', 'microsecond', 'nanosecond'",
			}[name]
			inputDescription := "Either a string representation of a temporal value, a map containing the single key 'timezone', or a map containing temporal values (" + componentFields + ") as components."
			if name == "localtime" {
				inputDescription = "Either a string representation of a temporal value, a map containing the single key 'timezone', or a map containing temporal values ('hour, 'minute', 'second', 'millisecond', 'microsecond', 'nanosecond' as components."
			}
			functions[index].ArgumentDescription = []any{
				map[string]any{
					"name": "input", "type": "ANY",
					"description":  inputDescription,
					"isDeprecated": false, "default": "DefaultParameterValue{value=DEFAULT_TEMPORAL_ARGUMENT, type=ANY}",
				},
				map[string]any{
					"name": "pattern", "type": "STRING",
					"description":  "A pattern used to parse a " + map[string]string{"datetime": "zoned datetime", "localdatetime": "local datetime", "time": "zoned time", "localtime": "local time"}[name] + " value. If the pattern is not provided the value will be parsed according to default patterns.",
					"isDeprecated": false, "default": "DefaultParameterValue{value=DEFAULT_TEMPORAL_ARGUMENT, type=STRING}",
				},
			}
		case "size":
			functions[index].Description = "Returns the number of items in a `LIST<ANY>`, the number of Unicode characters in a `STRING` or the dimension of a `VECTOR`."
			functions[index].Signature = "size(input :: STRING | VECTOR | LIST<ANY>) :: INTEGER"
			setFunctionArgumentType(functions, index, "STRING | VECTOR | LIST<ANY>", "A value whose length is to be calculated.")
		case "vector.similarity.cosine", "vector.similarity.euclidean":
			functions[index].Signature = functions[index].Name + "(a :: VECTOR | LIST<INTEGER | FLOAT>, b :: VECTOR | LIST<INTEGER | FLOAT>) :: FLOAT"
			functions[index].ArgumentDescription = []any{
				map[string]any{"name": "a", "type": "VECTOR | LIST<INTEGER | FLOAT>", "description": "A vector or list value representing the first vector.", "isDeprecated": false},
				map[string]any{"name": "b", "type": "VECTOR | LIST<INTEGER | FLOAT>", "description": "A vector or list value representing the second vector.", "isDeprecated": false},
			}
		}
	}
	for _, alias := range []struct{ name, canonical string }{
		{"zoned_datetime", "datetime"},
		{"local_datetime", "localdatetime"},
		{"local_time", "localtime"},
		{"zoned_time", "time"},
	} {
		canonical := FunctionInfo{}
		aliasIndex := -1
		for index := range functions {
			if functions[index].Name == alias.canonical {
				canonical = functions[index]
			}
			if functions[index].Name == alias.name {
				aliasIndex = index
			}
		}
		if aliasIndex < 0 || canonical.Name == "" {
			continue
		}
		typeName := map[string]string{
			"zoned_datetime": "ZONED DATETIME", "local_datetime": "LOCAL DATETIME",
			"local_time": "LOCAL TIME", "zoned_time": "ZONED TIME",
		}[alias.name]
		description := "Creates a `" + typeName + "` instant."
		unary := functions[aliasIndex]
		unary.Description = description
		unary.Signature = alias.name + "(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: " + typeName
		unary.ArgumentDescription = cloneFunctionArgumentMetadata(canonical.ArgumentDescription[:1])
		functions[aliasIndex] = unary
		patternOverload := canonical
		patternOverload.Name = alias.name
		patternOverload.Description = description
		patternOverload.Signature = alias.name + canonical.Signature[strings.Index(canonical.Signature, "("):]
		patternOverload.ArgumentDescription = cloneFunctionArgumentMetadata(canonical.ArgumentDescription)
		functions = append(functions, patternOverload)
	}
	return functions
}

func appendStandardDeviationCanonicalAliases(functions []FunctionInfo) []FunctionInfo {
	for _, alias := range []struct {
		legacy, canonical string
	}{
		{legacy: "stdev", canonical: "stDev"},
		{legacy: "stdevp", canonical: "stDevP"},
	} {
		for _, function := range functions {
			if function.Name != alias.legacy {
				continue
			}
			function.Name = alias.canonical
			function.Signature = alias.canonical + "(input :: FLOAT) :: FLOAT"
			functions = append(functions, function)
			break
		}
	}
	return functions
}

func cypher25CatalogOverloads(functions []FunctionInfo) []FunctionInfo {
	result := make([]FunctionInfo, 0, len(functions)+2)
	for _, entry := range functions {
		switch entry.Name {
		case "duration":
			entry.Signature = "duration(input :: ANY, pattern = DEFAULT_TEMPORAL_ARGUMENT :: STRING) :: DURATION"
			entry.ArgumentDescription = []any{
				map[string]any{"name": "input", "type": "ANY", "description": "Either a string representation of a duration value or a map optionally containing the following keys: 'years', 'months', 'weeks', 'days', 'hours', 'minutes', 'seconds', 'milliseconds', 'microseconds', or 'nanoseconds'.", "isDeprecated": false},
				map[string]any{
					"name": "pattern", "type": "STRING", "description": "A pattern used to parse a duration value. If the pattern is not provided the value will be parsed according to default patterns.",
					"isDeprecated": false, "default": "DefaultParameterValue{value=DEFAULT_TEMPORAL_ARGUMENT, type=STRING}",
				},
			}
			result = append(result, entry)
		case "coll.flatten":
			result = append(result, catalogOverloads(entry,
				[]string{
					"coll.flatten(list :: LIST<ANY>) :: LIST<ANY>",
					"coll.flatten(list :: LIST<ANY>, depth :: INTEGER) :: LIST<ANY>",
				},
				[]string{"Returns a list flattened to ....", "Returns a list flattened to the given nesting depth."},
				[][]any{
					{map[string]any{"name": "list", "type": "LIST<ANY>", "description": "A list to flatten.", "isDeprecated": false}},
					{
						map[string]any{"name": "list", "type": "LIST<ANY>", "description": "A nested list to be flattened.", "isDeprecated": false},
						map[string]any{"name": "depth", "type": "INTEGER", "description": "The maximum depth to flatten to.", "isDeprecated": false},
					},
				},
			)...)
		case "replace":
			withLimit := entry
			withLimit.Signature = "replace(original :: STRING, search :: STRING, replace :: STRING, limit :: INTEGER) :: STRING"
			result = append(result, entry, withLimit)
		case "format":
			value := map[string]any{"name": "value", "type": "DATE | LOCAL TIME | ZONED TIME | LOCAL DATETIME | ZONED DATETIME | DURATION", "description": "A temporal value to be formatted.", "isDeprecated": false}
			pattern := map[string]any{"name": "pattern", "type": "STRING", "description": "A pattern used to format the temporal value. If the pattern is not provided the value will be formatted according to ISO 8601.", "isDeprecated": false}
			result = append(result, catalogOverloads(entry,
				[]string{
					"format(value :: DATE | LOCAL TIME | ZONED TIME | LOCAL DATETIME | ZONED DATETIME | DURATION) :: STRING",
					"format(value :: DATE | LOCAL TIME | ZONED TIME | LOCAL DATETIME | ZONED DATETIME | DURATION, pattern :: STRING) :: STRING",
				},
				[]string{
					"Returns the temporal value as an ISO-formatted string or as a string formatted by the provided pattern.",
					"Returns the temporal value as an ISO-formatted string or as a string formatted by the provided pattern.",
				},
				[][]any{{value}, {value, pattern}},
			)...)
		default:
			result = append(result, entry)
		}
	}
	return result
}

func cloneFunctionArgumentMetadata(values []any) []any {
	cloned := make([]any, 0, len(values))
	for _, value := range values {
		metadata, ok := value.(map[string]any)
		if !ok {
			cloned = append(cloned, value)
			continue
		}
		copy := make(map[string]any, len(metadata))
		for key, field := range metadata {
			if key != "default" {
				copy[key] = field
			}
		}
		cloned = append(cloned, copy)
	}
	return cloned
}

func setFunctionArgumentType(functions []FunctionInfo, index int, typ, description string) {
	for argumentIndex, argumentValue := range functions[index].ArgumentDescription {
		argument, ok := argumentValue.(map[string]any)
		if !ok {
			continue
		}
		updated := make(map[string]any, len(argument))
		for key, value := range argument {
			updated[key] = value
		}
		updated["type"] = typ
		updated["description"] = description
		functions[index].ArgumentDescription[argumentIndex] = updated
	}
}

// functionSignatureOverloads expands functions whose catalog documents each
// accepted arity as a separate overload. Keeping these entries distinct makes
// SHOW FUNCTIONS match Neo4j's catalog instead of inventing optional arguments.
func functionSignatureOverloads(entry FunctionInfo) []FunctionInfo {
	var signatures []string
	switch strings.ToLower(entry.Name) {
	case "uuid":
		signatures = []string{
			"uuid() :: UUID",
			"uuid(name :: STRING) :: UUID",
			"uuid(mostSigBits :: INTEGER, leastSigBits :: INTEGER) :: UUID",
		}
		arguments := [][]any{
			{},
			{map[string]any{"name": "name", "type": "STRING", "default": nil, "isDeprecated": false, "description": "Canonical hexadecimal UUID string."}},
			{
				map[string]any{"name": "mostSigBits", "type": "INTEGER", "default": nil, "isDeprecated": false, "description": "Signed most-significant 64 bits."},
				map[string]any{"name": "leastSigBits", "type": "INTEGER", "default": nil, "isDeprecated": false, "description": "Signed least-significant 64 bits."},
			},
		}
		entries := make([]FunctionInfo, len(signatures))
		for index, signature := range signatures {
			copy := entry
			copy.Signature = signature
			copy.ArgumentDescription = arguments[index]
			entries[index] = copy
		}
		return entries
	case "btrim", "ltrim", "rtrim":
		signatures = []string{entry.Name + "(input :: STRING) :: STRING", entry.Name + "(input :: STRING, trimCharacterString :: STRING) :: STRING"}
	case "normalize":
		signatures = []string{"normalize(input :: STRING) :: STRING", "normalize(input :: STRING, normalForm = NFC :: [NFC, NFD, NFKC, NFKD]) :: STRING"}
	case "range":
		signatures = []string{"range(start :: INTEGER, end :: INTEGER) :: LIST<INTEGER>", "range(start :: INTEGER, end :: INTEGER, step :: INTEGER) :: LIST<INTEGER>"}
	case "round":
		signatures = []string{"round(value :: FLOAT) :: FLOAT", "round(value :: FLOAT, precision :: INTEGER | FLOAT) :: FLOAT", "round(value :: FLOAT, precision :: INTEGER | FLOAT, mode :: STRING) :: FLOAT"}
	case "substring":
		signatures = []string{"substring(original :: STRING, start :: INTEGER) :: STRING", "substring(original :: STRING, start :: INTEGER, length :: INTEGER) :: STRING"}
	case "trim":
		signatures = []string{"trim(input :: STRING) :: STRING", "trim([[LEADING | TRAILING | BOTH] [trimCharacterString :: STRING] FROM] input :: STRING) :: STRING"}
	default:
		return []FunctionInfo{entry}
	}

	baseArguments := entry.ArgumentDescription
	entries := make([]FunctionInfo, 0, len(signatures))
	for _, signature := range signatures {
		copy := entry
		copy.Signature = signature
		copy.Description = functionOverloadDescription(entry.Name, signature, copy.Description)
		argumentCount := catalogArgumentCount(signature)
		if strings.EqualFold(entry.Name, "trim") {
			argumentCount = 3
			if strings.Contains(signature, "trim(input :: STRING)") {
				argumentCount = 2
			}
		}
		if argumentCount < len(baseArguments) {
			copy.ArgumentDescription = append([]any(nil), baseArguments[:argumentCount]...)
		} else {
			copy.ArgumentDescription = append([]any(nil), baseArguments...)
		}
		if strings.EqualFold(entry.Name, "trim") && argumentCount == 2 && len(baseArguments) == 3 {
			copy.ArgumentDescription = []any{baseArguments[0], baseArguments[2]}
		}
		copy.ArgumentDescription = cloneCatalogArgumentDescriptions(copy.ArgumentDescription)
		applyFunctionOverloadArgumentDescriptions(entry.Name, signature, copy.ArgumentDescription)
		entries = append(entries, copy)
	}
	return entries
}

func catalogOverloads(entry FunctionInfo, signatures, descriptions []string, arguments [][]any) []FunctionInfo {
	entries := make([]FunctionInfo, len(signatures))
	for index, signature := range signatures {
		copy := entry
		copy.Signature = signature
		if index < len(descriptions) {
			copy.Description = descriptions[index]
		}
		if index < len(arguments) {
			copy.ArgumentDescription = arguments[index]
		}
		entries[index] = copy
	}
	return entries
}

func cloneCatalogArgumentDescriptions(arguments []any) []any {
	cloned := make([]any, len(arguments))
	for index, argument := range arguments {
		if metadata, ok := argument.(map[string]any); ok {
			copy := make(map[string]any, len(metadata))
			for key, value := range metadata {
				copy[key] = value
			}
			cloned[index] = copy
		} else {
			cloned[index] = argument
		}
	}
	return cloned
}

func applyFunctionOverloadArgumentDescriptions(name, signature string, arguments []any) {
	name = strings.ToLower(name)
	count := catalogArgumentCount(signature)
	switch name {
	case "btrim", "ltrim", "rtrim":
		edge := map[string]string{"btrim": "leading and trailing", "ltrim": "leading", "rtrim": "leading and trailing"}[name]
		if count == 1 {
			wording := "A value from which all " + edge + " whitespace will be removed."
			if name == "ltrim" {
				wording = "A value in which all leading whitespace will be removed."
			}
			setCatalogArgumentDescription(arguments, 0, wording)
			return
		}
		wording := "A value from which the " + edge + " trim character will be removed."
		character := "A character to be removed from the start and end of the given string."
		if name == "ltrim" {
			wording = "A value from which the leading trim character will be removed."
			character = "A character to be removed from the start of the given string."
		}
		setCatalogArgumentDescription(arguments, 0, wording)
		setCatalogArgumentDescription(arguments, 1, character)
	case "trim":
		setCatalogArgumentDescription(arguments, 0, "The parts of the string to trim; LEADING, TRAILING, BOTH")
		if len(arguments) == 2 {
			setCatalogArgumentDescription(arguments, 1, "A value from which all leading and trailing whitespace will be removed.")
		} else {
			setCatalogArgumentDescription(arguments, 1, "The characters to be removed from the start and/or end of the given string.")
			setCatalogArgumentDescription(arguments, 2, "A value from which all leading and/or trailing trim characters will be removed.")
		}
	}
}

func setCatalogArgumentDescription(arguments []any, index int, description string) {
	if index >= 0 && index < len(arguments) {
		if metadata, ok := arguments[index].(map[string]any); ok {
			metadata["description"] = description
		}
	}
}

func functionOverloadDescription(name, signature, fallback string) string {
	name = strings.ToLower(name)
	switch name {
	case "round":
		switch catalogArgumentCount(signature) {
		case 1:
			return "Returns the value of a number rounded to the nearest `INTEGER`."
		case 2:
			return "Returns the value of a number rounded to the specified precision using rounding mode HALF_UP."
		case 3:
			return "Returns the value of a number rounded to the specified precision with the specified rounding mode."
		}
	case "range":
		if catalogArgumentCount(signature) == 2 {
			return "Returns a `LIST<INTEGER>` comprising all `INTEGER` values within a specified range."
		}
		return "Returns a `LIST<INTEGER>` comprising all `INTEGER` values within a specified range created with step length."
	case "substring":
		if catalogArgumentCount(signature) == 2 {
			return "Returns a substring of the given `STRING`, beginning with a 0-based index start."
		}
		return "Returns a substring of a given `length` from the given `STRING`, beginning with a 0-based index start."
	case "trim":
		if strings.Contains(signature, "trim(input :: STRING)") {
			return "Returns the given `STRING` with leading and trailing whitespace removed."
		}
		return "Returns the given `STRING` with leading and/or trailing `trimCharacterString` removed."
	case "normalize":
		if catalogArgumentCount(signature) == 1 {
			return "Normalize a `STRING`. The `STRING` will be normalized using the normal form 'NFC'."
		}
		return "Normalize a `STRING`. The `STRING` will be normalized according to the specified normalization form."
	case "btrim", "ltrim", "rtrim":
		edge := map[string]string{"btrim": "leading and trailing", "ltrim": "leading", "rtrim": "trailing"}[name]
		if catalogArgumentCount(signature) == 1 {
			return "Returns the given `STRING` with " + edge + " whitespace removed."
		}
		return "Returns the given `STRING` with " + edge + " `trimCharacterString` characters removed."
	}
	return fallback
}

func catalogArgumentCount(signature string) int {
	start := strings.IndexByte(signature, '(')
	if start < 0 {
		return 0
	}
	parenDepth, bracketDepth, count, hasContent := 1, 0, 0, false
	for i := start + 1; i < len(signature); i++ {
		switch signature[i] {
		case '(':
			parenDepth++
			hasContent = true
		case ')':
			parenDepth--
			if parenDepth == 0 {
				if hasContent {
					count++
				}
				return count
			}
			hasContent = true
		case '[':
			bracketDepth++
			hasContent = true
		case ']':
			bracketDepth--
			hasContent = true
		case ',':
			if parenDepth == 1 && bracketDepth == 0 {
				count++
				hasContent = false
				continue
			}
			hasContent = true
		default:
			if signature[i] != ' ' {
				hasContent = true
			}
		}
	}
	return count
}

func functionCatalogMetadata(name, category string) (description, signature, returnDescription string) {
	description = "Built-in " + category + " function."
	signature, returnDescription = name+"(...) :: ANY", "ANY"
	switch strings.ToLower(name) {
	case "allshortestpaths":
		description = "Returns all shortest paths for a given path pattern with a variable-length relationship."
		signature, returnDescription = "allShortestPaths(pathPattern :: PATH) :: LIST<PATH>", "LIST<PATH>"
	case "shortestpath":
		description = "Returns the shortest path for a given path pattern with a variable-length relationship. If multiple shortest paths exist, one is returned non-deterministically."
		signature, returnDescription = "shortestPath(pathPattern :: PATH) :: PATH", "PATH"
	case "abs":
		description = "Returns the absolute value of an INTEGER or FLOAT."
		signature, returnDescription = "abs(input :: INTEGER | FLOAT) :: INTEGER | FLOAT", "INTEGER | FLOAT"
	case "ceil", "ceiling", "floor":
		description = "Returns the nearest integer-valued numeric value in the requested direction."
		signature, returnDescription = name+"(input :: FLOAT) :: FLOAT", "FLOAT"
	case "acos", "asin", "atan", "cos", "cosh", "cot", "coth", "exp", "haversin", "ln", "log", "log10", "sin", "sinh", "sqrt", "tan", "tanh":
		description = map[string]string{
			"acos": "Returns the arccosine of a FLOAT in radians.", "asin": "Returns the arcsine of a FLOAT in radians.",
			"atan": "Returns the arctangent of a FLOAT in radians.", "cos": "Returns the cosine of a FLOAT.",
			"cosh": "Returns the hyperbolic cosine of a FLOAT.", "cot": "Returns the cotangent of a FLOAT.",
			"coth": "Returns the hyperbolic cotangent of a FLOAT.", "exp": "Returns e raised to the power of the input FLOAT.",
			"haversin": "Returns half the versine of a FLOAT.", "ln": "Returns the natural logarithm of a FLOAT.",
			"log": "Returns the natural logarithm of a FLOAT.", "log10": "Returns the common logarithm of a FLOAT.",
			"sin": "Returns the sine of a FLOAT.", "sinh": "Returns the hyperbolic sine of a FLOAT.",
			"sqrt": "Returns the square root of a FLOAT.", "tan": "Returns the tangent of a FLOAT.",
			"tanh": "Returns the hyperbolic tangent of a FLOAT.",
		}[strings.ToLower(name)]
		signature, returnDescription = name+"(input :: FLOAT) :: FLOAT", "FLOAT"
	case "atan2":
		description = "Returns the arctangent of y/x, accounting for the input quadrant."
		signature, returnDescription = "atan2(y :: FLOAT, x :: FLOAT) :: FLOAT", "FLOAT"
	case "degrees", "radians":
		description = "Converts an angle between radians and degrees."
		signature, returnDescription = name+"(input :: FLOAT) :: FLOAT", "FLOAT"
	case "sign":
		description = "Returns -1, 0, or 1 according to the sign of a numeric value."
		signature, returnDescription = "sign(input :: INTEGER | FLOAT) :: INTEGER", "INTEGER"
	case "isnan":
		description = "Returns true if the input is NaN."
		signature, returnDescription = "isNaN(input :: INTEGER | FLOAT) :: BOOLEAN", "BOOLEAN"
	case "pi", "e", "rand":
		description = "Returns a floating-point constant or random value."
		signature, returnDescription = name+"() :: FLOAT", "FLOAT"
	case "randomuuid":
		description = "Returns a randomly generated UUID string."
		signature, returnDescription = "randomUUID() :: STRING", "STRING"
	case "timestamp":
		description = "Returns the current time in milliseconds since the Unix epoch."
		signature, returnDescription = "timestamp() :: INTEGER", "INTEGER"
	case "file":
		description = "Returns the absolute path or URL of the file currently processed by LOAD CSV."
		signature, returnDescription = "file() :: STRING", "STRING"
	case "linenumber":
		description = "Returns the line number currently processed by LOAD CSV."
		signature, returnDescription = "linenumber() :: INTEGER", "INTEGER"
	case "all", "any", "none", "single":
		description = "Tests whether list elements satisfy a predicate."
		signature, returnDescription = name+"(variable :: VARIABLE IN list :: LIST<ANY> WHERE predicate :: ANY) :: BOOLEAN", "BOOLEAN"
	case "exists":
		description = "Returns true if a match for the pattern exists in the graph."
		signature, returnDescription = "exists(input :: ANY) :: BOOLEAN", "BOOLEAN"
	case "property_exists":
		description = "Returns true when a node or relationship has a non-null value for the specified property."
		signature, returnDescription = "PROPERTY_EXISTS(element :: NODE | RELATIONSHIP, propertyName :: STRING) :: BOOLEAN?", "BOOLEAN?"
	case "coalesce":
		description = "Returns the first non-null expression, or null if every expression is null."
		signature, returnDescription = "coalesce(input :: ANY) :: ANY", "ANY"
	case "toboolean":
		description = "Converts a BOOLEAN, STRING, or INTEGER value to a BOOLEAN."
		signature, returnDescription = "toBoolean(input :: BOOLEAN | STRING | INTEGER) :: BOOLEAN", "BOOLEAN"
	case "tobooleanornull":
		description = "Converts a value to a BOOLEAN, returning null if conversion is not possible."
		signature, returnDescription = "toBooleanOrNull(input :: ANY) :: BOOLEAN", "BOOLEAN"
	case "tofloat":
		description = "Converts a STRING, INTEGER, or FLOAT value to a FLOAT."
		signature, returnDescription = "toFloat(input :: STRING | INTEGER | FLOAT) :: FLOAT", "FLOAT"
	case "tofloatornull":
		description = "Converts a value to a FLOAT, returning null if conversion is not possible."
		signature, returnDescription = "toFloatOrNull(input :: ANY) :: FLOAT", "FLOAT"
	case "tointeger":
		description = "Converts a BOOLEAN, STRING, INTEGER, or FLOAT value to an INTEGER."
		signature, returnDescription = "toInteger(input :: BOOLEAN | STRING | INTEGER | FLOAT) :: INTEGER", "INTEGER"
	case "tointegerornull":
		description = "Converts a value to an INTEGER, returning null if conversion is not possible."
		signature, returnDescription = "toIntegerOrNull(input :: ANY) :: INTEGER", "INTEGER"
	case "tostring":
		description = "Converts a value to a STRING."
		signature, returnDescription = "toString(input :: ANY) :: STRING", "STRING"
	case "tostringornull":
		description = "Converts a value to a STRING, returning null if conversion is not possible."
		signature, returnDescription = "toStringOrNull(input :: ANY) :: STRING", "STRING"
	case "nullif":
		description = "Returns null when its arguments are equal, otherwise the first argument."
		signature, returnDescription = "nullIf(v1 :: ANY, v2 :: ANY) :: ANY", "ANY"
	case "head", "last":
		description = "Returns the first or last element of a list, or null when the list is empty."
		signature, returnDescription = name+"(list :: LIST<ANY>) :: ANY", "ANY"
	case "tail":
		description = "Returns all elements of a list except its first element."
		signature, returnDescription = "tail(input :: LIST<ANY>) :: LIST<ANY>", "LIST<ANY>"
	case "reverse":
		description = "Returns a string or list with its elements in reverse order."
		signature, returnDescription = "reverse(input :: STRING | LIST<ANY>) :: STRING | LIST<ANY>", "STRING | LIST<ANY>"
	case "range":
		description = "Returns a list of integers from start to end using the optional step."
		signature, returnDescription = "range(start :: INTEGER, end :: INTEGER[, step :: INTEGER]) :: LIST<INTEGER>", "LIST<INTEGER>"
	case "id":
		description = "Deprecated. Returns the internal identifier of a node or relationship; use elementId() instead."
		signature, returnDescription = "id(input :: NODE | RELATIONSHIP) :: INTEGER", "INTEGER"
	case "elementid":
		description = "Returns the element identifier of a node or relationship."
		signature, returnDescription = "elementId(input :: NODE | RELATIONSHIP) :: STRING", "STRING"
	case "type":
		description = "Returns the type of a relationship."
		signature, returnDescription = "type(input :: RELATIONSHIP) :: STRING", "STRING"
	case "labels":
		description = "Returns the labels of a node."
		signature, returnDescription = "labels(input :: NODE) :: LIST<STRING>", "LIST<STRING>"
	case "keys":
		description = "Returns the property keys of a node, relationship, or map."
		signature, returnDescription = "keys(input :: NODE | RELATIONSHIP | MAP) :: LIST<STRING>", "LIST<STRING>"
	case "properties":
		description = "Returns the properties of a node or relationship, or the input map."
		signature, returnDescription = "properties(input :: NODE | RELATIONSHIP | MAP) :: MAP", "MAP"
	case "nodes":
		description = "Returns the nodes in a path."
		signature, returnDescription = "nodes(input :: PATH) :: LIST<NODE>", "LIST<NODE>"
	case "relationships":
		description = "Returns the relationships in a path."
		signature, returnDescription = "relationships(input :: PATH) :: LIST<RELATIONSHIP>", "LIST<RELATIONSHIP>"
	case "startnode", "endnode":
		description = "Returns the start or end node of a relationship."
		signature, returnDescription = name+"(input :: RELATIONSHIP) :: NODE", "NODE"
	case "distance":
		description = "Returns the distance between two points in the same coordinate reference system."
		signature, returnDescription = "distance(from :: POINT, to :: POINT) :: FLOAT?", "FLOAT?"
	case "withinbbox":
		description = "Returns true when a point is within the bounding box defined by two points."
		signature, returnDescription = "withinBBox(point :: POINT, lowerLeft :: POINT, upperRight :: POINT) :: BOOLEAN?", "BOOLEAN?"
	case "point":
		description = "Constructs a point from a coordinate map."
		signature, returnDescription = "point(input :: MAP) :: POINT", "POINT"
	case "vector.similarity.cosine", "vector.similarity.euclidean":
		metric := "cosine"
		if strings.HasSuffix(strings.ToLower(name), "euclidean") {
			metric = "Euclidean distance"
		} else {
			metric = "cosine"
		}
		description = "Returns a FLOAT representing the similarity between the argument vectors based on their " + metric + "."
		signature, returnDescription = name+"(a :: LIST<INTEGER | FLOAT>, b :: LIST<INTEGER | FLOAT>) :: FLOAT", "FLOAT"
	case "graph.names":
		description = "Returns the names of the graphs visible to the current query."
		signature, returnDescription = "graph.names() :: LIST<STRING>", "LIST<STRING>"
	case "graph.byname":
		description = "Returns the graph reference of the given name. It is only supported in the USE clause, on composite databases."
		signature, returnDescription = "graph.byName(name :: STRING) :: GRAPH", "GRAPH"
	case "graph.byelementid":
		description = "Returns the graph reference with the given element id. It is only supported in the USE clause, on composite databases."
		signature, returnDescription = "graph.byElementId(elementId :: STRING) :: GRAPH", "GRAPH"
	case "graph.propertiesbyname":
		description = "Returns the properties associated with a visible constituent graph."
		signature, returnDescription = "graph.propertiesByName(name :: STRING) :: MAP?", "MAP?"
	case "abac.native.user_tags":
		description = "Returns the native user's tags in an authentication-rule condition."
		signature, returnDescription = "abac.native.user_tags() :: LIST<STRING>", "LIST<STRING>"
	case "abac.oidc.user_attribute":
		description = "Returns an OIDC claim in an authentication-rule condition."
		signature, returnDescription = "abac.oidc.user_attribute(claimKey :: STRING) :: ANY", "ANY"
	case "stringindexof":
		description = "Returns the zero-based index of a substring, or -1 if it is absent."
		signature, returnDescription = "stringIndexOf(input :: STRING, search :: STRING) :: INTEGER", "INTEGER"
	case "stringjoin":
		description = "Joins a list of strings using the given delimiter."
		signature, returnDescription = "stringJoin(input :: LIST<STRING>, delimiter :: STRING) :: STRING", "STRING"
	case "stringregexreplace":
		description = "Replaces all regular-expression matches in a string."
		signature, returnDescription = "stringRegexReplace(input :: STRING, regex :: STRING, replacement :: STRING) :: STRING", "STRING"
	case "left", "right":
		description = "Returns the requested number of characters from the left or right of a string."
		signature, returnDescription = name+"(original :: STRING, length :: INTEGER) :: STRING", "STRING"
	case "substring":
		description = "Returns a substring using a zero-based start index and optional length."
		signature, returnDescription = "substring(input :: STRING, start :: INTEGER[, length :: INTEGER]) :: STRING", "STRING"
	case "split":
		description = "Splits a string around occurrences of the specified string delimiter or any delimiter in a list."
		signature, returnDescription = "split(original :: STRING, splitDelimiters :: STRING | LIST<STRING>) :: LIST<STRING>", "LIST<STRING>"
	case "btrim", "ltrim", "rtrim":
		description = "Removes whitespace, or the specified trim characters, from the requested string edge."
		argumentName := "input"
		if strings.EqualFold(name, "btrim") {
			argumentName = "original"
		}
		signature, returnDescription = name+"("+argumentName+" :: STRING [, trimCharacterString :: STRING]) :: STRING", "STRING"
	case "trim":
		description = "Removes whitespace or specified trim characters from the leading edge, trailing edge, or both edges of a string."
		signature, returnDescription = "trim([[LEADING | TRAILING | BOTH] [trimCharacterString :: STRING] FROM] input :: STRING) :: STRING", "STRING"
	case "lower", "tolower", "upper", "toupper":
		description = "Returns the input string converted to the requested case."
		signature, returnDescription = name+"(input :: STRING) :: STRING", "STRING"
	case "normalize":
		description = "Normalizes a string using a Unicode normalization form."
		signature, returnDescription = "normalize(input :: STRING, normalForm = NFC :: [NFC, NFD, NFKC, NFKD]) :: STRING", "STRING"
	case "tostringlist":
		description = "Converts each value in a list to its string representation."
		signature, returnDescription = "toStringList(input :: LIST<ANY>) :: LIST<STRING>", "LIST<STRING>"
	case "tointegerlist", "tofloatlist", "tobooleanlist":
		typ := map[string]string{"tointegerlist": "INTEGER", "tofloatlist": "FLOAT", "tobooleanlist": "BOOLEAN", "tostringlist": "STRING"}[strings.ToLower(name)]
		description = "Converts each list item to the requested scalar type."
		signature, returnDescription = name+"(input :: LIST<ANY>) :: LIST<"+typ+">", "LIST<"+typ+">"
	case "char_length":
		description = "Returns the number of Unicode characters in a string."
		signature, returnDescription = "char_length(input :: STRING) :: INTEGER", "INTEGER"
	case "zoneddatetime", "zonedtime", "localdatetime", "localtime", "date", "datetime", "time", "duration":
		typeName := map[string]string{"zoneddatetime": "ZONED DATETIME", "zonedtime": "ZONED TIME", "localdatetime": "LOCAL DATETIME", "localtime": "LOCAL TIME", "date": "DATE", "datetime": "ZONED DATETIME", "time": "ZONED TIME", "duration": "DURATION"}[strings.ToLower(name)]
		description = "Constructs a " + typeName + " value from an optional temporal value or map."
		if strings.EqualFold(name, "date") {
			signature = "date(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: DATE"
		} else if strings.EqualFold(name, "duration") {
			signature = "duration(input :: ANY) :: DURATION"
		} else {
			signature = name + "(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: " + typeName
		}
		returnDescription = typeName
	case "date.transaction", "date.statement", "date.realtime", "date.fromclock":
		description = "Returns the transaction, statement, or realtime date."
		signature, returnDescription = name+"(timezone = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: DATE", "DATE"
	case "datetime.transaction", "datetime.statement", "datetime.realtime", "datetime.fromclock":
		description = "Returns the transaction, statement, or realtime zoned datetime."
		signature, returnDescription = name+"(timezone = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: ZONED DATETIME", "ZONED DATETIME"
	case "localdatetime.transaction", "localdatetime.statement", "localdatetime.realtime", "localdatetime.fromclock":
		description = "Returns the transaction, statement, or realtime local datetime."
		signature, returnDescription = name+"(timezone = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: LOCAL DATETIME", "LOCAL DATETIME"
	case "localtime.transaction", "localtime.statement", "localtime.realtime", "localtime.fromclock":
		description = "Returns the transaction, statement, or realtime local time."
		signature, returnDescription = name+"(timezone = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: LOCAL TIME", "LOCAL TIME"
	case "time.transaction", "time.statement", "time.realtime", "time.fromclock":
		description = "Returns the transaction, statement, or realtime zoned time."
		signature, returnDescription = name+"(timezone = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: ZONED TIME", "ZONED TIME"
	case "duration.transaction", "duration.statement":
		description = "Returns the transaction or statement duration."
		signature, returnDescription = name+"() :: DURATION", "DURATION"
	case "duration.between":
		description = "Returns the duration between two temporal instants."
		signature, returnDescription = "duration.between(from :: ANY, to :: ANY) :: DURATION", "DURATION"
	case "duration.indays", "duration.inmonths", "duration.inseconds":
		description = "Returns the difference between two temporal instants expressed in the requested unit."
		signature, returnDescription = name+"(from :: ANY, to :: ANY) :: DURATION", "DURATION"
	case "datetime.fromepoch":
		description = "Constructs a zoned datetime from Unix epoch seconds and a nanosecond adjustment."
		signature, returnDescription = name+"(seconds :: INTEGER | FLOAT, nanoseconds :: INTEGER | FLOAT) :: ZONED DATETIME", "ZONED DATETIME"
	case "datetime.fromepochmillis":
		description = "Constructs a zoned datetime from Unix epoch milliseconds."
		signature, returnDescription = name+"(milliseconds :: INTEGER | FLOAT) :: ZONED DATETIME", "ZONED DATETIME"
	case "date.truncate", "datetime.truncate", "localdatetime.truncate", "localtime.truncate", "time.truncate":
		description = "Truncates a temporal value to the requested unit."
		typeName := map[string]string{"date.truncate": "DATE", "datetime.truncate": "ZONED DATETIME", "localdatetime.truncate": "LOCAL DATETIME", "localtime.truncate": "LOCAL TIME", "time.truncate": "ZONED TIME"}[strings.ToLower(name)]
		signature, returnDescription = name+"(unit :: STRING, input = DEFAULT_TEMPORAL_ARGUMENT :: ANY, fields = null :: MAP) :: "+typeName, typeName
	case "point.distance":
		description = "Returns the Euclidean or geodesic distance between two points in the same coordinate reference system."
		signature, returnDescription = "point.distance(from :: POINT, to :: POINT) :: FLOAT", "FLOAT"
	case "point.withinbbox":
		description = "Returns true when a point is within the bounding box defined by two points."
		signature, returnDescription = "point.withinBBox(point :: POINT, lowerLeft :: POINT, upperRight :: POINT) :: BOOLEAN", "BOOLEAN"
	case "collect", "collect_list":
		description = "Returns a list containing the values returned by an expression."
		signature, returnDescription = name+"(input :: ANY) :: LIST<ANY>", "LIST<ANY>"
	case "avg":
		description = "Returns the average of a set of INTEGER, FLOAT, or DURATION values."
		signature, returnDescription = "avg(input :: INTEGER | FLOAT | DURATION) :: INTEGER | FLOAT | DURATION", "INTEGER | FLOAT | DURATION"
	case "sum":
		description = "Returns the sum of a set of INTEGER, FLOAT, or DURATION values."
		signature, returnDescription = "sum(input :: INTEGER | FLOAT | DURATION) :: INTEGER | FLOAT | DURATION", "INTEGER | FLOAT | DURATION"
	case "count":
		description = "Returns the number of values or rows."
		signature, returnDescription = "count(input :: ANY) :: INTEGER", "INTEGER"
	case "min", "max":
		description = "Returns the minimum or maximum value in a set of values."
		signature, returnDescription = name+"(input :: ANY) :: ANY", "ANY"
	case "percentilecont":
		description = "Returns a percentile using linear interpolation."
		signature, returnDescription = "percentileCont(input :: FLOAT, percentile :: FLOAT) :: FLOAT", "FLOAT"
	case "percentile_cont":
		description = "Returns a percentile using linear interpolation; an alias of percentileCont()."
		signature, returnDescription = "percentile_cont(input :: FLOAT, percentile :: FLOAT) :: FLOAT", "FLOAT"
	case "percentiledisc":
		description = "Returns a discrete percentile."
		signature, returnDescription = "percentileDisc(input :: INTEGER | FLOAT, percentile :: FLOAT) :: INTEGER | FLOAT", "INTEGER | FLOAT"
	case "percentile_disc":
		description = "Returns a discrete percentile as an INTEGER or FLOAT; an alias of percentileDisc()."
		signature, returnDescription = "percentile_disc(input :: INTEGER | FLOAT, percentile :: FLOAT) :: INTEGER | FLOAT", "INTEGER | FLOAT"
	case "cardinality":
		description = "Returns the number of entries in a map or list, or elements in a path."
		signature, returnDescription = "cardinality(input :: MAP | LIST<ANY> | PATH) :: INTEGER", "INTEGER"
	case "db.namefromelementid":
		description = "Resolves the database name for an element id visible in the current graph scope."
		signature, returnDescription = "db.nameFromElementId(elementId :: STRING) :: STRING", "STRING"
	case "duration_between":
		description = "Computes the duration between two temporal instants in logical units; an alias of duration.between()."
		signature, returnDescription = "duration_between(from :: ANY, to :: ANY) :: DURATION", "DURATION"
	case "replace":
		description = "Replaces occurrences of a substring."
		signature, returnDescription = "replace(original :: STRING, search :: STRING, replace :: STRING) :: STRING", "STRING"
	case "string.indexof":
		description = "Returns the zero-based Unicode index of the first occurrence of a value, or -1 if it is absent."
		signature, returnDescription = "string.indexOf(input :: STRING, value :: STRING) :: INTEGER", "INTEGER"
	case "string.join":
		description = "Concatenates a list of strings, inserting the delimiter between elements."
		signature, returnDescription = "string.join(input :: LIST<STRING>, delimiter :: STRING) :: STRING", "STRING"
	case "string.regexreplace":
		description = "Replaces all regular-expression matches in a string with the replacement string."
		signature, returnDescription = "string.regexReplace(original :: STRING, regex :: STRING, replacement :: STRING) :: STRING", "STRING"
	case "zoned_datetime":
		description = "Creates a ZONED DATETIME instant; an alias of datetime()."
		signature, returnDescription = "zoned_datetime(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: ZONED DATETIME", "ZONED DATETIME"
	case "local_date_time":
		description = "Creates a LOCAL DATETIME instant; an alias of localdatetime()."
		signature, returnDescription = "local_date_time(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: LOCAL DATETIME", "LOCAL DATETIME"
	case "local_datetime":
		description = "Creates a LOCAL DATETIME instant; an alias of localdatetime()."
		signature, returnDescription = "local_datetime(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: LOCAL DATETIME", "LOCAL DATETIME"
	case "local_time":
		description = "Creates a LOCAL TIME instant; an alias of localtime()."
		signature, returnDescription = "local_time(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: LOCAL TIME", "LOCAL TIME"
	case "zoned_time":
		description = "Creates a ZONED TIME instant; an alias of time()."
		signature, returnDescription = "zoned_time(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: ZONED TIME", "ZONED TIME"
	case "size":
		description = "Returns the number of items in a list or Unicode characters in a string."
		signature, returnDescription = "size(input :: STRING | LIST<ANY>) :: INTEGER", "INTEGER"
	case "isempty":
		description = "Returns whether a string, list, or map is empty; returns null for a null input."
		signature, returnDescription = "isEmpty(input :: STRING | MAP | LIST<ANY>) :: BOOLEAN", "BOOLEAN"
	case "length":
		description = "Returns the number of relationships in a path."
		signature, returnDescription = "length(input :: PATH) :: INTEGER", "INTEGER"
	case "valuetype":
		description = "Returns a string representation of the most precise value type of the input."
		signature, returnDescription = "valueType(input :: ANY) :: STRING", "STRING"
	case "allreduce":
		description = "Evaluates `expression` against each element of `LIST<ANY>`, with the result stored in `accumulator`. Returns true if `predicate` holds for each iteration of `accumulator`."
		signature, returnDescription = "allReduce(accumulator :: VARIABLE = initial :: ANY, variable :: VARIABLE IN list :: LIST<ANY> | reducer :: ANY, predicate :: BOOLEAN) :: BOOLEAN", "BOOLEAN"
	case "reduce":
		description = "Runs an expression against individual elements of a LIST<ANY>, storing the result of the expression in an accumulator."
		signature, returnDescription = "reduce(accumulator :: VARIABLE = initial :: ANY, variable :: VARIABLE IN list :: LIST<ANY> | expression :: ANY) :: ANY", "ANY"
	case "character_length":
		description = "Returns the number of Unicode characters in a string."
		signature, returnDescription = "character_length(input :: STRING) :: INTEGER", "INTEGER"
	case "path_length":
		description = "Returns the number of relationships in a path."
		signature, returnDescription = "path_length(input :: PATH) :: INTEGER", "INTEGER"
	case "round":
		description = "Rounds a number, optionally using a decimal precision and rounding mode."
		signature, returnDescription = "round(value :: FLOAT, precision = 0 :: INTEGER | FLOAT, mode = HALF_UP :: STRING) :: FLOAT", "FLOAT"
	case "format":
		description = "Formats a temporal value or duration as an ISO string or with a temporal pattern."
		signature, returnDescription = "format(value :: DATE | LOCAL TIME | ZONED TIME | LOCAL DATETIME | ZONED DATETIME | DURATION[, pattern :: STRING]) :: STRING", "STRING"
	case "stdev_samp":
		description = "Returns the sample standard deviation; an alias of stDev()."
		signature, returnDescription = "stdev_samp(input :: FLOAT) :: FLOAT", "FLOAT"
	case "stdev_pop":
		description = "Returns the population standard deviation; an alias of stDevP()."
		signature, returnDescription = "stdev_pop(input :: FLOAT) :: FLOAT", "FLOAT"
	case "stdev", "stddev":
		description = "Returns the sample standard deviation."
		signature, returnDescription = name+"(input :: FLOAT) :: FLOAT", "FLOAT"
	case "stdevp", "stddevp":
		description = "Returns the population standard deviation."
		signature, returnDescription = name+"(input :: FLOAT) :: FLOAT", "FLOAT"
	case "vector_dimension_count":
		description = "Returns the number of coordinates in a vector."
		signature, returnDescription = "vector_dimension_count(vector :: VECTOR) :: INTEGER", "INTEGER"
	case "vector":
		description = "Constructs a vector from numeric coordinates and a coordinate type."
		signature, returnDescription = "vector(vectorValue :: STRING | LIST<INTEGER | FLOAT>, dimension :: INTEGER, coordinateType :: [INTEGER64, INTEGER32, INTEGER16, INTEGER8, FLOAT64, FLOAT32]) :: VECTOR", "VECTOR"
	case "vector_distance":
		description = "Returns the distance between vectors using the selected metric."
		signature, returnDescription = "vector_distance(vector1 :: VECTOR, vector2 :: VECTOR, metric :: [EUCLIDEAN, EUCLIDEAN_SQUARED, MANHATTAN, COSINE, DOT, HAMMING]) :: FLOAT", "FLOAT"
	case "vector_norm":
		description = "Returns the distance between a vector and the origin using the selected metric."
		signature, returnDescription = "vector_norm(vector :: VECTOR, metric :: [EUCLIDEAN, MANHATTAN]) :: FLOAT", "FLOAT"
	case "coll.distinct":
		description = "Returns the input list with duplicate values removed, preserving first-occurrence order."
		signature, returnDescription = "coll.distinct(list :: LIST<ANY>) :: LIST<ANY>", "LIST<ANY>"
	case "coll.flatten":
		description = "Returns a list flattened to the given nesting depth."
		signature, returnDescription = "coll.flatten(list :: LIST<ANY>, depth = 1 :: INTEGER) :: LIST<ANY>", "LIST<ANY>"
	case "coll.indexof":
		description = "Returns the first matching index, or -1 if the value is not present."
		signature, returnDescription = "coll.indexOf(list :: LIST<ANY>, value :: ANY) :: INTEGER", "INTEGER"
	case "coll.hasallof":
		description = "Returns true if every element of `subset` is in `list`, false if any is missing, and null if the result cannot be determined."
		signature, returnDescription = "coll.hasAllOf(list :: LIST<ANY>, subset :: LIST<ANY>) :: BOOLEAN", "BOOLEAN"
	case "coll.hasanyof":
		description = "Returns true if any element of `list1` is also in `list2`, false if none are, and null if the result cannot be determined."
		signature, returnDescription = "coll.hasAnyOf(list1 :: LIST<ANY>, list2 :: LIST<ANY>) :: BOOLEAN", "BOOLEAN"
	case "coll.hasnoneof":
		description = "Returns true if no element of `list1` is in `list2`, false if any is, and null if the result cannot be determined."
		signature, returnDescription = "coll.hasNoneOf(list1 :: LIST<ANY>, list2 :: LIST<ANY>) :: BOOLEAN", "BOOLEAN"
	case "coll.zip":
		description = "Returns the given lists zipped together."
		signature, returnDescription = "coll.zip(list1 :: LIST<ANY>, list2 :: LIST<ANY> ...) :: LIST<ANY>", "LIST<ANY>"
	case "coll.insert":
		description = "Returns a list with a value inserted at the given index."
		signature, returnDescription = "coll.insert(list :: LIST<ANY>, index :: INTEGER, value :: ANY) :: LIST<ANY>", "LIST<ANY>"
	case "coll.max", "coll.min":
		description = "Returns the greatest or least value in the input list."
		signature, returnDescription = name+"(list :: LIST<ANY>) :: ANY", "ANY"
	case "coll.remove":
		description = "Returns a list with the value at the given index removed."
		signature, returnDescription = "coll.remove(list :: LIST<ANY>, index :: INTEGER) :: LIST<ANY>", "LIST<ANY>"
	case "coll.sort":
		description = "Returns the input list sorted using Cypher value ordering."
		signature, returnDescription = "coll.sort(list :: LIST<ANY>) :: LIST<ANY>", "LIST<ANY>"
	case "uuid":
		description = "Constructs a UUID from random data, a canonical hexadecimal string, or two signed 64-bit integers."
		signature, returnDescription = "uuid() :: UUID | uuid(name :: STRING) :: UUID | uuid(mostSigBits :: INTEGER, leastSigBits :: INTEGER) :: UUID", "UUID"
	case "uuid.mostsignificantbits", "uuid.leastsignificantbits":
		which := "least"
		if strings.Contains(strings.ToLower(name), "most") {
			which = "most"
		}
		description = "Returns the " + which + " significant signed 64-bit integer from a UUID."
		signature, returnDescription = name+"(uuid :: UUID) :: INTEGER", "INTEGER"
	}
	if documented, ok := neo4j526FunctionDescription(name); ok {
		description = documented
	}
	return description, signature, returnDescription
}

func functionArgumentMetadata(name string) []any {
	type argument struct {
		name, typ, description string
		defaultValue           any
	}
	var arguments []argument
	switch strings.ToLower(name) {
	case "allshortestpaths", "shortestpath":
		arguments = []argument{{name: "pathPattern", typ: "PATH", description: "A path pattern containing a variable-length relationship."}}
	case "abs", "sign", "isnan":
		typ := "INTEGER | FLOAT"
		description := "Numeric value to inspect."
		if strings.EqualFold(name, "isnan") {
			typ, description = "INTEGER | FLOAT", "Value tested for NaN."
		}
		arguments = []argument{{name: "input", typ: typ, description: description}}
	case "ceil", "ceiling", "floor", "acos", "asin", "atan", "cos", "cosh", "cot", "coth", "exp", "haversin", "ln", "log", "log10", "sin", "sinh", "sqrt", "tan", "tanh", "degrees", "radians":
		arguments = []argument{{name: "input", typ: "FLOAT", description: "Numeric value passed to the function."}}
	case "atan2":
		arguments = []argument{{name: "y", typ: "FLOAT", description: "Vertical coordinate."}, {name: "x", typ: "FLOAT", description: "Horizontal coordinate."}}
	case "all", "any", "none", "single":
		arguments = []argument{{name: "variable", typ: "ANY", description: "Variable bound to each list element."}, {name: "list", typ: "LIST<ANY>", description: "List whose elements are tested."}}
	case "allreduce":
		arguments = []argument{
			{name: "accumulator = initial", typ: "ANY", description: "The variable holding the result of reducer for each iteration, set to the value initial."},
			{name: "variable IN list | reducer", typ: "ANY", description: "The iteration over a list that binds each list element to var and evaluates reducer to update the accumulator."},
			{name: "predicate", typ: "BOOLEAN", description: "The predicate applied to the accumulator value for each element in the list."},
		}
	case "exists":
		arguments = []argument{{name: "input", typ: "ANY", description: "Pattern or value whose existence is tested."}}
	case "coalesce":
		arguments = []argument{{name: "input", typ: "ANY", description: "Expression whose non-null value is returned."}}
	case "nullif":
		arguments = []argument{{name: "v1", typ: "ANY", description: "Value returned unless equal to v2."}, {name: "v2", typ: "ANY", description: "Value compared with v1."}}
	case "head", "last", "tail":
		argName := "list"
		if strings.EqualFold(name, "tail") {
			argName = "input"
		}
		arguments = []argument{{name: argName, typ: "LIST<ANY>", description: "List to inspect."}}
	case "reverse":
		arguments = []argument{{name: "input", typ: "STRING | LIST<ANY>", description: "String or list to reverse."}}
	case "range":
		arguments = []argument{{name: "start", typ: "INTEGER", description: "First integer in the generated range."}, {name: "end", typ: "INTEGER", description: "Inclusive end integer."}, {name: "step", typ: "INTEGER", description: "Increment between values."}}
	case "id", "elementid":
		arguments = []argument{{name: "input", typ: "NODE | RELATIONSHIP", description: "Node or relationship whose identifier is returned."}}
	case "type":
		arguments = []argument{{name: "input", typ: "RELATIONSHIP", description: "Relationship whose type is returned."}}
	case "labels":
		arguments = []argument{{name: "input", typ: "NODE", description: "Node whose labels are returned."}}
	case "keys":
		arguments = []argument{{name: "input", typ: "NODE | RELATIONSHIP | MAP", description: "Value whose property keys are returned."}}
	case "properties":
		arguments = []argument{{name: "input", typ: "NODE | RELATIONSHIP | MAP", description: "Value whose properties are returned."}}
	case "nodes":
		arguments = []argument{{name: "input", typ: "PATH", description: "Path whose nodes are returned."}}
	case "relationships":
		arguments = []argument{{name: "input", typ: "PATH", description: "Path whose relationships are returned."}}
	case "startnode", "endnode":
		arguments = []argument{{name: "input", typ: "RELATIONSHIP", description: "Relationship endpoint to return."}}
	case "distance", "point.distance":
		arguments = []argument{{name: "from", typ: "POINT", description: "Starting point."}, {name: "to", typ: "POINT", description: "Destination point."}}
	case "withinbbox", "point.withinbbox":
		arguments = []argument{{name: "point", typ: "POINT", description: "Point to test."}, {name: "lowerLeft", typ: "POINT", description: "Lower-left bounding point."}, {name: "upperRight", typ: "POINT", description: "Upper-right bounding point."}}
	case "point":
		arguments = []argument{{name: "input", typ: "MAP", description: "Coordinate map used to construct a point."}}
	case "vector.similarity.cosine", "vector.similarity.euclidean":
		arguments = []argument{{name: "a", typ: "LIST<INTEGER | FLOAT>", description: "First numeric vector."}, {name: "b", typ: "LIST<INTEGER | FLOAT>", description: "Second numeric vector."}}
	case "graph.names":
		arguments = []argument{}
	case "graph.propertiesbyname":
		arguments = []argument{{name: "name", typ: "STRING", description: "The name of the graph whose properties are returned."}}
	case "abac.oidc.user_attribute":
		arguments = []argument{{name: "claimKey", typ: "STRING", description: "Name of the OIDC claim returned inside an authentication-rule condition."}}
	case "graph.byname":
		arguments = []argument{{name: "name", typ: "STRING", description: "The name of the graph to be resolved."}}
	case "graph.byelementid":
		arguments = []argument{{name: "elementId", typ: "STRING", description: "An element id of a node or relationship."}}
	case "reduce":
		arguments = []argument{
			{name: "accumulator", typ: "ANY", description: "A variable that holds the result as the list is iterated."},
			{name: "variable", typ: "LIST<ANY>", description: "A variable that can be used within the reducing expression."},
		}
	case "left", "right":
		arguments = []argument{{name: "original", typ: "STRING", description: "Input string."}, {name: "length", typ: "INTEGER", description: "Number of characters to return."}}
	case "substring":
		arguments = []argument{{name: "original", typ: "STRING", description: "Input string."}, {name: "start", typ: "INTEGER", description: "Zero-based starting position."}, {name: "length", typ: "INTEGER", description: "Maximum number of characters to return."}}
	case "split":
		arguments = []argument{{name: "original", typ: "STRING", description: "String to split."}, {name: "splitDelimiters", typ: "STRING | LIST<STRING>", description: "String delimiter or list of delimiters."}}
	case "btrim", "ltrim", "rtrim":
		arguments = []argument{
			{name: "input", typ: "STRING", description: "Input string to trim."},
			{name: "trimCharacterString", typ: "STRING", description: "Optional characters to remove from the requested string edge."},
		}
	case "trim":
		arguments = []argument{
			{name: "trimSpecification", typ: "[LEADING, TRAILING, BOTH]", description: "Optional string edge or edges to trim."},
			{name: "trimCharacterString", typ: "STRING", description: "Optional characters to remove from the selected edges."},
			{name: "input", typ: "STRING", description: "Input string to trim."},
		}
	case "lower", "tolower", "upper", "toupper", "char_length", "character_length":
		arguments = []argument{{name: "input", typ: "STRING", description: "String to process."}}
	case "length":
		arguments = []argument{{name: "input", typ: "PATH", description: "Path whose length is returned."}}
	case "normalize":
		arguments = []argument{{name: "input", typ: "STRING", description: "String to normalize."}, {name: "normalForm", typ: "[NFC, NFD, NFKC, NFKD]", description: "Unicode normalization form."}}
	case "toboolean":
		arguments = []argument{{name: "input", typ: "BOOLEAN | STRING | INTEGER", description: "Value to convert."}}
	case "tofloat":
		arguments = []argument{{name: "input", typ: "STRING | INTEGER | FLOAT", description: "Value to convert."}}
	case "tointeger":
		arguments = []argument{{name: "input", typ: "BOOLEAN | STRING | INTEGER | FLOAT", description: "Value to convert."}}
	case "tostring", "tostringornull", "tointegerornull", "tofloatornull", "tobooleanornull":
		arguments = []argument{{name: "input", typ: "ANY", description: "Value to convert."}}
	case "tointegerlist", "tofloatlist", "tobooleanlist":
		arguments = []argument{{name: "input", typ: "LIST<ANY>", description: "Values to convert."}}
	case "pi", "e", "rand", "randomuuid", "timestamp":
		arguments = []argument{}
	case "date", "datetime", "zoneddatetime", "localdatetime", "time", "zonedtime", "localtime":
		arguments = []argument{{name: "input", typ: "ANY", description: "Temporal value, string, or component map.", defaultValue: "DefaultParameterValue{value=DEFAULT_TEMPORAL_ARGUMENT, type=ANY}"}}
	case "duration":
		arguments = []argument{{name: "input", typ: "ANY", description: "Duration string or component map."}}
	case "date.transaction", "date.statement", "date.realtime", "datetime.transaction", "datetime.statement", "datetime.realtime", "localdatetime.transaction", "localdatetime.statement", "localdatetime.realtime", "localtime.transaction", "localtime.statement", "localtime.realtime", "time.transaction", "time.statement", "time.realtime":
		arguments = []argument{{name: "timezone", typ: "ANY", description: "A string value representing a time zone.", defaultValue: "DefaultParameterValue{value=DEFAULT_TEMPORAL_ARGUMENT, type=ANY}"}}
	case "date.truncate", "datetime.truncate", "localdatetime.truncate", "localtime.truncate", "time.truncate":
		arguments = []argument{
			{name: "unit", typ: "STRING", description: "Temporal unit to truncate to."},
			{name: "input", typ: "ANY", description: "Temporal value to truncate.", defaultValue: "DefaultParameterValue{value=DEFAULT_TEMPORAL_ARGUMENT, type=ANY}"},
			{name: "fields", typ: "MAP", description: "Optional components to preserve.", defaultValue: "DefaultParameterValue{value=null, type=MAP}"},
		}
	case "datetime.fromepoch":
		arguments = []argument{{name: "seconds", typ: "INTEGER | FLOAT", description: "Seconds from the Unix epoch."}, {name: "nanoseconds", typ: "INTEGER | FLOAT", description: "Nanosecond adjustment from the Unix epoch."}}
	case "datetime.fromepochmillis":
		arguments = []argument{{name: "milliseconds", typ: "INTEGER | FLOAT", description: "Milliseconds from the Unix epoch."}}
	case "avg", "sum":
		arguments = []argument{{name: "input", typ: "INTEGER | FLOAT | DURATION", description: "Numeric or duration value to aggregate."}}
	case "count":
		arguments = []argument{{name: "input", typ: "ANY", description: "Value whose non-null occurrences are counted."}}
	case "min", "max":
		arguments = []argument{{name: "input", typ: "ANY", description: "Value to compare within the aggregation group."}}
	case "collect", "collectlist", "collect_list":
		arguments = []argument{{name: "input", typ: "ANY", description: "Value appended to the collected list."}}
	case "stddev", "stddevp", "stdev", "stdevp", "stdev_samp", "stdev_pop":
		arguments = []argument{{name: "input", typ: "FLOAT", description: "Numeric value whose standard deviation is calculated."}}
	case "valuetype":
		arguments = []argument{{name: "input", typ: "ANY", description: "Value whose precise Cypher type is returned."}}
	case "property_exists":
		arguments = []argument{
			{name: "element", typ: "NODE | RELATIONSHIP", description: "Node or relationship whose property is checked."},
			{name: "propertyName", typ: "STRING", description: "Property identifier written without quotes."},
		}
	case "db.namefromelementid":
		arguments = []argument{{name: "elementId", typ: "STRING", description: "Element id whose visible database name is returned."}}
	case "tostringlist":
		arguments = []argument{{name: "input", typ: "LIST<ANY>", description: "Values to convert to strings."}}
	case "cardinality":
		arguments = []argument{{name: "input", typ: "MAP | LIST<ANY> | PATH", description: "Map, list, or path to count."}}
	case "percentilecont", "percentile_cont":
		arguments = []argument{
			{name: "input", typ: "FLOAT", description: "Numeric value to aggregate."},
			{name: "percentile", typ: "FLOAT", description: "Requested percentile between 0.0 and 1.0."},
		}
	case "percentiledisc", "percentile_disc":
		arguments = []argument{
			{name: "input", typ: "INTEGER | FLOAT", description: "Numeric value to aggregate."},
			{name: "percentile", typ: "FLOAT", description: "Requested percentile between 0.0 and 1.0."},
		}
	case "size":
		arguments = []argument{{name: "input", typ: "STRING | LIST<ANY>", description: "String or list whose size is returned."}}
	case "isempty":
		arguments = []argument{{name: "input", typ: "STRING | MAP | LIST<ANY>", description: "String, map, or list to test for emptiness."}}
	case "round":
		arguments = []argument{
			{name: "value", typ: "FLOAT", description: "Numeric value to round."},
			{name: "precision", typ: "INTEGER | FLOAT", description: "Decimal places to retain; negative values round to the left of the decimal point."},
			{name: "mode", typ: "STRING", description: "Rounding mode: UP, DOWN, CEILING, FLOOR, HALF_UP, HALF_DOWN, or HALF_EVEN."},
		}
	case "format":
		arguments = []argument{
			{name: "value", typ: "DATE | LOCAL TIME | ZONED TIME | LOCAL DATETIME | ZONED DATETIME | DURATION", description: "Temporal instant or duration to format."},
			{name: "pattern", typ: "STRING", description: "Optional Java DateTimeFormatter-style pattern."},
		}
	case "uuid":
		arguments = []argument{{name: "name", typ: "STRING", description: "Canonical hexadecimal UUID; alternatively, provide both signed 64-bit UUID halves."}}
	case "uuid.mostsignificantbits", "uuid.leastsignificantbits":
		arguments = []argument{{name: "uuid", typ: "UUID", description: "UUID whose significant 64-bit half is returned."}}
	case "duration.between", "duration.indays", "duration.inmonths", "duration.inseconds", "duration_between":
		arguments = []argument{
			{name: "from", typ: "ANY", description: "Inclusive start temporal instant."},
			{name: "to", typ: "ANY", description: "Exclusive end temporal instant."},
		}
	case "replace":
		arguments = []argument{
			{name: "original", typ: "STRING", description: "String to modify."},
			{name: "search", typ: "STRING", description: "Substring to replace."},
			{name: "replace", typ: "STRING", description: "Replacement substring."},
		}
	case "string.indexof":
		arguments = []argument{
			{name: "input", typ: "STRING", description: "String to search."},
			{name: "value", typ: "STRING", description: "Value to find."},
		}
	case "string.join":
		arguments = []argument{
			{name: "input", typ: "LIST<STRING>", description: "Strings to concatenate."},
			{name: "delimiter", typ: "STRING", description: "String inserted between list elements."},
		}
	case "string.regexreplace":
		arguments = []argument{
			{name: "original", typ: "STRING", description: "String to modify."},
			{name: "regex", typ: "STRING", description: "Regular expression to match."},
			{name: "replacement", typ: "STRING", description: "Replacement for each match."},
		}
	case "zoned_datetime", "local_datetime", "local_date_time", "local_time", "zoned_time":
		arguments = []argument{{name: "input", typ: "ANY", description: "Temporal value, string, or map containing temporal components.", defaultValue: "DEFAULT_TEMPORAL_ARGUMENT"}}
	case "coll.distinct":
		arguments = []argument{{name: "list", typ: "LIST<ANY>", description: "List whose duplicate values are removed."}}
	case "coll.flatten":
		arguments = []argument{
			{name: "list", typ: "LIST<ANY>", description: "List to flatten."},
			{name: "depth", typ: "INTEGER", description: "Maximum nesting depth to flatten.", defaultValue: int64(1)},
		}
	case "coll.indexof":
		arguments = []argument{
			{name: "list", typ: "LIST<ANY>", description: "List to search."},
			{name: "value", typ: "ANY", description: "Value to find."},
		}
	case "coll.hasallof":
		arguments = []argument{
			{name: "list", typ: "LIST<ANY>", description: "The list to search for the elements of `subset`."},
			{name: "subset", typ: "LIST<ANY>", description: "The elements that must all be present in `list`."},
		}
	case "coll.hasanyof":
		arguments = []argument{
			{name: "list1", typ: "LIST<ANY>", description: "The list to search for any element of `list2`."},
			{name: "list2", typ: "LIST<ANY>", description: "The elements to search for in `list1`."},
		}
	case "coll.hasnoneof":
		arguments = []argument{
			{name: "list1", typ: "LIST<ANY>", description: "The list to search for any element of `list2`."},
			{name: "list2", typ: "LIST<ANY>", description: "The elements to look for in `list1`."},
		}
	case "coll.zip":
		arguments = []argument{
			{name: "list1", typ: "LIST<ANY>", description: "A list to be zipped."},
			{name: "list2", typ: "LIST<ANY>", description: "A list to be zipped."},
		}
	case "coll.insert":
		arguments = []argument{
			{name: "list", typ: "LIST<ANY>", description: "List receiving the inserted value."},
			{name: "index", typ: "INTEGER", description: "Zero-based insertion index."},
			{name: "value", typ: "ANY", description: "Value to insert."},
		}
	case "coll.max", "coll.min", "coll.sort":
		arguments = []argument{{name: "list", typ: "LIST<ANY>", description: "List to inspect or sort."}}
	case "coll.remove":
		arguments = []argument{
			{name: "list", typ: "LIST<ANY>", description: "List from which a value is removed."},
			{name: "index", typ: "INTEGER", description: "Zero-based index of the value to remove."},
		}
	default:
		return []any{}
	}
	result := make([]any, 0, len(arguments))
	for index, item := range arguments {
		description := item.description
		if documented, ok := neo4j526ArgumentDescription(name, index); ok {
			description = documented
		}
		metadata := map[string]any{
			"name": item.name, "type": item.typ,
			"isDeprecated": false, "description": description,
		}
		if item.defaultValue != nil {
			metadata["default"] = item.defaultValue
		}
		result = append(result, metadata)
	}
	return result
}

func addFunctionName(names map[string]bool, name string) {
	name = strings.ToLower(name)
	switch name {
	case "db.namefromelementid":
		name = "db.nameFromElementId"
	case "graph.propertiesbyname":
		name = "graph.propertiesByName"
	case "graph.byname":
		name = "graph.byName"
	case "graph.byelementid":
		name = "graph.byElementId"
	case "celldistinct", "celldistinctalias":
		return // private compatibility aliases of coll.distinct
	case "collflatten":
		name = "coll.flatten"
	case "collindexof":
		name = "coll.indexOf"
	case "coll.indexof":
		name = "coll.indexOf"
	case "coll.hasallof":
		name = "coll.hasAllOf"
	case "coll.hasanyof":
		name = "coll.hasAnyOf"
	case "coll.hasnoneof":
		name = "coll.hasNoneOf"
	case "collinsert":
		name = "coll.insert"
	case "collmax":
		name = "coll.max"
	case "collmin":
		name = "coll.min"
	case "collremove":
		name = "coll.remove"
	case "collsort":
		name = "coll.sort"
	case "durationbetween":
		name = "duration.between"
	case "string.indexof":
		name = "string.indexOf"
	case "string.regexreplace":
		name = "string.regexReplace"
	case "allreduce":
		name = "allReduce"
	case "allshortestpaths":
		name = "allShortestPaths"
	case "shortestpath":
		name = "shortestPath"
	case "elementid":
		name = "elementId"
	case "endnode":
		name = "endNode"
	case "startnode":
		name = "startNode"
	case "isempty":
		name = "isEmpty"
	case "isnan":
		name = "isNaN"
	case "nullif":
		name = "nullIf"
	case "randomuuid":
		name = "randomUUID"
	case "toboolean":
		name = "toBoolean"
	case "tobooleanornull":
		name = "toBooleanOrNull"
	case "tofloat":
		name = "toFloat"
	case "tofloatornull":
		name = "toFloatOrNull"
	case "tointeger":
		name = "toInteger"
	case "tointegerornull":
		name = "toIntegerOrNull"
	case "tolower":
		name = "toLower"
	case "toupper":
		name = "toUpper"
	case "tostring":
		name = "toString"
	case "tostringornull":
		name = "toStringOrNull"
	case "tobooleanlist":
		name = "toBooleanList"
	case "tofloatlist":
		name = "toFloatList"
	case "tointegerlist":
		name = "toIntegerList"
	case "valuetype":
		name = "valueType"
	case "tostringlist":
		name = "toStringList"
	case "collectlist":
		name = "collect_list"
	case "percentilecont":
		name = "percentileCont"
	case "percentiledisc":
		name = "percentileDisc"
	case "duration.inseconds":
		name = "duration.inSeconds"
	case "duration.indays":
		name = "duration.inDays"
	case "point.withinbbox":
		name = "point.withinBBox"
	case "duration.inmonths":
		name = "duration.inMonths"
	case "datetime.fromepoch":
		name = "datetime.fromepoch"
	case "datetime.fromepochmillis":
		name = "datetime.fromepochmillis"
	case "uuid.mostsignificantbits":
		name = "uuid.mostSignificantBits"
	case "uuid.leastsignificantbits":
		name = "uuid.leastSignificantBits"
	}
	names[name] = true
}

func functionCategory(name string, aggregating bool) string {
	if aggregating {
		return "Aggregating"
	}
	lower := strings.ToLower(name)
	switch {
	case strings.HasPrefix(lower, "db."):
		return "Database"
	case strings.HasPrefix(lower, "graph."):
		return "Graph"
	case strings.HasPrefix(lower, "coll."):
		return "List"
	case strings.HasPrefix(lower, "abac."):
		return "Security"
	case lower == "keys" || lower == "labels" || lower == "nodes" || lower == "range" || lower == "reduce" || lower == "relationships" || lower == "tail" || strings.HasSuffix(lower, "list"):
		return "List"
	case lower == "time", strings.HasPrefix(lower, "date"), strings.HasPrefix(lower, "datetime"), strings.HasPrefix(lower, "localdate"), strings.HasPrefix(lower, "local_date"), strings.HasPrefix(lower, "localtime"), strings.HasPrefix(lower, "local_time"), strings.HasPrefix(lower, "time."), strings.HasPrefix(lower, "zonedtime"), strings.HasPrefix(lower, "zoned_time"), strings.HasPrefix(lower, "zoned_datetime"), strings.HasPrefix(lower, "duration"):
		return "Temporal"
	case lower == "log" || lower == "log10" || lower == "ln" || lower == "exp" || lower == "sqrt" || lower == "e":
		return "Logarithmic"
	case lower == "uuid" || strings.HasPrefix(lower, "uuid."):
		return "UUID"
	case lower == "abs" || lower == "ceil" || lower == "ceiling" || lower == "floor" || lower == "isnan" || lower == "rand" || lower == "round" || lower == "sign":
		return "Numeric"
	case lower == "acos" || lower == "asin" || lower == "atan" || lower == "atan2" || lower == "cos" || lower == "cot" || lower == "degrees" || lower == "haversin" || lower == "pi" || lower == "radians" || lower == "sin" || lower == "tan":
		return "Trigonometric"
	case lower == "point" || strings.HasPrefix(lower, "point.") || lower == "distance" || lower == "withinbbox":
		return "Spatial"
	case lower == "vector" || strings.HasPrefix(lower, "vector_") || strings.HasPrefix(lower, "vector."):
		return "Vector"
	case lower == "shortestpath":
		return "Path"
	case lower == "allshortestpaths":
		return "List"
	case lower == "allreduce" || lower == "all" || lower == "any" || lower == "exists" || lower == "none" || lower == "single" || lower == "isempty":
		return "Predicate"
	case strings.HasPrefix(lower, "string"), strings.Contains(lower, "trim"), lower == "replace", lower == "split", lower == "substring", lower == "normalize", lower == "upper", lower == "lower", lower == "toupper", lower == "tolower", lower == "tostring", lower == "tostringornull", lower == "left", lower == "right", lower == "reverse":
		return "String"
	case lower == "char_length" || lower == "character_length" || lower == "coalesce" || lower == "elementid" || lower == "endnode" || lower == "file" || lower == "head" || lower == "id" || lower == "last" || lower == "length" || lower == "linenumber" || lower == "nullif" || lower == "properties" || lower == "randomuuid" || lower == "size" || lower == "startnode" || lower == "timestamp" || strings.HasPrefix(lower, "to") || lower == "type" || lower == "valuetype":
		return "Scalar"
	case lower == "reduce":
		return "List"
	default:
		return "Scalar"
	}
}
