package cypher

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestUserDefinedFunctionRegistrationExecutionAndCatalog(t *testing.T) {
	name := "tests.addSuffix"
	UnregisterUserFunction(name)
	t.Cleanup(func() { UnregisterUserFunction(name) })
	unknown, err := Parse(`RETURN tests.addSuffix("x", "!")`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Exec(graph.New(), unknown); err == nil {
		t.Fatal("unregistered function passed semantic analysis and execution")
	}
	err = RegisterUserFunctionWithRoles(name, "Appends a suffix.", "tests.addSuffix(value :: STRING, suffix :: STRING) :: STRING", "STRING", 2, 2, []string{"reader"}, []string{"publisher"}, func(args []any) (any, error) {
		return args[0].(string) + args[1].(string), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	query, err := Parse(`RETURN TESTS.ADDSUFFIX("gql", "ite")`)
	if err != nil {
		t.Fatalf("registered function did not pass semantic analysis: %v", err)
	}
	result, err := Exec(graph.New(), query)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Rows, [][]any{{"gqlite"}}) {
		t.Fatalf("registered function result = %#v", result.Rows)
	}
	if _, err := Exec(graph.New(), mustParse(t, `RETURN tests.addSuffix("only one")`)); err == nil {
		t.Fatal("registered function accepted invalid arity")
	}
	var found bool
	for _, function := range RegisteredFunctions() {
		if function.Name == name {
			found = true
			if function.IsBuiltIn || function.Category != "user-defined" || function.Signature == "" || function.ReturnDescription != "STRING" || !reflect.DeepEqual(function.RolesExecution, []string{"reader"}) || !reflect.DeepEqual(function.RolesBoostedExecution, []string{"publisher"}) {
				t.Fatalf("user function catalog entry = %#v", function)
			}
		}
	}
	if !found {
		t.Fatal("registered function is absent from SHOW FUNCTIONS catalog")
	}
}

func TestLegacyUserFunctionReceivesFilteredEntitySnapshots(t *testing.T) {
	name := "tests.legacyEntitySnapshot"
	UnregisterUserFunction(name)
	t.Cleanup(func() { UnregisterUserFunction(name) })
	if err := RegisterUserFunction(name, "Reads its entity argument.", "tests.legacyEntitySnapshot(entity :: ANY) :: STRING", "STRING", 1, 1, nil,
		func(args []any) (any, error) {
			entity, ok := args[0].(*graph.Node)
			if !ok {
				return nil, fmt.Errorf("legacy callback received %T, want *graph.Node", args[0])
			}
			entity.Props["public"] = "mutated in UDF"
			return entity.Props["secret"], nil
		}); err != nil {
		t.Fatal(err)
	}
	graphValue := graph.New()
	if _, err := Exec(graphValue, mustParse(t, `CREATE (:LegacyUDFProbe {public: "visible", secret: "classified"})`)); err != nil {
		t.Fatal(err)
	}
	filter := EntityPropertyAccessFilter(func(_ string, _ any, property string, _ *graph.Graph) (bool, error) {
		return property != "secret", nil
	})
	query := mustParse(t, `MATCH (n:LegacyUDFProbe) RETURN tests.legacyEntitySnapshot(n) AS secret`)
	ordinary, err := ExecParams(graphValue, query, Params{EntityPropertyAccessFilterParam: filter})
	if err != nil || ordinary.RowCount() != 1 || ordinary.Rows[0][0] != nil {
		t.Fatalf("ordinary legacy UDF result=%#v err=%v; hidden property must not reach callback", ordinary, err)
	}
	boosted, err := ExecParams(graphValue, query, Params{
		EntityPropertyAccessFilterParam: filter,
		UserFunctionBoostsParam:         map[string]bool{strings.ToLower(name): true},
	})
	if err != nil || boosted.RowCount() != 1 || boosted.Rows[0][0] != "classified" {
		t.Fatalf("boosted legacy UDF result=%#v err=%v; authorized boost should expose the property", boosted, err)
	}
	unchanged, err := Exec(graphValue, mustParse(t, `MATCH (n:LegacyUDFProbe) RETURN n.public, n.secret`))
	if err != nil || !reflect.DeepEqual(unchanged.Rows, [][]any{{"visible", "classified"}}) {
		t.Fatalf("UDF mutated graph entity through callback argument: %#v err=%v", unchanged, err)
	}
}

func TestLegacyUserAggregateReceivesFilteredEntitySnapshots(t *testing.T) {
	name := "tests.legacyEntityAggregate"
	UnregisterUserAggregateFunction(name)
	t.Cleanup(func() { UnregisterUserAggregateFunction(name) })
	if err := RegisterUserAggregateFunction(name, "Reads its entity arguments.", "tests.legacyEntityAggregate(entity :: ANY) :: STRING", "STRING", 1, 1, nil, nil,
		func() any { return nil },
		func(_ any, args []any) (any, error) {
			entity, ok := args[0].(*graph.Node)
			if !ok {
				return nil, fmt.Errorf("legacy aggregate received %T, want *graph.Node", args[0])
			}
			entity.Props["localMutation"] = "must not persist"
			return entity.Props["secret"], nil
		},
		func(state any) (any, error) { return state, nil }); err != nil {
		t.Fatal(err)
	}
	graphValue := graph.New()
	if _, err := Exec(graphValue, mustParse(t, `CREATE (:LegacyAggregateProbe {public: "visible", secret: "classified"})`)); err != nil {
		t.Fatal(err)
	}
	filter := EntityPropertyAccessFilter(func(_ string, _ any, property string, _ *graph.Graph) (bool, error) {
		return property != "secret", nil
	})
	query := mustParse(t, `MATCH (n:LegacyAggregateProbe) RETURN tests.legacyEntityAggregate(n) AS secret`)
	ordinary, err := ExecParams(graphValue, query, Params{EntityPropertyAccessFilterParam: filter})
	if err != nil || ordinary.RowCount() != 1 || ordinary.Rows[0][0] != nil {
		t.Fatalf("ordinary legacy aggregate result=%#v err=%v; hidden property must not reach callback", ordinary, err)
	}
	boosted, err := ExecParams(graphValue, query, Params{
		EntityPropertyAccessFilterParam: filter,
		UserFunctionBoostsParam:         map[string]bool{strings.ToLower(name): true},
	})
	if err != nil || boosted.RowCount() != 1 || boosted.Rows[0][0] != "classified" {
		t.Fatalf("boosted legacy aggregate result=%#v err=%v; authorized boost should expose the property", boosted, err)
	}
	unchanged, err := Exec(graphValue, mustParse(t, `MATCH (n:LegacyAggregateProbe) RETURN n.public, n.secret, n.localMutation`))
	if err != nil || !reflect.DeepEqual(unchanged.Rows, [][]any{{"visible", "classified", nil}}) {
		t.Fatalf("legacy aggregate mutation escaped its snapshot: %#v err=%v", unchanged, err)
	}
}

func TestLegacyUserFunctionRecursivelySanitizesRelationshipArguments(t *testing.T) {
	name := "tests.legacyNestedEntities"
	UnregisterUserFunction(name)
	t.Cleanup(func() { UnregisterUserFunction(name) })
	if err := RegisterUserFunction(name, "Inspects nested entities.", "tests.legacyNestedEntities(value :: ANY) :: LIST<ANY>", "LIST<ANY>", 1, 1, nil, func(args []any) (any, error) {
		values, ok := args[0].([]any)
		if !ok || len(values) != 2 {
			return nil, fmt.Errorf("legacy UDF received %#v, want a two-item list", args[0])
		}
		node, ok := values[0].(*graph.Node)
		if !ok {
			return nil, fmt.Errorf("nested node has type %T", values[0])
		}
		properties, ok := values[1].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("nested value has type %T", values[1])
		}
		relationship, ok := properties["edge"].(*graph.Relationship)
		if !ok {
			return nil, fmt.Errorf("nested relationship has type %T", properties["edge"])
		}
		node.Props["callbackMutation"] = true
		relationship.Props["callbackMutation"] = true
		return []any{node.Props["secret"], relationship.Props["secret"]}, nil
	}); err != nil {
		t.Fatal(err)
	}
	graphValue := graph.New()
	if _, err := Exec(graphValue, mustParse(t, `CREATE (:LegacyNestedNode {secret: "node-secret"})-[:LegacyNestedRel {secret: "relationship-secret"}]->(:LegacyNestedEnd)`)); err != nil {
		t.Fatal(err)
	}
	filter := EntityPropertyAccessFilter(func(_ string, _ any, property string, _ *graph.Graph) (bool, error) {
		return property != "secret", nil
	})
	query := mustParse(t, `MATCH (n:LegacyNestedNode)-[r:LegacyNestedRel]->() RETURN tests.legacyNestedEntities([n, {edge: r}]) AS secrets`)
	ordinary, err := ExecParams(graphValue, query, Params{EntityPropertyAccessFilterParam: filter})
	if err != nil || ordinary.RowCount() != 1 || !reflect.DeepEqual(ordinary.Rows[0][0], []any{nil, nil}) {
		t.Fatalf("ordinary nested legacy UDF result=%#v err=%v", ordinary, err)
	}
	boosted, err := ExecParams(graphValue, query, Params{
		EntityPropertyAccessFilterParam: filter,
		UserFunctionBoostsParam:         map[string]bool{strings.ToLower(name): true},
	})
	if err != nil || boosted.RowCount() != 1 || !reflect.DeepEqual(boosted.Rows[0][0], []any{"node-secret", "relationship-secret"}) {
		t.Fatalf("boosted nested legacy UDF result=%#v err=%v", boosted, err)
	}
	unchanged, err := Exec(graphValue, mustParse(t, `MATCH (n:LegacyNestedNode)-[r:LegacyNestedRel]->() RETURN n.callbackMutation, r.callbackMutation, n.secret, r.secret`))
	if err != nil || !reflect.DeepEqual(unchanged.Rows, [][]any{{nil, nil, "node-secret", "relationship-secret"}}) {
		t.Fatalf("nested legacy UDF mutation escaped entity snapshots: %#v err=%v", unchanged, err)
	}
}

func TestUserDefinedAggregateFunctionExecutionAndCatalog(t *testing.T) {
	name := "tests.concatAggregate"
	UnregisterUserFunction(name)
	UnregisterUserAggregateFunction(name)
	t.Cleanup(func() {
		UnregisterUserFunction(name)
		UnregisterUserAggregateFunction(name)
	})
	if _, err := Exec(graph.New(), mustParse(t, `RETURN tests.concatAggregate(value)`)); err == nil {
		t.Fatal("unregistered aggregate passed semantic analysis")
	}
	err := RegisterUserAggregateFunction(
		name,
		"Concatenates values in the current group.",
		"tests.concatAggregate(value :: STRING) :: STRING",
		"STRING", 1, 1, []string{"reader"}, []string{"publisher"},
		func() any { return []string{} },
		func(state any, args []any) (any, error) {
			values := state.([]string)
			if args[0] != nil {
				values = append(values, args[0].(string))
			}
			return values, nil
		},
		func(state any) (any, error) { return strings.Join(state.([]string), "|"), nil },
	)
	if err != nil {
		t.Fatal(err)
	}
	result, err := Exec(graph.New(), mustParse(t, `UNWIND [{group: 'a', value: 'x'}, {group: 'a', value: 'y'}, {group: 'b', value: 'z'}] AS row RETURN row.group AS group, tests.concatAggregate(row.value) AS values ORDER BY group`))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{"a", "x|y"}, {"b", "z"}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("grouped user aggregate rows = %#v, want %#v", result.Rows, want)
	}
	empty, err := Exec(graph.New(), mustParse(t, `UNWIND [] AS value RETURN tests.concatAggregate(value)`))
	if err != nil || !reflect.DeepEqual(empty.Rows, [][]any{{""}}) {
		t.Fatalf("empty user aggregate = %#v err=%v", empty.Rows, err)
	}
	for _, function := range RegisteredFunctions() {
		if function.Name == name {
			if function.IsBuiltIn || !function.Aggregating || function.Category != "user-defined" || function.ReturnDescription != "STRING" || !reflect.DeepEqual(function.RolesExecution, []string{"reader"}) {
				t.Fatalf("user aggregate catalog entry = %#v", function)
			}
			return
		}
	}
	t.Fatalf("registered user aggregate %q missing from function catalog", name)
}

func TestContextualUserFunctionPropertyReadsHonorBoostedExecution(t *testing.T) {
	const name = "tests.visibleProperty"
	UnregisterUserFunction(name)
	t.Cleanup(func() { UnregisterUserFunction(name) })
	err := RegisterContextualUserFunction(name, "Reads a passed entity property.", "tests.visibleProperty(entity :: ANY) :: STRING", "STRING", 1, 1, nil, nil,
		func(ctx UserFunctionContext, args []any) (any, error) {
			if _, leaked := args[0].(*graph.Node); leaked {
				return nil, fmt.Errorf("contextual UDF received an unwrapped graph node")
			}
			if ctx.IsBoosted() {
				props, err := ctx.Properties(args[0])
				if err != nil {
					return nil, err
				}
				// Mutating the returned map must never mutate the source entity.
				props["public"] = "changed in callback"
			}
			value, exists, err := ctx.Property(args[0], "secret")
			if err != nil || !exists {
				return nil, err
			}
			return value, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	g := graph.New()
	id, err := g.AddNode([]string{"Document"}, graph.Properties{"public": "safe", "secret": "classified"})
	if err != nil {
		t.Fatal(err)
	}
	entity := g.Node(id)
	filter := EntityPropertyAccessFilter(func(_ string, _ any, property string, _ *graph.Graph) (bool, error) {
		return property == "public", nil
	})
	query := mustParse(t, "RETURN "+name+"($entity)")
	params := Params{"entity": entity, EntityPropertyAccessFilterParam: filter}
	ordinary, err := ExecParams(g, query, params)
	if err != nil || !reflect.DeepEqual(ordinary.Rows, [][]any{{nil}}) {
		t.Fatalf("ordinary contextual UDF read = %#v, err=%v; want hidden property", ordinary, err)
	}
	params[UserFunctionBoostsParam] = map[string]bool{strings.ToLower(name): true}
	boosted, err := ExecParams(g, query, params)
	if err != nil || !reflect.DeepEqual(boosted.Rows, [][]any{{"classified"}}) {
		t.Fatalf("boosted contextual UDF read = %#v, err=%v; want classified property", boosted, err)
	}
	if entity.Props["public"] != "safe" || entity.Props["secret"] != "classified" {
		t.Fatalf("contextual UDF changed the passed entity: %#v", entity.Props)
	}
}

func TestContextualUserFunctionWrappingAndProcedureContext(t *testing.T) {
	g := graph.New()
	nodeID, err := g.AddNode([]string{"Wrapped"}, graph.Properties{"public": "visible", "items": []any{"safe"}})
	if err != nil {
		t.Fatal(err)
	}
	relID, err := g.AddRel("SELF", nodeID, nodeID, graph.Properties{"weight": int64(2)})
	if err != nil {
		t.Fatal(err)
	}
	node, rel := g.Node(nodeID), g.Rel(relID)
	path := PathValue{node, rel, node}
	input := map[string]any{"path": path, "list": []any{node, map[string]any{"rel": rel}}}
	wrapped := wrapContextualUserFunctionValue(input).(map[string]any)
	wrappedPath := wrapped["path"].(PathValue)
	if _, ok := wrappedPath[0].(UserFunctionEntity); !ok {
		t.Fatalf("path node was not wrapped: %#v", wrappedPath[0])
	}
	if _, ok := wrappedPath[1].(UserFunctionEntity); !ok {
		t.Fatalf("path relationship was not wrapped: %#v", wrappedPath[1])
	}
	list := wrapped["list"].([]any)
	if _, ok := list[0].(UserFunctionEntity); !ok {
		t.Fatalf("list node was not wrapped: %#v", list[0])
	}
	if _, ok := list[1].(map[string]any)["rel"].(UserFunctionEntity); !ok {
		t.Fatalf("nested relationship was not wrapped: %#v", list[1])
	}

	filter := EntityPropertyAccessFilter(func(_ string, _ any, property string, _ *graph.Graph) (bool, error) {
		return property == "public" || property == "items", nil
	})
	ordinary := UserFunctionContext{eval: &EvalCtx{entityPropertyAccessFilter: filter}}
	public, exists, err := ordinary.Property(wrappedPath[0], "public")
	if err != nil || !exists || public != "visible" {
		t.Fatalf("visible property = %#v, %v, err=%v", public, exists, err)
	}
	if _, exists, err := ordinary.Property(wrappedPath[0], "missing"); err != nil || exists {
		t.Fatalf("missing property exists=%v, err=%v", exists, err)
	}
	if value, exists, err := ordinary.Property(node, "public"); err != nil || exists || value != nil {
		t.Fatalf("unwrapped entity property = %#v, %v, err=%v", value, exists, err)
	}
	properties, err := ordinary.Properties(wrappedPath[0])
	if err != nil || !reflect.DeepEqual(properties, map[string]any{"public": "visible", "items": []any{"safe"}}) {
		t.Fatalf("filtered properties = %#v, err=%v", properties, err)
	}
	properties["items"].([]any)[0] = "mutated"
	if node.Props["items"].([]any)[0] != "safe" {
		t.Fatalf("returned property map aliases source entity: %#v", node.Props)
	}

	boosted := UserFunctionContext{boosted: true}
	procedure := ProcedureContext{userFunctionContext: boosted}
	if !procedure.IsBoosted() || !boosted.IsBoosted() {
		t.Fatal("boosted state was not exposed by the user-function/procedure contexts")
	}
	boostedProperties, err := procedure.Properties(wrappedPath[0])
	if err != nil || !reflect.DeepEqual(boostedProperties, node.Props) {
		t.Fatalf("boosted procedure properties = %#v, err=%v", boostedProperties, err)
	}
	boostedProperties["items"].([]any)[0] = "also mutated"
	if node.Props["items"].([]any)[0] != "safe" {
		t.Fatalf("boosted returned property map aliases source entity: %#v", node.Props)
	}
	if value, exists, err := procedure.Property(wrappedPath[1], "weight"); err != nil || !exists || value != int64(2) {
		t.Fatalf("boosted relationship property = %#v, %v, err=%v", value, exists, err)
	}
}

func TestUserDefinedFunctionRegistrationRejectsReplacementAndInvalidDefinitions(t *testing.T) {
	noop := func([]any) (any, error) { return nil, nil }
	for _, definition := range []struct {
		name string
		min  int
		max  int
		call func([]any) (any, error)
	}{
		{"size", 1, 1, noop},
		{"bad-name", 0, 0, noop},
		{"tests.badRange", 2, 1, noop},
		{"tests.noImpl", 0, 0, nil},
	} {
		if err := RegisterUserFunction(definition.name, "", "", "", definition.min, definition.max, nil, definition.call); err == nil {
			t.Errorf("invalid user function definition %q was accepted", definition.name)
		}
	}
	name := "tests.duplicate"
	UnregisterUserFunction(name)
	if err := RegisterUserFunction(name, "", "", "", 0, 0, nil, noop); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { UnregisterUserFunction(name) })
	if err := RegisterUserFunction(name, "", "", "", 0, 0, nil, noop); err == nil {
		t.Fatal("duplicate user function registration was accepted")
	}
}

func TestUserDefinedFunctionCallScannerIgnoresStringsCommentsAndProcedures(t *testing.T) {
	noop := func([]any) (any, error) { return nil, nil }
	for _, name := range []string{"app.scanner", "app.procedure"} {
		UnregisterUserFunction(name)
	}
	t.Cleanup(func() {
		UnregisterUserFunction("app.scanner")
		UnregisterUserFunction("app.procedure")
	})
	for _, name := range []string{"app.scanner", "app.procedure"} {
		if err := RegisterUserFunction(name, "", "", "", 0, -1, nil, noop); err != nil {
			t.Fatal(err)
		}
	}
	functions, err := UserDefinedFunctionsCalled(`RETURN "app.scanner()" AS text, app.scanner(1) /* app.scanner() */; CALL app.procedure()`)
	if err != nil {
		t.Fatal(err)
	}
	if len(functions) != 1 || functions[0].Name != "app.scanner" {
		t.Fatalf("user-function scanner result = %#v", functions)
	}

	// An escape can end a string or spell a name.
	for _, query := range []string{`RETURN 'a\u0027 + app.scanner(1) + 'b'`, `RETURN \u0061pp.scanner(1)`} {
		functions, err := UserDefinedFunctionsCalled(query)
		if err != nil || len(functions) != 1 || functions[0].Name != "app.scanner" {
			t.Fatalf("%s: got %#v, %v", query, functions, err)
		}
	}
}
