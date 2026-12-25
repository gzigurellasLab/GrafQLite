// planner_self_loop_parity compares same-variable relationship estimates and
// result rows over Bolt against Neo4j, with GrafQLite opened from one .gqlite
// file and Neo4j using a disposable database. Community cannot create one, so
// there the fixture goes into the default database, which must be empty because
// the compared estimates depend on whole-graph counts.
package main

import (
	"context"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	password := env("NEO4J_PASSWORD", "password")
	neoDriver, err := neo4j.NewDriverWithContext(env("NEO4J_URI", "bolt://127.0.0.1:17688"),
		neo4j.BasicAuth(env("NEO4J_USER", "neo4j"), password, ""))
	check(err)
	defer neoDriver.Close(ctx)
	check(neoDriver.VerifyConnectivity(ctx))
	if suffix := os.Getenv("INSPECT_FIXTURE_SUFFIX"); suffix != "" {
		inspectFixtures(ctx, neoDriver, suffix)
		return
	}

	neoDatabase := os.Getenv("NEO4J_DATABASE")
	if neoDatabase == "" && serverEdition(ctx, neoDriver) == "enterprise" {
		neoDatabase = "gqlite-selfloop-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:14]
		createDatabase(ctx, neoDriver, neoDatabase)
		defer dropDatabase(ctx, neoDriver, neoDatabase)
	} else {
		if neoDatabase == "" {
			neoDatabase = "neo4j"
		}
		requireEmptyDatabase(ctx, neoDriver, neoDatabase)
		fmt.Printf("using existing empty Neo4j database %q instead of a disposable one\n", neoDatabase)
	}

	tempDir, err := os.MkdirTemp("", "gqlite-self-loop-")
	check(err)
	defer os.RemoveAll(tempDir)
	database, err := db.OpenSingleFile(filepath.Join(tempDir, "self-loop.gqlite"))
	check(err)
	defer database.Close()
	server := boltserver.NewServerWithAuth(database, "GrafQLite 1.0", "neo4j", password)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	check(err)
	defer listener.Close()
	go func() { _ = server.Serve(listener) }()
	gqlDriver, err := neo4j.NewDriverWithContext("bolt://"+listener.Addr().String(), neo4j.BasicAuth("neo4j", password, ""))
	check(err)
	defer gqlDriver.Close(ctx)
	check(gqlDriver.VerifyConnectivity(ctx))

	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	label, noise, typeR, typeS := "SelfLoop_"+suffix, "SelfLoopNoise_"+suffix, "SelfLoopR_"+suffix, "SelfLoopS_"+suffix
	fixture := fmt.Sprintf(
		"CREATE (a:%s {id: 0}), (b:%s {id: 1}), (c:%s {id: 2}), (n:%s {id: 3}) "+
			"CREATE (a)-[:%s]->(a), (a)-[:%s]->(a), (c)-[:%s]->(c), (n)-[:%s]->(n), (b)-[:%s]->(c)",
		label, label, label, noise, typeR, typeR, typeS, typeS, typeS)
	queries := []struct {
		name  string
		query string
		want  []string
		types int
	}{
		{name: "R", query: fmt.Sprintf("MATCH (a:%s) MATCH (a)-[:%s]->(a) RETURN a.id ORDER BY a.id", label, typeR), want: []string{"0", "0"}, types: 1},
		{name: "S", query: fmt.Sprintf("MATCH (a:%s) MATCH (a)-[:%s]->(a) RETURN a.id ORDER BY a.id", label, typeS), want: []string{"2"}, types: 1},
		{name: "R|S", query: fmt.Sprintf("MATCH (a:%s) MATCH (a)-[:%s|%s]->(a) RETURN a.id ORDER BY a.id", label, typeR, typeS), want: []string{"0", "0", "2"}, types: 2},
	}
	defer deleteFixture(ctx, neoDriver, neoDatabase, label, noise)
	engines := []struct {
		name     string
		driver   neo4j.DriverWithContext
		database string
	}{
		{name: "Neo4j", driver: neoDriver, database: neoDatabase},
		{name: "GrafQLite (.gqlite)", driver: gqlDriver, database: "gql"},
	}
	profilePlans := make(map[string][2]neo4j.ProfiledPlan, len(queries))
	for index, engine := range engines {
		session := engine.driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: engine.database, AccessMode: neo4j.AccessModeWrite})
		result, err := session.Run(ctx, fixture, nil)
		if err == nil {
			_, err = result.Consume(ctx)
		}
		check(err)

		for _, probe := range queries {
			estimate, rows := runProbe(ctx, engine.name+" "+probe.name, session, probe.query, probe.types)
			if fmt.Sprint(rows) != fmt.Sprint(probe.want) {
				panic(fmt.Sprintf("%s rows=%v; want %v", engine.name+" "+probe.name, rows, probe.want))
			}
			if index == 1 {
				neoEstimate := runExplainOnly(ctx, neoDriver, neoDatabase, probe.query)
				if !estimatesEqual(estimate, neoEstimate) {
					panic(fmt.Sprintf("%s root estimates differ: Neo4j=%v GrafQLite=%v", probe.name, neoEstimate, estimate))
				}
			}
			profile, profileRows := runProfileProbe(ctx, engine.name+" "+probe.name, session, probe.query, probe.types)
			if fmt.Sprint(profileRows) != fmt.Sprint(probe.want) {
				panic(fmt.Sprintf("%s PROFILE rows=%v; want %v", engine.name+" "+probe.name, profileRows, probe.want))
			}
			plans := profilePlans[probe.name]
			plans[index] = profile
			profilePlans[probe.name] = plans
		}
		check(session.Close(ctx))
	}
	differences := 0
	for _, probe := range queries {
		differences += reportProfileCounterParity(probe.name, profilePlans[probe.name])
	}
	if differences != 0 {
		panic(fmt.Sprintf("PROFILE counter parity failed with %d differences", differences))
	}
	fmt.Println("SELF-LOOP PLANNER PARITY PROBE: PASS (rows, root estimates, and PROFILE counters match)")
}

func estimatesEqual(left, right any) bool {
	leftNumber, leftOK := left.(float64)
	rightNumber, rightOK := right.(float64)
	return leftOK && rightOK && math.Abs(leftNumber-rightNumber) <= 1e-9
}

func runProbe(ctx context.Context, name string, session neo4j.SessionWithContext, query string, types int) (any, []string) {
	result, err := session.Run(ctx, "EXPLAIN "+query, nil)
	check(err)
	summary, err := result.Consume(ctx)
	check(err)
	plan := summary.Plan()
	if plan == nil {
		panic(name + " EXPLAIN returned no plan")
	}
	checkSelfLoopPlanShape(name, plan, types)
	printPlan(plan, 0)
	estimate := plan.Arguments()["EstimatedRows"]
	fmt.Printf("%s EXPLAIN root=%s estimatedRows=%v\n", name, plan.Operator(), estimate)
	result, err = session.Run(ctx, query, nil)
	check(err)
	var rows []string
	for result.Next(ctx) {
		value, valid := result.Record().Get("a.id")
		if !valid {
			panic(name + " query omitted a.id")
		}
		rows = append(rows, fmt.Sprint(value))
	}
	check(result.Err())
	_, err = result.Consume(ctx)
	check(err)
	fmt.Printf("%s result rows=%v\n", name, rows)
	return estimate, rows
}

func runProfileProbe(ctx context.Context, name string, session neo4j.SessionWithContext, query string, types int) (neo4j.ProfiledPlan, []string) {
	result, err := session.Run(ctx, "PROFILE "+query, nil)
	check(err)
	var rows []string
	for result.Next(ctx) {
		value, valid := result.Record().Get("a.id")
		if !valid {
			panic(name + " PROFILE omitted a.id")
		}
		rows = append(rows, fmt.Sprint(value))
	}
	check(result.Err())
	summary, err := result.Consume(ctx)
	check(err)
	plan := summary.Profile()
	if plan == nil {
		panic(name + " PROFILE returned no profiled plan")
	}
	checkSelfLoopProfilePlanShape(name, plan, types)
	printProfilePlan(plan, 0)
	fmt.Printf("%s PROFILE result rows=%v\n", name, rows)
	return plan, rows
}

func checkSelfLoopPlanShape(name string, plan neo4j.Plan, types int) {
	child := func(parent neo4j.Plan, index int, operator string) neo4j.Plan {
		children := parent.Children()
		if index >= len(children) || planOperatorName(children[index].Operator()) != operator {
			got := "<missing>"
			if index < len(children) {
				got = planOperatorName(children[index].Operator())
			}
			panic(fmt.Sprintf("%s plan shape: %s child %d = %s; want %s", name, parent.Operator(), index, got, operator))
		}
		return children[index]
	}
	if planOperatorName(plan.Operator()) != "ProduceResults" {
		panic(fmt.Sprintf("%s plan root = %s; want ProduceResults", name, planOperatorName(plan.Operator())))
	}
	sort := child(plan, 0, "Sort")
	projection := child(sort, 0, "Projection")
	filter := child(projection, 0, "Filter")
	if types == 1 {
		child(filter, 0, "DirectedRelationshipTypeScan")
		return
	}
	// Neo4j 5.26 scans several types in one operator; 2026.x merges one scan per
	// type. Either is a self-loop plan; the PROFILE comparison below requires
	// both engines to use the same one.
	if children := filter.Children(); len(children) == 1 && planOperatorName(children[0].Operator()) == "DirectedUnionRelationshipTypesScan" {
		return
	}
	distinct := child(filter, 0, "Distinct")
	union := child(distinct, 0, "Union")
	if len(union.Children()) != types {
		panic(fmt.Sprintf("%s Union has %d children; want %d", name, len(union.Children()), types))
	}
	for index := range union.Children() {
		branchFilter := child(union, index, "Filter")
		child(branchFilter, 0, "DirectedRelationshipTypeScan")
	}
}

func checkSelfLoopProfilePlanShape(name string, plan neo4j.ProfiledPlan, types int) {
	child := func(parent neo4j.ProfiledPlan, index int, operator string) neo4j.ProfiledPlan {
		children := parent.Children()
		if index >= len(children) || planOperatorName(children[index].Operator()) != operator {
			got := "<missing>"
			if index < len(children) {
				got = planOperatorName(children[index].Operator())
			}
			panic(fmt.Sprintf("%s PROFILE shape: %s child %d = %s; want %s", name, parent.Operator(), index, got, operator))
		}
		return children[index]
	}
	if planOperatorName(plan.Operator()) != "ProduceResults" {
		panic(fmt.Sprintf("%s PROFILE root = %s; want ProduceResults", name, planOperatorName(plan.Operator())))
	}
	sort := child(plan, 0, "Sort")
	projection := child(sort, 0, "Projection")
	filter := child(projection, 0, "Filter")
	if types == 1 {
		child(filter, 0, "DirectedRelationshipTypeScan")
		return
	}
	// Neo4j 5.26 scans several types in one operator; 2026.x merges one scan per
	// type. Either is a self-loop plan; the PROFILE comparison below requires
	// both engines to use the same one.
	if children := filter.Children(); len(children) == 1 && planOperatorName(children[0].Operator()) == "DirectedUnionRelationshipTypesScan" {
		return
	}
	distinct := child(filter, 0, "Distinct")
	union := child(distinct, 0, "Union")
	if len(union.Children()) != types {
		panic(fmt.Sprintf("%s PROFILE Union has %d children; want %d", name, len(union.Children()), types))
	}
	for index := range union.Children() {
		branchFilter := child(union, index, "Filter")
		child(branchFilter, 0, "DirectedRelationshipTypeScan")
	}
}

type profileCounters struct {
	operator string
	records  int64
	dbHits   int64
}

func reportProfileCounterParity(name string, plans [2]neo4j.ProfiledPlan) int {
	neoCounters, localCounters := make(map[string]profileCounters), make(map[string]profileCounters)
	collectProfileCounters(plans[0], "", neoCounters)
	collectProfileCounters(plans[1], "", localCounters)
	differences := profileCounterDifferences(neoCounters, localCounters)
	for _, difference := range differences {
		fmt.Printf("PROFILE COUNTER DIFFERENCE %s %s\n", name, difference)
	}
	fmt.Printf("%s PROFILE counter paths=%d differences=%d\n", name, len(neoCounters)+len(localCounters)-intersectionSize(neoCounters, localCounters), len(differences))
	return len(differences)
}

func profileCounterDifferences(neoCounters, localCounters map[string]profileCounters) []string {
	paths := make(map[string]struct{}, len(neoCounters)+len(localCounters))
	for path := range neoCounters {
		paths[path] = struct{}{}
	}
	for path := range localCounters {
		paths[path] = struct{}{}
	}
	orderedPaths := make([]string, 0, len(paths))
	for path := range paths {
		orderedPaths = append(orderedPaths, path)
	}
	sort.Strings(orderedPaths)

	var differences []string
	for _, path := range orderedPaths {
		neo, neoOK := neoCounters[path]
		local, localOK := localCounters[path]
		if !neoOK || !localOK || neo != local {
			differences = append(differences, fmt.Sprintf("path=%s Neo4j=%+v GrafQLite=%+v", path, neo, local))
		}
	}
	return differences
}

func intersectionSize(left, right map[string]profileCounters) int {
	count := 0
	for path := range left {
		if _, ok := right[path]; ok {
			count++
		}
	}
	return count
}

func collectProfileCounters(plan neo4j.ProfiledPlan, path string, counters map[string]profileCounters) {
	if plan == nil {
		return
	}
	counters[path] = profileCounters{
		operator: planOperatorName(plan.Operator()), records: plan.Records(), dbHits: plan.DbHits(),
	}
	for index, child := range plan.Children() {
		childPath := fmt.Sprint(index)
		if path != "" {
			childPath = path + "." + childPath
		}
		collectProfileCounters(child, childPath, counters)
	}
}

func planOperatorName(operator string) string {
	if before, _, found := strings.Cut(operator, "@"); found {
		return before
	}
	return operator
}

func runExplainOnly(ctx context.Context, driver neo4j.DriverWithContext, database, query string) any {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database, AccessMode: neo4j.AccessModeRead})
	defer session.Close(ctx)
	result, err := session.Run(ctx, "EXPLAIN "+query, nil)
	check(err)
	summary, err := result.Consume(ctx)
	check(err)
	plan := summary.Plan()
	if plan == nil {
		panic("Neo4j EXPLAIN returned no plan")
	}
	return plan.Arguments()["EstimatedRows"]
}

func printPlan(plan neo4j.Plan, depth int) {
	if plan == nil {
		return
	}
	arguments := plan.Arguments()
	fmt.Printf("  %s%s estimatedRows=%v details=%v\n", strings.Repeat("  ", depth), plan.Operator(),
		arguments["EstimatedRows"], arguments["Details"])
	for _, child := range plan.Children() {
		printPlan(child, depth+1)
	}
}

func printProfilePlan(plan neo4j.ProfiledPlan, depth int) {
	if plan == nil {
		return
	}
	arguments := plan.Arguments()
	fmt.Printf("  %s%s records=%d dbHits=%d details=%v\n", strings.Repeat("  ", depth),
		plan.Operator(), plan.Records(), plan.DbHits(), arguments["Details"])
	for _, child := range plan.Children() {
		printProfilePlan(child, depth+1)
	}
}

func createDatabase(ctx context.Context, driver neo4j.DriverWithContext, name string) {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "system", AccessMode: neo4j.AccessModeWrite})
	defer session.Close(ctx)
	result, err := session.Run(ctx, "CREATE DATABASE `"+name+"` WAIT", nil)
	if err == nil {
		_, err = result.Consume(ctx)
	}
	check(err)
}

func serverEdition(ctx context.Context, driver neo4j.DriverWithContext) string {
	result, err := neo4j.ExecuteQuery(ctx, driver, "CALL dbms.components() YIELD edition RETURN edition", nil,
		neo4j.EagerResultTransformer)
	check(err)
	if len(result.Records) != 1 {
		panic(fmt.Sprintf("dbms.components returned %d rows; want 1", len(result.Records)))
	}
	return strings.ToLower(fmt.Sprint(result.Records[0].Values[0]))
}

func requireEmptyDatabase(ctx context.Context, driver neo4j.DriverWithContext, name string) {
	result, err := neo4j.ExecuteQuery(ctx, driver, "MATCH (n) RETURN count(n)", nil,
		neo4j.EagerResultTransformer, neo4j.ExecuteQueryWithDatabase(name))
	check(err)
	if count := result.Records[0].Values[0]; count != int64(0) {
		panic(fmt.Sprintf("Neo4j database %q holds %v nodes; this check needs an empty one", name, count))
	}
}

func deleteFixture(ctx context.Context, driver neo4j.DriverWithContext, database string, labels ...string) {
	for _, label := range labels {
		if _, err := neo4j.ExecuteQuery(ctx, driver, "MATCH (n:"+label+") DETACH DELETE n", nil,
			neo4j.EagerResultTransformer, neo4j.ExecuteQueryWithDatabase(database)); err != nil {
			fmt.Fprintf(os.Stderr, "cleanup fixture %s: %v\n", label, err)
		}
	}
}

func dropDatabase(ctx context.Context, driver neo4j.DriverWithContext, name string) {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "system", AccessMode: neo4j.AccessModeWrite})
	defer session.Close(ctx)
	result, err := session.Run(ctx, "DROP DATABASE `"+name+"` DESTROY DATA WAIT", nil)
	if err == nil {
		_, err = result.Consume(ctx)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "cleanup DROP DATABASE %s: %v\n", name, err)
	}
}

func inspectFixtures(ctx context.Context, driver neo4j.DriverWithContext, suffix string) {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "neo4j", AccessMode: neo4j.AccessModeRead})
	defer session.Close(ctx)
	result, err := session.Run(ctx,
		"MATCH (n) WHERE any(label IN labels(n) WHERE label CONTAINS $suffix) "+
			"RETURN elementId(n) AS id, labels(n) AS labels, count { (n)-[]-() } AS degree ORDER BY id",
		map[string]any{"suffix": suffix})
	check(err)
	for result.Next(ctx) {
		fmt.Printf("fixture candidate id=%v labels=%v degree=%v\n", result.Record().Values[0], result.Record().Values[1], result.Record().Values[2])
	}
	check(result.Err())
	_, err = result.Consume(ctx)
	check(err)
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}
