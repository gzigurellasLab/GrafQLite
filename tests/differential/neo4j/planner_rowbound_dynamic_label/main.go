// planner_rowbound_dynamic_label compares row-bound dynamic-label EXPLAIN
// estimates against Neo4j and a standalone GrafQLite .gqlite file.
package main

import (
	"context"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

type metric struct {
	operator string
	estimate any
	details  any
}

type profileMetric struct {
	operator string
	rows     int64
	dbHits   int64
}

func main() { os.Exit(run()) }

func run() (exitCode int) {
	defer func() {
		if recovered := recover(); recovered != nil {
			fmt.Fprintln(os.Stderr, recovered)
			exitCode = 2
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	neoURI := envOr("NEO4J_URI", "bolt://127.0.0.1:17688")
	neoDriver, err := neo4j.NewDriverWithContext(neoURI, neo4j.BasicAuth(envOr("NEO4J_USER", "neo4j"), envOr("NEO4J_PASSWORD", "password"), ""))
	check("connect Neo4j: %v", err)
	defer neoDriver.Close(ctx)
	neoDatabase := os.Getenv("NEO4J_DATABASE")
	if neoDatabase == "" {
		neoDatabase = "gqlite-rbdl-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
		system := neoDriver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "system", AccessMode: neo4j.AccessModeWrite})
		created, createErr := system.Run(ctx, "CREATE DATABASE `"+neoDatabase+"` WAIT", nil)
		if createErr == nil {
			_, createErr = created.Consume(ctx)
		}
		check("create isolated Neo4j database: %v", createErr)
		defer func() {
			if dropErr := dropDatabase(ctx, neoDriver, neoDatabase); dropErr != nil {
				fmt.Fprintf(os.Stderr, "cleanup DROP DATABASE %s: %v\n", neoDatabase, dropErr)
				exitCode = 1
			}
		}()
		check("close system session: %v", system.Close(ctx))
	}

	tempDir, err := os.MkdirTemp("", "gqlite-rowbound-label-")
	check("create temp directory: %v", err)
	defer os.RemoveAll(tempDir)
	database, err := db.OpenSingleFile(filepath.Join(tempDir, "probe.gqlite"))
	check("open standalone file: %v", err)
	defer database.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	check("listen for standalone Bolt: %v", err)
	defer listener.Close()
	server := boltserver.NewServerWithAuth(database, "GrafQLite probe", "neo4j", "password")
	go func() { _ = server.Serve(listener) }()
	gqlDriver, err := neo4j.NewDriverWithContext("bolt://"+listener.Addr().String(), neo4j.BasicAuth("neo4j", "password", ""))
	check("connect standalone file: %v", err)
	defer gqlDriver.Close(ctx)

	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	labels := []string{"RBDL_Rare_" + suffix, "RBDL_Common_" + suffix, "RBDL_Noise_" + suffix}
	nodeCount := 100
	if configured := os.Getenv("RBDL_NODE_COUNT"); configured != "" {
		if _, err := fmt.Sscanf(configured, "%d", &nodeCount); err != nil || nodeCount < 0 {
			panic(fmt.Sprintf("invalid RBDL_NODE_COUNT %q; want a non-negative integer", configured))
		}
	}
	counts := []int{min(2, nodeCount), min(20, max(0, nodeCount-2))}
	counts = append(counts, nodeCount-counts[0]-counts[1])
	var fixture []string
	for index, count := range counts {
		if count > 0 {
			fixture = append(fixture, fmt.Sprintf("UNWIND range(1, %d) AS i CREATE (:%s {id:i, id2:i})", count, labels[index]))
		}
	}
	projection := os.Getenv("RBDL_PROJECTION")
	returnClause := map[string]string{
		"":         "labels(n) AS labels, n.id AS id ORDER BY labels, id",
		"labels":   "labels(n) AS labels ORDER BY labels",
		"property": "n.id AS id ORDER BY id",
		"count":    "count(n) AS count",
	}[projection]
	if returnClause == "" {
		panic(fmt.Sprintf("unknown RBDL_PROJECTION %q", projection))
	}
	selectorCount := 3
	if configured := os.Getenv("RBDL_SELECTOR_COUNT"); configured != "" {
		if _, err := fmt.Sscanf(configured, "%d", &selectorCount); err != nil || selectorCount < 1 || selectorCount > len(labels) {
			panic(fmt.Sprintf("invalid RBDL_SELECTOR_COUNT %q; want 1..%d", configured, len(labels)))
		}
	}
	selectors := make([]string, 0, selectorCount+1)
	for _, label := range labels[:selectorCount] {
		selectors = append(selectors, fmt.Sprintf(`{label:"%s"}`, label))
	}
	selectors = append(selectors, fmt.Sprintf(`{label:"RBDL_Missing_%s"}`, suffix))
	query := fmt.Sprintf(`UNWIND [%s] AS selector
		MATCH (n:$(selector.label)) RETURN %s`, strings.Join(selectors, ", "), returnClause)
	var rootEstimates []any
	var allMetrics [][]metric
	var allOperatorTrees []string
	var allOperatorSequences []string
	var allPlans []neo4j.Plan
	var allRows [][][]any
	var allProfiles [][]profileMetric
	for _, engine := range []struct {
		name     string
		driver   neo4j.DriverWithContext
		database string
	}{{"Neo4j", neoDriver, neoDatabase}, {"GrafQLite standalone .gqlite", gqlDriver, "gql"}} {
		session := engine.driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: engine.database, AccessMode: neo4j.AccessModeWrite})
		for _, label := range labels {
			result, runErr := session.Run(ctx, "MATCH (n:"+label+") DETACH DELETE n", nil)
			check("clear fixture in %s: %v", engine.name, runErr)
			_, runErr = result.Consume(ctx)
			check("consume fixture cleanup in %s: %v", engine.name, runErr)
		}
		for _, statement := range fixture {
			result, runErr := session.Run(ctx, statement, nil)
			check("seed %s: %v", engine.name, runErr)
			_, runErr = result.Consume(ctx)
			check("consume seed in %s: %v", engine.name, runErr)
		}
		result, runErr := session.Run(ctx, "EXPLAIN "+query, nil)
		check("EXPLAIN on %s: %v", engine.name, runErr)
		summary, runErr := result.Consume(ctx)
		check("consume EXPLAIN on %s: %v", engine.name, runErr)
		rootEstimates = append(rootEstimates, summary.Plan().Arguments()["EstimatedRows"])
		var metrics []metric
		collect(summary.Plan(), &metrics)
		operatorTree := formatPlan(summary.Plan(), 0)
		allOperatorTrees = append(allOperatorTrees, operatorTree)
		allOperatorSequences = append(allOperatorSequences, strings.Join(operatorSequence(summary.Plan()), " > "))
		allPlans = append(allPlans, summary.Plan())
		if len(metrics) == 0 {
			panic(fmt.Sprintf("%s EXPLAIN omitted DynamicLabelNodeLookup", engine.name))
		}
		for _, current := range metrics {
			if current.details != "n:$all(selector.label)" {
				panic(fmt.Sprintf("%s dynamic-label details=%v; want Neo4j's n:$all(selector.label)", engine.name, current.details))
			}
		}
		allMetrics = append(allMetrics, metrics)
		fmt.Printf("%s\n%s\n%v\n%s", engine.name, query, metrics, operatorTree)
		rowsResult, runErr := session.Run(ctx, query, nil)
		check("execute row-bound dynamic label query on %s: %v", engine.name, runErr)
		var rows [][]any
		for rowsResult.Next(ctx) {
			rows = append(rows, append([]any(nil), rowsResult.Record().Values...))
		}
		check("read row-bound dynamic label results on %s: %v", engine.name, rowsResult.Err())
		allRows = append(allRows, rows)
		fmt.Printf("%s result rows: %d\n", engine.name, len(rows))
		profileResult, runErr := session.Run(ctx, "PROFILE "+query, nil)
		check("PROFILE row-bound dynamic label query on %s: %v", engine.name, runErr)
		for profileResult.Next(ctx) {
			// Drain result records so the driver materializes the profiled plan.
		}
		check("read PROFILE results on %s: %v", engine.name, profileResult.Err())
		profileSummary, runErr := profileResult.Consume(ctx)
		check("consume PROFILE summary on %s: %v", engine.name, runErr)
		var profile []profileMetric
		collectProfile(profileSummary.Profile(), &profile)
		allProfiles = append(allProfiles, profile)
		fmt.Printf("%s PROFILE operators: %v\n", engine.name, profile)
		if runErr := session.Close(ctx); runErr != nil {
			check("close %s session: %v", engine.name, runErr)
		}
	}
	if !reflect.DeepEqual(rootEstimates[0], rootEstimates[1]) {
		panic(fmt.Sprintf("root estimates differ: Neo4j=%v GrafQLite=%v", rootEstimates[0], rootEstimates[1]))
	}
	if len(allMetrics[0]) == 0 || len(allMetrics[1]) == 0 ||
		!reflect.DeepEqual(allMetrics[0][0].estimate, allMetrics[1][0].estimate) {
		panic(fmt.Sprintf("dynamic lookup estimates differ: Neo4j=%v GrafQLite=%v", allMetrics[0], allMetrics[1]))
	}
	if !strings.Contains(allOperatorTrees[0], "Apply EstimatedRows=") ||
		!strings.Contains(allOperatorTrees[1], "Apply EstimatedRows=") {
		panic(fmt.Sprintf("row-bound dynamic-label plans must expose Apply: Neo4j=%s GrafQLite=%s", allOperatorTrees[0], allOperatorTrees[1]))
	}
	if allOperatorSequences[0] != allOperatorSequences[1] {
		panic(fmt.Sprintf("operator sequences differ: Neo4j=%s GrafQLite=%s", allOperatorSequences[0], allOperatorSequences[1]))
	}
	if err := assertPlanIdentifierParity(allPlans[0], allPlans[1]); err != nil {
		panic(err)
	}
	if !reflect.DeepEqual(allRows[0], allRows[1]) {
		panic(fmt.Sprintf("result rows differ: Neo4j=%#v GrafQLite=%#v", allRows[0], allRows[1]))
	}
	if err := assertProfileCounterParity(allProfiles[0], allProfiles[1]); err != nil {
		panic(err)
	}
	if projection != "count" {
		for _, metrics := range allMetrics {
			for _, current := range metrics {
				if !reflect.DeepEqual(current.estimate, rootEstimates[0]) {
					panic(fmt.Sprintf("%s estimate=%v differs from root estimate %v", current.operator, current.estimate, rootEstimates[0]))
				}
			}
		}
	}
	if allOperatorTrees[0] != allOperatorTrees[1] {
		panic(fmt.Sprintf("EXPLAIN plan trees differ:\nNeo4j:\n%sGrafQLite:\n%s", allOperatorTrees[0], allOperatorTrees[1]))
	}
	estimatedRows := rootEstimates[0]
	if projection == "count" {
		estimatedRows = allMetrics[0][0].estimate
	}
	fmt.Printf("DYNAMIC-LABEL RESULT AND ESTIMATE PARITY: PASS (nodeCount=%d resultRows=%d estimatedRows=%v)\n", nodeCount, len(allRows[0]), estimatedRows)
	compareFilteredProbe(ctx, neoDriver, neoDatabase, gqlDriver, "gql", labels, selectorCount)
	return 0
}

func compareFilteredProbe(ctx context.Context, neoDriver neo4j.DriverWithContext, neoDatabase string, gqlDriver neo4j.DriverWithContext, gqlDatabase string, labels []string, selectorCount int) {
	selectors := make([]string, 0, selectorCount+1)
	for _, label := range labels[:selectorCount] {
		selectors = append(selectors, fmt.Sprintf(`{label:"%s"}`, label))
	}
	query := fmt.Sprintf(`UNWIND [%s] AS selector
		MATCH (n:$(selector.label))
		WHERE n.id > 1 AND n.id2 > 1
		RETURN labels(n) AS labels, n.id AS id, n.id2 AS id2 ORDER BY labels, id, id2`, strings.Join(selectors, ", "))
	engines := []struct {
		name     string
		driver   neo4j.DriverWithContext
		database string
	}{{"Neo4j", neoDriver, neoDatabase}, {"GrafQLite standalone .gqlite", gqlDriver, gqlDatabase}}
	var sequences []string
	var plans []neo4j.Plan
	var rowsByEngine [][][]any
	var profiles [][]profileMetric
	var dynamicEstimates [][]any
	for _, engine := range engines {
		session := engine.driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: engine.database, AccessMode: neo4j.AccessModeWrite})
		result, err := session.Run(ctx, "EXPLAIN "+query, nil)
		check("EXPLAIN filtered row-bound query on %s: %v", engine.name, err)
		summary, err := result.Consume(ctx)
		check("consume filtered EXPLAIN on %s: %v", engine.name, err)
		plan := summary.Plan()
		plans = append(plans, plan)
		sequence := operatorSequence(plan)
		sequenceText := strings.Join(sequence, " > ")
		sequences = append(sequences, sequenceText)
		if !containsOperator(sequence, "Apply") || !containsOperator(sequence, "Filter") || !containsOperator(sequence, "DynamicLabelNodeLookup") {
			panic(fmt.Sprintf("%s filtered row-bound plan lacks Apply/Filter/DynamicLabelNodeLookup: %s", engine.name, sequenceText))
		}
		var metrics []metric
		collect(plan, &metrics)
		var estimates []any
		for _, current := range metrics {
			estimates = append(estimates, current.estimate)
		}
		dynamicEstimates = append(dynamicEstimates, estimates)
		result, err = session.Run(ctx, query, nil)
		check("execute filtered row-bound query on %s: %v", engine.name, err)
		var rows [][]any
		for result.Next(ctx) {
			rows = append(rows, append([]any(nil), result.Record().Values...))
		}
		check("read filtered row-bound query on %s: %v", engine.name, result.Err())
		rowsByEngine = append(rowsByEngine, rows)
		result, err = session.Run(ctx, "PROFILE "+query, nil)
		check("PROFILE filtered row-bound query on %s: %v", engine.name, err)
		for result.Next(ctx) {
		}
		check("read filtered PROFILE on %s: %v", engine.name, result.Err())
		profileSummary, err := result.Consume(ctx)
		check("consume filtered PROFILE on %s: %v", engine.name, err)
		var profile []profileMetric
		collectProfile(profileSummary.Profile(), &profile)
		profiles = append(profiles, profile)
		fmt.Printf("%s filtered row-bound rows=%d operators=%s PROFILE=%v\n", engine.name, len(rows), sequenceText, profile)
		check("close filtered %s session: %v", engine.name, session.Close(ctx))
	}
	if sequences[0] != sequences[1] {
		panic(fmt.Sprintf("filtered operator sequences differ: Neo4j=%s GrafQLite=%s", sequences[0], sequences[1]))
	}
	if err := assertPlanEstimateParity(plans[0], plans[1]); err != nil {
		panic(fmt.Sprintf("filtered %v", err))
	}
	if err := assertPlanIdentifierParity(plans[0], plans[1]); err != nil {
		panic(fmt.Sprintf("filtered %v", err))
	}
	neoFilter, gqlFilter := findPlanOperator(plans[0], "Filter"), findPlanOperator(plans[1], "Filter")
	if neoFilter == nil || gqlFilter == nil {
		panic("filtered row-bound plans omitted Filter")
	}
	neoFilterDetails := normalizeFilteredPlanDetails(fmt.Sprint(neoFilter.Arguments()["Details"]))
	gqlFilterDetails := normalizeFilteredPlanDetails(fmt.Sprint(gqlFilter.Arguments()["Details"]))
	if neoFilterDetails != gqlFilterDetails {
		panic(fmt.Sprintf("filtered Filter details differ: Neo4j=%q GrafQLite=%q", neoFilter.Arguments()["Details"], gqlFilter.Arguments()["Details"]))
	}
	if !reflect.DeepEqual(rowsByEngine[0], rowsByEngine[1]) {
		panic(fmt.Sprintf("filtered result rows differ: Neo4j=%#v GrafQLite=%#v", rowsByEngine[0], rowsByEngine[1]))
	}
	if !reflect.DeepEqual(dynamicEstimates[0], dynamicEstimates[1]) {
		panic(fmt.Sprintf("filtered dynamic-label estimates differ: Neo4j=%v GrafQLite=%v", dynamicEstimates[0], dynamicEstimates[1]))
	}
	if err := assertProfileCounterParity(profiles[0], profiles[1]); err != nil {
		panic(fmt.Sprintf("filtered query %v", err))
	}
	fmt.Printf("FILTERED DYNAMIC-LABEL RESULT, PLAN, ESTIMATE, AND PROFILE PARITY: PASS (resultRows=%d)\n", len(rowsByEngine[0]))
}

var filteredAutoParameter = regexp.MustCompile(`> (?:\$autoint_\d+|1)`)

func normalizeFilteredPlanDetails(details string) string {
	details = strings.TrimSuffix(strings.TrimPrefix(details, "("), ")")
	return filteredAutoParameter.ReplaceAllString(details, "> ?")
}

func findPlanOperator(plan neo4j.Plan, operator string) neo4j.Plan {
	if strings.Split(plan.Operator(), "@")[0] == operator {
		return plan
	}
	for _, child := range plan.Children() {
		if found := findPlanOperator(child, operator); found != nil {
			return found
		}
	}
	return nil
}

func containsOperator(sequence []string, wanted string) bool {
	for _, operator := range sequence {
		if operator == wanted {
			return true
		}
	}
	return false
}

func assertPlanIdentifierParity(neo, gql neo4j.Plan) error {
	neoOperator, gqlOperator := strings.Split(neo.Operator(), "@")[0], strings.Split(gql.Operator(), "@")[0]
	if neoOperator != gqlOperator {
		return fmt.Errorf("plan operators differ while comparing identifiers: Neo4j=%s GrafQLite=%s", neoOperator, gqlOperator)
	}
	neoIdentifiers, gqlIdentifiers := append([]string(nil), neo.Identifiers()...), append([]string(nil), gql.Identifiers()...)
	sort.Strings(neoIdentifiers)
	sort.Strings(gqlIdentifiers)
	if !reflect.DeepEqual(neoIdentifiers, gqlIdentifiers) {
		return fmt.Errorf("%s identifiers differ: Neo4j=%v GrafQLite=%v", neoOperator, neo.Identifiers(), gql.Identifiers())
	}
	if neoOperator == "ProduceResults" && !reflect.DeepEqual(neo.Arguments()["Details"], gql.Arguments()["Details"]) {
		return fmt.Errorf("ProduceResults details differ: Neo4j=%v GrafQLite=%v", neo.Arguments()["Details"], gql.Arguments()["Details"])
	}
	neoChildren, gqlChildren := neo.Children(), gql.Children()
	if len(neoChildren) != len(gqlChildren) {
		return fmt.Errorf("%s child count differs while comparing identifiers: Neo4j=%d GrafQLite=%d", neoOperator, len(neoChildren), len(gqlChildren))
	}
	for index := range neoChildren {
		if err := assertPlanIdentifierParity(neoChildren[index], gqlChildren[index]); err != nil {
			return err
		}
	}
	return nil
}

func assertPlanEstimateParity(neo, gql neo4j.Plan) error {
	neoOperator, gqlOperator := strings.Split(neo.Operator(), "@")[0], strings.Split(gql.Operator(), "@")[0]
	if neoOperator != gqlOperator {
		return fmt.Errorf("plan operators differ while comparing estimates: Neo4j=%s GrafQLite=%s", neoOperator, gqlOperator)
	}
	neoEstimate, neoOK := neo.Arguments()["EstimatedRows"].(float64)
	gqlEstimate, gqlOK := gql.Arguments()["EstimatedRows"].(float64)
	if neoOK != gqlOK || neoOK && math.Abs(neoEstimate-gqlEstimate) > 1e-9*math.Max(1, math.Max(math.Abs(neoEstimate), math.Abs(gqlEstimate))) {
		return fmt.Errorf("%s estimated rows differ: Neo4j=%v GrafQLite=%v", neoOperator, neo.Arguments()["EstimatedRows"], gql.Arguments()["EstimatedRows"])
	}
	neoChildren, gqlChildren := neo.Children(), gql.Children()
	if len(neoChildren) != len(gqlChildren) {
		return fmt.Errorf("%s child count differs while comparing estimates: Neo4j=%d GrafQLite=%d", neoOperator, len(neoChildren), len(gqlChildren))
	}
	for index := range neoChildren {
		if err := assertPlanEstimateParity(neoChildren[index], gqlChildren[index]); err != nil {
			return err
		}
	}
	return nil
}

func assertProfileCounterParity(neo, gql []profileMetric) error {
	byOperator := func(metrics []profileMetric) map[string]profileMetric {
		out := make(map[string]profileMetric, len(metrics))
		for _, metric := range metrics {
			out[metric.operator] = metric
		}
		return out
	}
	neoByOperator, gqlByOperator := byOperator(neo), byOperator(gql)
	for operator, neoMetric := range neoByOperator {
		gqlMetric, ok := gqlByOperator[operator]
		if !ok {
			return fmt.Errorf("GrafQLite PROFILE omitted Neo4j operator %s", operator)
		}
		if neoMetric.rows != gqlMetric.rows || neoMetric.dbHits != gqlMetric.dbHits {
			return fmt.Errorf("PROFILE %s differs: Neo4j rows/dbHits=%d/%d GrafQLite=%d/%d", operator, neoMetric.rows, neoMetric.dbHits, gqlMetric.rows, gqlMetric.dbHits)
		}
	}
	for operator := range gqlByOperator {
		if _, ok := neoByOperator[operator]; !ok {
			return fmt.Errorf("Neo4j PROFILE omitted GrafQLite operator %s", operator)
		}
	}
	return nil
}

func dropDatabase(ctx context.Context, driver neo4j.DriverWithContext, database string) error {
	system := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "system", AccessMode: neo4j.AccessModeWrite})
	defer system.Close(ctx)
	quoted := strings.ReplaceAll(database, "`", "``")
	result, err := system.Run(ctx, "DROP DATABASE `"+quoted+"` WAIT", nil)
	if err != nil {
		return err
	}
	_, err = result.Consume(ctx)
	return err
}

func collect(plan neo4j.Plan, out *[]metric) {
	operator := strings.Split(plan.Operator(), "@")[0]
	if operator == "DynamicLabelNodeLookup" {
		args := plan.Arguments()
		*out = append(*out, metric{operator: operator, estimate: args["EstimatedRows"], details: args["Details"]})
	}
	for _, child := range plan.Children() {
		collect(child, out)
	}
}

func formatPlan(plan neo4j.Plan, depth int) string {
	operator := strings.Split(plan.Operator(), "@")[0]
	line := fmt.Sprintf("%s%s EstimatedRows=%v Identifiers=%v Details=%v\n", strings.Repeat("  ", depth), operator, plan.Arguments()["EstimatedRows"], plan.Identifiers(), plan.Arguments()["Details"])
	for _, child := range plan.Children() {
		line += formatPlan(child, depth+1)
	}
	return line
}

func operatorSequence(plan neo4j.Plan) []string {
	sequence := []string{strings.Split(plan.Operator(), "@")[0]}
	for _, child := range plan.Children() {
		sequence = append(sequence, operatorSequence(child)...)
	}
	return sequence
}

func collectProfile(plan neo4j.ProfiledPlan, out *[]profileMetric) {
	operator := strings.Split(plan.Operator(), "@")[0]
	*out = append(*out, profileMetric{operator: operator, rows: plan.Records(), dbHits: plan.DbHits()})
	for _, child := range plan.Children() {
		collectProfile(child, out)
	}
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func check(format string, args ...any) {
	if len(args) == 0 {
		return
	}
	if err, ok := args[len(args)-1].(error); ok && err != nil {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
		panic(fmt.Sprintf(format, args...))
	}
}
