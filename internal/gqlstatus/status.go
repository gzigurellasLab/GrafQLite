// Package gqlstatus describes errors with the status objects of GQL, as Neo4j
// sends them next to its own error codes.
package gqlstatus

import (
	"errors"
	"fmt"
)

// Status is the status of an error. Cause tells more about it.
type Status struct {
	Code    string
	Message string
	Cause   *Status
	// Position is where in the query the error is, if that is known.
	Position map[string]any
	// Received is set if another server described the error.
	Received *Received
}

// Received is how another server described an error.
type Received struct{ Description, Classification string }

type condition struct{ name, detail, message string }

const (
	data       = "data exception"
	syntax     = "syntax error or access rule violation"
	processing = "general processing exception"
	procedure  = "procedure exception"
	function   = "function exception"
	dependent  = "dependent object error"
	invalidTx  = "invalid transaction state"
)

var conditions = map[string]condition{
	"G1001": {dependent, "edges still exist", ""},
	"25N01": {invalidTx, "invalid combination of statement types", "Failed to execute the query '%s' due to conflicting statement types (read query, write query, schema modification, or administration command). To execute queries in the same transaction, they must be either of the same type, or be a combination of schema modifications and read commands."},
	"25N13": {invalidTx, "cannot access entity after removal", "A %s was accessed after being deleted in this transaction. Verify the transaction statements."},
	"25N14": {invalidTx, "transaction termination client error", "The transaction has been terminated. Retry your operation in a new transaction, and you should see a successful result. Reason: %s"},
	"25N17": {invalidTx, "implicit transaction required", "The attempted operation requires an implicit transaction."},
	"22000": {data, "", ""},
	"22003": {data, "numeric value out of range", "The numeric value %v is outside the required range."},
	"22004": {data, "null value not allowed", ""},
	"22G0Z": {data, "malformed path", ""},
	"22NDA": {data, "malformed path elements not connected", "The elements at positions %d and %d are not connected."},
	"22007": {data, "invalid date, time, or datetime format", ""},
	"22012": {data, "division by zero", ""},
	"22G03": {data, "invalid value type", ""},
	"22G05": {data, "invalid date, time, or datetime function field name", ""},
	"22G08": {data, "invalid duration function field value", ""},
	"22G0I": {data, "invalid duration field", "`%s` is not a valid duration field."},
	"22015": {data, "interval field overflow", ""},
	"22N28": {data, "overflow error", "The result of the operation '%s' has caused an overflow."},
	"22G06": {data, "invalid date, time, or datetime function field value", ""},
	"22N01": {data, "invalid type", "Expected the value %v to be of type %s, but was of type %s."},
	"22N02": {data, "specified negative numeric value", "Expected '%s' to be a positive number but found %v instead."},
	"22N03": {data, "specified numeric value out of range", "Expected '%s' to be of type %s and in the range %v to %v but found %v."},
	"22ND3": {data, "wrong property for vector search with filters", "The property `%s` is not an additional property for vector search with filters on the vector index `%s`."},
	"22N04": {data, "invalid input value", "Invalid input '%s' for %s. Expected %s."},
	"22N05": {data, "input failed validation", "Invalid input '%v' for %s."},
	"22N06": {data, "required input missing", "Invalid input. '%s' needs to be specified."},
	"22N07": {data, "invalid pre-parser option key", "Invalid pre-parser option(s): %s."},
	"22N08": {data, "invalid pre-parser combination", "Invalid pre-parser option, cannot combine '%s: %s' with '%s: %s'."},
	"22N09": {data, "conflicting pre-parser combination", "Invalid pre-parser option, cannot specify multiple conflicting values for '%s'."},
	"22N10": {data, "invalid pre-parser option value", "Invalid pre-parser option, specified '%s' is not valid for option '%s'. Valid options are: %s."},
	"22N11": {data, "invalid argument", "Invalid argument: cannot process '%s'."},
	"22N12": {data, "invalid date, time, or datetime format", "Invalid argument: cannot process '%s'."},
	"22N13": {data, "invalid time zone", "Specified time zones must include a date component."},
	"22N14": {data, "invalid temporal value combination", "Cannot select both %s and %s."},
	"22N15": {data, "invalid temporal component", "Cannot read the specified '%s' component from %s."},
	"22N19": {data, "invalid spatial value", "A POINT must contain either 'x' and 'y', or 'latitude' and 'longitude'."},
	"22N20": {data, "invalid spatial value dimensions", "Cannot create POINT with %dD coordinate reference system (CRS) and %d coordinates. Use the equivalent %dD coordinate reference system instead."},
	"22N21": {data, "unsupported coordinate reference system", "Unsupported coordinate reference system (CRS): %s."},
	"22N22": {data, "invalid spatial value combination", "Cannot specify both coordinate reference system (CRS) and spatial reference identifier (SRID)."},
	"22N23": {data, "invalid latitude value", "Cannot create WGS84 POINT with invalid coordinate: %s. The valid range for the latitude coordinate is [-90, 90]."},
	"22N24": {data, "invalid coordinate arguments", "Cannot construct a point from %s."},
	"22N58": {data, "invalid spatial component", "Cannot read the specified '%s' component from %s."},
	"22N25": {data, "invalid temporal arguments", "Cannot construct a %s from %s."},
	"22N30": {data, "missing temporal unit", "At least one temporal unit must be specified."},
	"22N35": {data, "invalid date format", "Cannot parse '%s' as a DATE. Calendar dates need to be specified using the format 'YYYY-MM', while ordinal dates need to be specified using the format 'YYYY-DDD'."},
	"22N36": {data, "invalid temporal format", "Cannot parse '%s' as a %s."},
	"22N40": {data, "non-assignable temporal component", "Cannot assign '%s' of a %s."},
	"22N31": {data, "invalid properties in merge pattern", "The %s property `%s` in '%s' is invalid. 'MERGE' cannot be used with a graph element property value that is null."},
	"22N39": {data, "unsupported property value type", "Value %s cannot be stored in properties."},
	"22N27": {data, "invalid entity type", "Invalid input '%s' for %s. Expected to be %s."},
	"22N37": {data, "invalid coercion", "Cannot coerce %s to %s."},
	"22N34": {data, "invalid use of non-deterministic function", "Cannot use non-deterministic function inside an aggregate function."},
	"22N26": {data, "unsupported rounding mode", "%s"},
	"22N38": {data, "invalid function argument", "Invalid argument to the function %s()."},
	"22N64": {data, "constraint does not exist", "The constraint '%s' does not exist."},
	"22N65": {data, "equivalent constraint already exists", "An equivalent constraint already exists: '%s'"},
	"22N66": {data, "conflicting constraint already exists", "A conflicting constraint already exists: '%s'"},
	"22N67": {data, "duplicated constraint name", "A constraint with the same name already exists: `%s`"},
	"22N69": {data, "index does not exist", "The index '%s' does not exist."},
	"22N68": {data, "dependent constraint managed individually", "Dependent constraints cannot be managed individually and must be managed together with its graph type."},
	"22N70": {data, "equivalent index already exists", "An equivalent index already exists: '%s'"},
	"22N71": {data, "duplicated index name", "An index with the same name already exists: `%s`"},
	"22N73": {data, "constraint conflicts with existing index", "Constraint conflicts with already existing index '%s'."},
	"22N74": {data, "index conflicts with existing constraint", "Index conflicts with already existing index owned by constraint `%s`."},
	"22N75": {data, "constraint contains duplicated tokens", "The constraint specified by '%s' includes a label, relationship type, or property key with name '%s' more than once."},
	"22N76": {data, "index contains duplicated tokens", "The index specified by '%s' includes a label, relationship type, or property key with name '%s' more than once."},
	"22N77": {data, "property presence verification failed", "%s"},
	"22N78": {data, "property type verification failed", "%s"},
	"22N79": {data, "property uniqueness constraint violated", "Property uniqueness constraint violated: %s."},
	"22N80": {data, "index entry conflict", "Index entry conflict: %s."},
	"22N81": {data, "expression type unsupported here", "Invalid input: %s is not supported in %s."},
	"22NB1": {data, "type mismatch", "Type mismatch: expected to be %s but was '%s'."},
	"22N92": {data, "missing RETURN", "This query requires a RETURN clause."},
	"22N93": {data, "missing YIELD", "A required YIELD clause is missing."},
	"22N43": {data, "unable to load external resource", "Could not load external resource from %s."},
	"22NAC": {data, "characters after quote in CSV field", "%s"},
	"22NAD": {data, "missing end quote in CSV field", "%s"},
	"22NB3": {data, "token presence verification failed", "%s (%d) with %s '%s' must have the %s '%s'."},
	"22NB4": {data, "endpoint label presence verification failed", "Relationship (%d) with type '%s' requires its %s node (%d) to have the label '%s'."},
	"22NB9": {data, "invalid inner list type", "Lists cannot have %s as an inner type in this context."},
	"22NBA": {data, "omitting mandatory field for property type constraints for vectors", "Property type constraints for vectors need to define both coordinate type and dimension."},
	"22NBC": {data, "index belongs to constraint", "Index belongs to constraint '%s'."},
	"22NBE": {data, "invalid vector dimensions", "Invalid vector dimensions. The number of vector dimensions must be between 1 and %v, but is %v."},
	"22NBG": {data, "invalid vector coordinates", "Invalid vector coordinates. The vector coordinates must be finite, but are %s."},
	"22NC1": {data, "graph type element contains duplicated tokens", "The graph type element includes a property key with name `%s` more than once."},
	"22NC2": {data, "node element type has no effect", "The node element type `%s` must contain one or more implied labels, or at least one property type."},
	"22NC3": {data, "relationship element type has no effect", "The relationship element type `%s` must define a source, destination, or at least one property type."},
	"22NC4": {data, "a label cannot be both identifying and implied", "The label(s) %s are defined as both identifying and implied."},
	"22NC5": {data, "graph type element not found", "The %s element type referenced by '%s' does not exist."},
	"22NC6": {data, "independent constraint and node element type have the same label", "The independent constraint '%s' is using the same label `%s` as a node element type."},
	"22NC7": {data, "independent constraint and relationship element type have the same relationship type", "The independent constraint '%s' is using the same relationship type `%s` as a relationship element type."},
	"22NC8": {data, "graph type contains duplicated tokens", "The graph type includes a label, a relationship type, or an alias with the name '%s' more than once."},
	"22NC9": {data, "invalid element type constraints in graph type", "A %s element type property %s constraint cannot be specified inline of a %s element type."},
	"22NCA": {data, "node element type already exists", "A node element type identified by the label `%s` already exists in the graph type."},
	"22NCB": {data, "relationship element type already exists", "A relationship element type identified by the relationship type `%s` already exists in the graph type."},
	"22NCC": {data, "node element type specified incorrectly", "The node element type %s identified by the label `%s` is different to the one specified in the query %s."},
	"22NCD": {data, "relationship element type specified incorrectly", "The relationship element type %s identified by the relationship type `%s` is different to the one specified in the query %s."},
	"22NCE": {data, "node element type in use", "The node element type identified by the label `%s` is referenced in the graph type element '%s' and cannot be dropped."},
	"22NCF": {data, "graph type constraint not supported", "Graph type constraint definitions are not supported in the `ALTER GRAPH TYPE %s` operation."},
	"22NCG": {data, "wrong index type", "Expected the index `%s` to be a %s index but was a %s index."},
	"42001": {syntax, "invalid syntax", ""},
	"42I27": {syntax, "invalid use of DISTINCT with non-aggregate function", "`DISTINCT` cannot be used with the %s() function."},
	"42I28": {syntax, "invalid use of importing WITH", "Importing WITH can consist only of direct references to outside variables. '%s' is not allowed."},
	"42I37": {syntax, "invalid use of RETURN *", "'RETURN *' is not allowed when there are no variables in scope."},
	"42I43": {syntax, "invalid use of YIELD *", "'YIELD *' can only be used with a standalone procedure call."},
	"42I53": {syntax, "unsupported coordinate type", "Unknown coordinate type: '%s'."},
	"42N08": {syntax, "no such procedure", "The procedure %s() was not found. Verify that the spelling is correct."},
	"42I18": {syntax, "reference to non-grouping sub-expression", "The expression contains a non-grouping sub-expression %s. In an aggregating context only grouping sub-expressions and constants are allowed."},
	"42I24": {syntax, "invalid use of aggregate function", "Aggregate expression '%s' is not allowed in this context."},
	"42N23": {syntax, "invalid reference to aggregate expressions", "The aggregating function must be included in the %s clause for use in 'ORDER BY ...'."},
	"42N25": {syntax, "missing YIELD", "Procedure call inside a query does not support naming results implicitly. Use YIELD instead. Available output columns are: %s."},
	"42N36": {syntax, "procedure call without parentheses", "Procedure call is missing parentheses."},
	"42N50": {syntax, "procedure return column not defined", "The procedure return column '%s' is not defined for this procedure. Available output columns are: %s. Verify that the spelling is correct."},
	"42I68": {syntax, "mismatched pattern", "Pattern, `'%s'`, does not match input, `'%s'`. Verify that the pattern is valid for constructing `%s`."},
	"42I01": {syntax, "invalid FOREACH", "Invalid use of %s inside 'FOREACH'."},
	"42I38": {syntax, "invalid position of clause", "'%s...' can only be used at the end of a query or subquery."},
	"42N24": {syntax, "missing WITH", "A WITH clause is required between '%s' and '%s'."},
	"42N64": {syntax, "at least one node or relationship required", "A quantified or parenthesized path pattern must have at least one node or relationship pattern."},
	"42N70": {syntax, "function without required WHERE clause", "The function %s() requires a WHERE clause."},
	"42I17": {syntax, "invalid quantifier", "A quantifier must not have a lower bound greater than the upper bound."},
	"42N71": {syntax, "incomplete query", "A query must conclude with a RETURN clause, a FINISH clause, an update clause, a unit subquery call, or a procedure call without a YIELD clause."},
	"42N72": {syntax, "graph function only supported on composite databases", "Calling graph functions is only supported on composite databases. Use the name directly or connect to a composite database with the desired constituents."},
	"42N75": {syntax, "invalid use of graph function", "A call to the graph function %s() is only allowed as the top-level argument of a USE clause."},
	"42N73": {syntax, "invalid placement of USE clause", "The USE clause must be the first clause of a query or an operand to '... UNION ...' . In a CALL sub-query, it can also be the second clause if the first clause is an importing WITH."},
	"42I04": {syntax, "invalid expression", "'%s' cannot be used in a %s clause."},
	"42I14": {syntax, "invalid number of relationship types", "Exactly one relationship type must be specified for `%s`."},
	"42I26": {syntax, "invalid DELETE", "'DELETE ...' does not support removing labels from a node. Use 'REMOVE ...' instead."},
	"42I29": {syntax, "invalid use of IS", "The IS keyword cannot be used together with multiple labels in '%s'. Rewrite the expression as '%s'."},
	"42I30": {syntax, "invalid use of label expressions", "Label expressions cannot be used in 'a %s clause'."},
	"42I32": {syntax, "invalid use of node and relationship pattern predicate", "Node and relationship pattern predicates cannot be used in %s. They can only be used in a `MATCH` clause or inside a pattern comprehension."},
	"42I35": {syntax, "invalid use of relationship type expression", "Relationship type expressions can only be used in 'MATCH ...'."},
	"42I40": {syntax, "invalid use of UNION and UNION ALL", "UNION and UNION ALL cannot be combined."},
	"42I41": {syntax, "invalid use of variable length relationship", "Variable length relationships cannot be used in %s."},
	"42N60": {syntax, "unsupported combination of match mode and path mode", "REPEATABLE ELEMENTS with %s path mode is not supported."},
	"42I45": {syntax, "invalid use of multiple path patterns", "%s"},
	"42I20": {syntax, "invalid symbol in expression", "Label expressions and relationship type expressions cannot contain '|:'. To express a label disjunction use '|' instead."},
	"42N20": {syntax, "empty list range operator", "The list range operator '[ ]' cannot be empty."},
	"42I63": {syntax, "wrong subclause order", "`ORDER BY`, `SKIP` and `LIMIT` can only be used in this order in `%s`."},
	"42N3C": {syntax, "invalid use of CALL { ... }", "Not possible to enclose NEXT in 'CALL { ... }'. Use 'CALL () { ... }' instead."},
	"42I15": {syntax, "invalid number of statements", "Expected exactly one statement per query but got: %d."},
	"42I54": {syntax, "invalid use of `INSERT`", "`%s` not allowed in `INSERT`. Use `CREATE` or '%s'."},
	"42I55": {syntax, "invalid use of dynamic label or type", "Dynamic %s using `$any()` are not allowed in `%s`."},
	"42I56": {syntax, "invalid relationship direction", "Only directed relationships are supported in `%s`."},
	"42N29": {syntax, "unbound variables in pattern expression", "Pattern expressions are not allowed to introduce new variables: `%s`."},
	"42I08": {syntax, "invalid lower bound", "The lower bound of the variable length relationship used in the %s() function must be 0 or 1."},
	"42I23": {syntax, "invalid quantified path pattern in shortest path", "The %s() function cannot contain a quantified path pattern."},
	"42I39": {syntax, "invalid use of shortest path function", "Mixing the %s() function with path selectors, explicit match modes or explicit path modes is not allowed."},
	"42N37": {syntax, "invalid use of relationship pattern predicates in variable length relationships", "Relationship pattern predicates cannot be use in variable length relationships."},
	"42N34": {syntax, "path bound in quantified path pattern", "Path cannot be bound in a quantified path pattern."},
	"42N42": {syntax, "unsupported sub-path binding", "Sub-path assignment is not supported."},
	"42N45": {syntax, "unexpected end of input", "Unexpected end of input, expected 'CYPHER', 'EXPLAIN', 'PROFILE' or a query."},
	"42N40": {syntax, "single relationship pattern required", "The %s() function must contain one relationship pattern."},
	"42N56": {syntax, "unsupported use of properties", "Properties are not supported in the %s() function."},
	"42N63": {syntax, "inconsistent nullability in union", "All inner types in a Closed Dynamic Union must be nullable, or be appended with 'NOT NULL'."},
	"42N65": {syntax, "node variable not bound", "The %s() function requires bound node variables when it is not part of a 'MATCH ...'."},
	"42N66": {syntax, "relationship variable already bound", "Bound relationships are not allowed in calls to the %s() function."},
	"42N76": {syntax, "unfulfillable hints", "The hint(s) %s cannot be fulfilled."},
	"42N77": {syntax, "missing hint predicate", "The hint %s cannot be fulfilled. The query does not contain a compatible predicate for %s on `%s`."},
	"42N78": {syntax, "variable already bound", "Node `%s` has already been bound and cannot be modified by the %s clause."},
	"42N07": {syntax, "variable shadowing", "The variable `%s` is shadowing a variable with the same name from the outer scope and needs to be renamed."},
	"42N59": {syntax, "variable already defined", "Variable `%s` already declared."},
	"42I79": {syntax, "invalid reference in aggregate expression", "Aggregation in subclause expression is not allowed to reference variables declared in the same clause: `%s`."},
	"42I57": {syntax, "invalid query ending", "%s Expression cannot contain a query ending with FINISH."},
	"42N22": {syntax, "single return column required", "A COLLECT subquery must end with a single return column."},
	"42N57": {syntax, "invalid use of data-modifications in expressions", "'%s' cannot contain any updating clauses."},
	"42N39": {syntax, "incompatible return column names", "All %s must have the same return column names. Use `AS` to ensure columns have the same name."},
	"22N90": {data, "property type unsupported in constraint", "%s is not supported in property type constraints."},
	"42N14": {syntax, "invalid use of command", "%s cannot be used together with '%s'."},
	"42N16": {syntax, "unsupported index or constraint", "Only single %s are supported."},
	"42N82": {syntax, "cannot drop database with aliases", "The database identified by `%s` has one or more aliases. Drop the aliases `%s` before dropping the database."},
	"42N87": {syntax, "database or alias with similar name exists", "The database or alias name `%s` conflicts with the name `%s` of an existing database or alias."},
	"42N11": {syntax, "graph reference already exists", "A graph reference with the name `%s` already exists."},
	"42N09": {syntax, "no such user", "A user with the name `%s` was not found. Verify that the spelling is correct."},
	"42N10": {syntax, "no such role", "A role with the name `%s` was not found. Verify that the spelling is correct."},
	"42N13": {syntax, "role already exists", "A role with the name `%s` already exists."},
	"42NAD": {syntax, "no such auth rule", "An auth rule with the name `%s` was not found. Verify that the spelling is correct."},
	"42N12": {syntax, "user already exists", "A user with the name `%s` already exists."},
	"42N96": {syntax, "invalid user configuration", "User has no auth provider. Add at least one auth provider for the user or consider suspending them."},
	"42N98": {syntax, "cannot modify own user", "Cannot modify the user record of the current user."},
	"42N99": {syntax, "cannot delete own user", "Cannot delete the user record of the current user."},
	"42NFF": {syntax, "permission/access denied", "Access denied, see the security logs for details."},
	"42N51": {syntax, "invalid parameter", "Invalid parameter $`%s`."},
	"08N03": {"connection exception", "failed to write to graph", "Failed to write to graph `%s`. Check the defined access mode in both driver and database."},
	"42N02": {syntax, "writing in read access mode", "Writing in read access mode not allowed."},
	"08N07": {"connection exception", "not the leader", "This member is not the leader."},
	"08N09": {"connection exception", "database unavailable", "The database `%s` is currently unavailable. Check the database status. Retry your request at a later time."},
	"42NAM": {syntax, "unsupported temporal function form in auth rule condition", "'%s' cannot be used in auth rule conditions as it retrieves the current time. Only transaction start time is available at the time of auth rule evaluation. Use '%s' instead."},
	"42NAE": {syntax, "auth rule already exists", "An auth rule with the name `%s` already exists."},
	"42N00": {syntax, "graph reference not found", "A graph reference with the name `%s` was not found. Verify that the spelling is correct."},
	"42N79": {syntax, "invalid `USE` clause", "The `USE` clause is not required for administration commands. Retry the query without the `USE` clause, and it will be routed automatically."},
	"42NA5": {syntax, "accessing multiple graphs only supported on composite databases", "Accessing multiple graphs in the same query is only supported on composite databases. Connect to a composite database with the desired constituents."},
	"42N17": {syntax, "unsupported request", "'%s' is not allowed on the system database."},
	"42NA6": {syntax, "invalid alias target", "Aliases are not allowed to target composite databases."},
	"42NA7": {syntax, "referenced database not found", "No database is corresponding to `graph.byElementId(%s)`. Verify that the elementId is correct."},
	"42NA9": {syntax, "system database rules", "The system database supports a restricted set of Cypher clauses. The supported clauses include procedure calls (if the procedure is allowed), a subset of show and terminate commands, and combinations of the two. 'YIELD' and 'RETURN' are also permitted when combined with procedure calls, show, or terminate commands."},
	"42N3A": {syntax, "incompatible conditional query", "All conditional queries need to either return rows or update the graph."},
	"42N3B": {syntax, "incompatible number of return columns", "All conditional queries must return the same number of columns."},
	"42N84": {syntax, "TERMINATE TRANSACTION misses YIELD clause", "WHERE clause without YIELD clause. Use '%s ... YIELD ... WHERE ...'."},
	"42N44": {syntax, "inaccessible variable", "It is not possible to access the variable `%s` declared before the %s clause when using %s."},
	"42N21": {syntax, "unaliased return item", "Expression in %s must be aliased (use AS)."},
	"42N28": {syntax, "patterns or variables not statically inferrable", "Only statically inferrable patterns and variables are allowed in '%s'."},
	"42N92": {syntax, "cannot combine old and new auth provider syntax", "Cannot combine old and new auth syntax for the same auth provider."},
	"42N94": {syntax, "incomplete ALTER USER command", "'ALTER USER' requires at least one clause."},
	"42N97": {syntax, "missing mandatory auth clause", "Clause %s is mandatory for auth provider `%s`."},
	"22N82": {data, "input contains invalid characters", "Input '%s' contains invalid characters for %s. Special characters may require that the input is quoted using backticks."},
	"22N85": {data, "string too short", "Expected the string to be at least %d characters long."},
	"22N89": {data, "new password cannot be the same as the old password", "Expected the new password to be different from the old password."},
	"22ND1": {data, "operation not allowed for roles that are granted to an `AUTH RULE`", "Invalid input: '%s' is not allowed for roles that are granted to an `AUTH RULE`."},
	"22ND2": {data, "operation not allowed for roles with `DENY` privileges", "Invalid input: '%s' is not allowed for roles with `DENY` privileges."},
	"22NB6": {data, "input empty", "Invalid input. %s is not allowed to be an empty string."},
	"42N18": {syntax, "read-only database", "The database is in read-only mode."},
	"42N19": {syntax, "duplicate clause", "Duplicate `%s` clause."},
	"42I16": {syntax, "invalid point", "Map with keys %s is not a valid POINT. Use either Cartesian or geographic coordinates."},
	"42I11": {syntax, "invalid name", "A %s name cannot be empty or contain any null-bytes: '%s'."},
	"42I42": {syntax, "invalid use of YIELD", "Cannot use YIELD on a call to a void procedure."},
	"42I25": {syntax, "invalid use of CALL IN TRANSACTIONS", "'CALL { ... } IN TRANSACTIONS' is not supported after a write clause."},
	"42I36": {syntax, "invalid use of REPORT STATUS", "'REPORT STATUS' can only be used when specifying 'ON ERROR CONTINUE' or 'ON ERROR BREAK'."},
	"42N47": {syntax, "invalid use of UNION and CALL IN TRANSACTIONS", "'CALL { ... } IN TRANSACTIONS' is not supported in '... UNION ...'."},
	"42N58": {syntax, "unsupported use of nesting", "Nested 'CALL { ... } IN TRANSACTIONS is not supported."},
	"42N7A": {syntax, "disjoint by requires concurrent transactions", "'DISJOINT BY' can only be used in 'CALL { ... } IN CONCURRENT TRANSACTIONS'."},
	"42N81": {syntax, "missing request parameter", "Expected %s, but got %s."},
	"42N7C": {syntax, "subquery in disjoint by expression", "'DISJOINT BY' expressions must not contain subquery expressions."},
	"42N31": {syntax, "specified number out of range", "Expected '%s' to be %s in the range %v to %v but found %v."},
	"42I69": {syntax, "invalid search variable reference", "`%s` must reference a variable from the same MATCH statement."},
	"42I70": {syntax, "search clause with multiple bound variables", "In order to have a search clause, a MATCH statement can only have one bound variable."},
	"42I71": {syntax, "search clause with invalid predicates", "In order to have a search clause, a MATCH statement can only have predicates on the bound node or relationship."},
	"42I72": {syntax, "search clause with too complex pattern", "In order to have a search clause, a MATCH statement can only have a single node or relationship pattern and no selectors."},
	"42I73": {syntax, "invalid predicate for vector search with filters", "The vector search filter predicate '%s' must consist of one or more property predicates joined by AND, and the combined property predicates for each property must specify either an exact value (e.g. x.prop = 1), a half-bounded range (e.g. x.prop >= 1), or a bounded range (e.g. x.prop > 1 AND x.prop < 100). Note that this is not an exhaustive list of valid predicates, see documentation for all rules."},
	"42I75": {syntax, "self-referencing in search", "The expression '%s' in the search clause may not depend on the search clause binding variable `%s`."},
	"42N32": {syntax, "invalid use of parameter map", "Parameter maps cannot be used in '%s' patterns. Use a literal map instead."},
	"42I33": {syntax, "invalid use of NOT NULL", "Closed Dynamic Union types cannot be appended with 'NOT NULL', specify 'NOT NULL' on inner types instead."},
	"42I34": {syntax, "invalid use of pattern expression", "A pattern expression can only be used to test the existence of a pattern. Use a pattern comprehension instead."},
	"42I52": {syntax, "no longer valid syntax", "%s"},
	"42N41": {syntax, "missing |-expression", "The reduce function requires a '| expression' after the accumulator."},
	"42N38": {syntax, "duplicate return item name", "Return items must have unique names."},
	"42N49": {syntax, "unsupported normal form", "Unknown Normal Form: '%s'."},
	"42N48": {syntax, "no such function", "The function %s() was not found. Verify that the spelling is correct."},
	"42N62": {syntax, "variable not defined", "Variable `%s` not defined."},
	"42I51": {syntax, "invalid call signature", "The procedure or function %s() must have the signature: %s."},
	"42I13": {syntax, "invalid number of procedure or function arguments", "The procedure or function call does not provide the required number of arguments; expected %d but got %d. The procedure or function %s() has the signature: %s."},
	"42I19": {syntax, "invalid string literal", "Failed to parse string literal. The query must contain an even number of non-escaped quotes."},
	"42I62": {syntax, "unsupported distance metric", "Unknown distance metric: '%s'."},
	"42I05": {syntax, "invalid FIELDTERMINATOR", "The FIELDTERMINATOR specified for LOAD CSV can only be one character wide."},
	"42I06": {syntax, "invalid input", "Invalid input '%s', expected: %s."},
	"42I07": {syntax, "invalid integer literal", "The given %s literal '%s' is invalid."},
	"50N00": {processing, "internal error", "Internal exception raised %s: %s"},
	"50N05": {processing, "deadlock detected", "Deadlock detected while trying to acquire locks. See log for more details."},
	"50N10": {processing, "index drop failed", "Unable to drop '%s'."},
	"50N11": {processing, "constraint creation failed", "Unable to create '%s'."},
	"50N12": {processing, "constraint drop failed", "Unable to drop '%s'."},
	"42N53": {syntax, "unsafe usage of repeatable elements", "The quantified path pattern may yield an infinite number of rows under match mode 'REPEATABLE ELEMENTS'. Add an upper bound to the quantified path pattern."},
	"42I80": {syntax, "invalid grouping element", "The grouping element '%s' is not a valid grouping key. A grouping element that references the projection item alias `%s` must be a simple variable reference."},
	"51N22": {"system configuration or operation exception", "exhaustive shortest path search disabled", "Finding the shortest path for the given pattern requires an exhaustive search. To enable exhaustive searches, set 'cypher.forbid_exhaustive_shortestpath' to false."},
	"51N23": {"system configuration or operation exception", "cyclic shortest path search disabled", "Cannot find the shortest path when the start and end nodes are the same. To enable this behavior, set 'dbms.cypher.forbid_shortestpath_common_nodes' to false."},
	"51N26": {"system configuration or operation exception", "not supported in this version", "%s is not available. This implementation of Cypher does not support %s."},
	"51N27": {"system configuration or operation exception", "not supported in this edition", "%s is not supported in %s."},
	"51N33": {"system configuration or operation exception", "replication error", "This member failed to replicate transaction, try again."},
	"51N34": {"system configuration or operation exception", "write transaction failed due to leader change", "Failed to write to the database due to a cluster leader change. Retrying your request at a later time may succeed."},
	"51N41": {"system configuration or operation exception", "admin operation failed", "Server or database admin operation not possible. Reason: %s"},
	"51N43": {"system configuration or operation exception", "cannot deallocate servers", "Cannot deallocate server(s) %s."},
	"51N44": {"system configuration or operation exception", "cannot drop server", "Cannot drop server %s."},
	"51N45": {"system configuration or operation exception", "cannot cordon server", "Cannot cordon server %s."},
	"51N46": {"system configuration or operation exception", "cannot alter server", "Cannot alter server %s."},
	"51N47": {"system configuration or operation exception", "cannot rename server", "Cannot rename server %s."},
	"51N48": {"system configuration or operation exception", "cannot enable server", "Cannot enable server %s."},
	"51N52": {"system configuration or operation exception", "number of primaries out of range", "Cannot `%v` database topology. Number of primaries `%v` needs to be at least 1 and may not exceed `%v`."},
	"51N53": {"system configuration or operation exception", "number of secondaries out of range", "Cannot `%v` database topology. Number of secondaries `%v` needs to be at least 0 and may not exceed `%v`."},
	"51N54": {"system configuration or operation exception", "cannot reallocate", "Failed to calculate reallocation for databases. %s"},
	"51N55": {"system configuration or operation exception", "cannot create additional database", "Failed to create the database `%s`. The limit of databases is reached. Either increase the limit using the config setting %s or drop a database."},
	"51N56": {"system configuration or operation exception", "topology out of range", "The number of `%v` seeding servers `%v` is larger than the desired number of `%v` allocations `%v`."},
	"51N57": {"system configuration or operation exception", "generic topology modification error", "Unexpected error while picking allocations. %v"},
	"51N66": {"system configuration or operation exception", "resource exhaustion", "Insufficient resources to complete the request."},
	"51N67": {"system configuration or operation exception", "invalid CDC selector type", "Unexpected CDC selector `%s` at `%s`, expected selector to be a `%s` selector."},
	"51N68": {"system configuration or operation exception", "CDC is disabled for this database", "Change Data Capture is not currently enabled for this database."},
	"51N72": {"system configuration or operation exception", "memory pool out of memory", "Failed to allocate memory in a memory pool."},
	"51N74": {"system configuration or operation exception", "maximum number of transactions reached", "Failed to start a new transaction. The limit of concurrent transactions is reached. Increase the number of concurrent transactions using %s in the neo4j.conf file."},
	"51N65": {"system configuration or operation exception", "vector index dimensionality mismatch", "Vector index `%s` has a configured dimensionality of %d, but the provided vector has a dimension %d."},
	"52N02": {procedure, "procedure execution client error", "Execution of the procedure %s() failed due to a client error."},
	"52N16": {procedure, "invalid procedure argument list", "Invalid arguments to procedure."},
	"52N17": {procedure, "quarantine change failed", "Setting/removing the quarantine marker failed: %s."},
	"52N26": {procedure, "invalid change identifier", "`%s` is not a valid change identifier."},
	"52N29": {procedure, "outdated change identifier", "Given ChangeIdentifier describes a transaction that occurred before any enrichment records exist."},
	"52N30": {procedure, "future change identifier", "Given ChangeIdentifier describes a transaction that hasn't yet occurred."},
	"52N31": {procedure, "wrong database", "Change identifier `%s` does not belong to this database."},
	"52N32": {procedure, "invalid sequence number", "Change identifier `%s` has an invalid sequence number `%d`."},
	"52N36": {procedure, "invalid procedure argument with API documentation hint", "Invalid argument `%[1]s` for `%[2]s` on procedure %[3]s(). The expected format of `%[2]s` is outlined in the %[4]s API documentation."},
	"53N33": {function, "function invocation failed", "Failed to invoke function %s caused by: %s"},
	"52N37": {procedure, "procedure execution error", "Execution of the procedure %s() failed."},
	"52N38": {procedure, "cdc start position not found", "Cannot find a start position in the logs."},
	"52U00": {procedure, "custom procedure execution error cause", "Execution of the procedure %s() failed due to %s."},
}

// New returns the status with this code. The arguments complete its message.
func New(code string, args ...any) *Status {
	return &Status{Code: code, Message: fmt.Sprintf(conditions[code].message, args...)}
}

// Because adds the cause of the status.
func (s *Status) Because(code string, args ...any) *Status {
	s.Cause = New(code, args...)
	return s
}

func (s *Status) Description() string {
	if s.Received != nil {
		return s.Received.Description
	}
	known := conditions[s.Code]
	text := "error: " + known.name
	if known.detail != "" {
		text += " - " + known.detail
	}
	if s.Message != "" {
		text += ". " + s.Message
	}
	return text
}

// Classification is empty for errors of code that the server does not know.
func (s *Status) Classification() string {
	if s.Received != nil {
		return s.Received.Classification
	}
	switch s.Code {
	case "50N10", "50N11", "51N68", "52N38":
		return "DATABASE_ERROR"
	case "51N33", "51N34", "52N30":
		return "TRANSIENT_ERROR"
	case "52N37", "52U00":
		return ""
	}
	return "CLIENT_ERROR"
}

// Of returns the status of an error that has one, or nil.
func Of(err error) *Status {
	var described interface{ GQLStatus() *Status }
	if errors.As(err, &described) {
		return described.GQLStatus()
	}
	return nil
}
