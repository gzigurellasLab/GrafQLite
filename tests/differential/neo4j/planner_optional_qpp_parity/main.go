// planner_optional_qpp_parity compares OPTIONAL quantified-path hash-join
// PROFILE output against Neo4j while GrafQLite uses one disposable .gqlite file.
package main

import (
	"context"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

type operatorMetric struct {
	operator  string
	arguments map[string]any
	rows      int64
	dbHits    int64
}

type result struct {
	rows    [][]any
	profile []operatorMetric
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

	neoURI := env("NEO4J_URI", "bolt://127.0.0.1:17688")
	user, password := env("NEO4J_USER", "neo4j"), env("NEO4J_PASSWORD", "password")
	neoDriver, err := neo4j.NewDriverWithContext(neoURI, neo4j.BasicAuth(user, password, ""))
	check(err)
	defer neoDriver.Close(ctx)
	if cleanupDatabase := os.Getenv("QPP_CLEANUP_NEO4J_DATABASE"); cleanupDatabase != "" {
		check(dropNeo4jDatabase(ctx, neoDriver, cleanupDatabase))
		return 0
	}
	neoDatabase := env("NEO4J_DATABASE", "neo4j")
	if fixtureSuffix := os.Getenv("QPP_INSPECT_FIXTURE_SUFFIX"); fixtureSuffix != "" {
		check(validateFixtureSuffix(fixtureSuffix))
		check(inspectNeo4jFixtures(ctx, neoDriver, neoDatabase, fixtureSuffix))
		return 0
	}
	if os.Getenv("QPP_FRESH_NEO4J_DATABASE") != "0" {
		neoDatabase = "gqlite-qpp-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
		system := neoDriver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "system", AccessMode: neo4j.AccessModeWrite})
		created, createErr := system.Run(ctx, "CREATE DATABASE `"+neoDatabase+"` WAIT", nil)
		if createErr == nil {
			_, createErr = created.Consume(ctx)
		}
		check(createErr)
		defer func() {
			if dropErr := dropNeo4jDatabase(ctx, neoDriver, neoDatabase); dropErr != nil {
				fmt.Fprintf(os.Stderr, "cleanup DROP DATABASE %s: %v\n", neoDatabase, dropErr)
			}
		}()
		check(system.Close(ctx))
	}
	ignorePageCache := ignorePhysicalPageCacheCounters()

	tempDir, err := os.MkdirTemp("", "gqlite-optional-qpp-")
	check(err)
	defer os.RemoveAll(tempDir)
	database, err := db.OpenSingleFile(filepath.Join(tempDir, "planner.gqlite"))
	check(err)
	defer database.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	check(err)
	defer listener.Close()
	server := boltserver.NewServerWithAuth(database, "GrafQLite 1.0", "neo4j", password)
	go func() { _ = server.Serve(listener) }()
	gqlDriver, err := neo4j.NewDriverWithContext("bolt://"+listener.Addr().String(), neo4j.BasicAuth("neo4j", password, ""))
	check(err)
	defer gqlDriver.Close(ctx)

	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	person, edge := "QPPPerson_"+suffix, "QPPEdge_"+suffix
	source, target := "QPPSource_"+suffix, "QPPTarget_"+suffix
	defer func() {
		if cleanupErr := cleanupNeo4jFixtures(ctx, neoDriver, neoDatabase, suffix); cleanupErr != nil {
			fmt.Fprintf(os.Stderr, "cleanup QPP fixture %s: %v\n", suffix, cleanupErr)
		}
	}()
	sameLabelFixtures := []string{
		fmt.Sprintf("CREATE (a:%s {name:'a'}), (b:%s {name:'b'}), (c:%s {name:'c'}), (d:%s {name:'d'})", person, person, person, person),
		fmt.Sprintf("MATCH (a:%s {name:'a'}), (b:%s {name:'b'}), (c:%s {name:'c'}), (d:%s {name:'d'}) CREATE (a)-[:%s]->(b), (a)-[:%s]->(c), (b)-[:%s]->(d), (c)-[:%s]->(d)", person, person, person, person, edge, edge, edge, edge),
	}
	distinctLabelFixtures := []string{
		fmt.Sprintf("CREATE (a:%s {name:'source-a'}), (b:%s {name:'source-b'}), (c:%s {name:'target-a'}), (d:%s {name:'target-b'}), (e:%s {name:'target-c'})", source, source, target, target, target),
		fmt.Sprintf("MATCH (a:%s {name:'source-a'}), (b:%s {name:'source-b'}), (c:%s {name:'target-a'}), (d:%s {name:'target-b'}), (e:%s {name:'target-c'}) CREATE (a)-[:%s]->(c), (c)-[:%s]->(d), (b)-[:%s]->(d), (d)-[:%s]->(e)", source, source, target, target, target, edge, edge, edge, edge),
	}
	sameLabelQueries := []string{
		fmt.Sprintf("MATCH (s:%s) OPTIONAL MATCH (s:%s)-[r:%s]->{1,2}(e:%s) USING JOIN ON s RETURN s.name, e.name, size(r) ORDER BY s.name, e.name", person, person, edge, person),
		fmt.Sprintf("MATCH (e:%s) OPTIONAL MATCH (s:%s)-[r:%s]->{1,2}(e:%s) USING JOIN ON e RETURN e.name, s.name, size(r) ORDER BY e.name, s.name", person, person, edge, person),
	}
	distinctLabelQueries := []string{
		fmt.Sprintf("MATCH (e:%s) OPTIONAL MATCH (s:%s)-[r:%s]->{1,2}(e:%s) USING JOIN ON e RETURN e.name, s.name, size(r) ORDER BY e.name, s.name", target, source, edge, target),
	}
	multiGroupRoot := "QPPMultiGroupRoot_" + suffix
	multiGroupPrefix := "QPPMultiGroupPrefix_" + suffix
	multiGroupStart := "QPPMultiGroupStart_" + suffix
	multiGroupMiddle := "QPPMultiGroupMiddle_" + suffix
	multiGroupEnd := "QPPMultiGroupEnd_" + suffix
	multiGroupPrefixRel := "QPPMultiGroupPrefixRel_" + suffix
	multiGroupPrefixRel2 := "QPPMultiGroupPrefixRel2_" + suffix
	multiGroupRel := "QPPMultiGroupRel_" + suffix
	multiGroupRel2 := "QPPMultiGroupRel2_" + suffix
	multiGroupFixtures := []string{
		fmt.Sprintf("CREATE (root:%s {enabled:true})-[:%s {weight:1}]->(:%s)-[:%s {weight:1}]->(:%s {name:'matched', enabled:true})-[:%s]->(:%s {name:'middle'})-[:%s]->(:%s {name:'target'}), (:%s {name:'unmatched'})",
			multiGroupRoot, multiGroupPrefixRel, multiGroupPrefix, multiGroupPrefixRel2, multiGroupStart, multiGroupRel, multiGroupMiddle, multiGroupRel2, multiGroupEnd, multiGroupStart),
	}
	multiGroupQueries := []string{
		fmt.Sprintf("MATCH (s:%s), (e:%s) OPTIONAL MATCH (s:%s)-[:%s]->(m:%s)-[:%s]->(e:%s) USING JOIN ON s, e RETURN s.name, e.name, m.name ORDER BY s.name, e.name, m.name",
			multiGroupStart, multiGroupEnd, multiGroupStart, multiGroupRel, multiGroupMiddle, multiGroupRel2, multiGroupEnd),
	}
	var fixtures, queries []string
	switch env("QPP_PROFILE_CASE", "same_label") {
	case "same_label":
		fixtures, queries = sameLabelFixtures, sameLabelQueries
	case "distinct_labels":
		fixtures, queries = distinctLabelFixtures, distinctLabelQueries
	case "multi_key":
		fixtures, queries = multiGroupFixtures, multiGroupQueries
	default:
		panic("QPP_PROFILE_CASE must be same_label, distinct_labels, or multi_key")
	}
	engines := []struct {
		name     string
		driver   neo4j.DriverWithContext
		database string
	}{{"Neo4j", neoDriver, neoDatabase}, {"GrafQLite", gqlDriver, "gql"}}
	all := make([][]result, len(engines))
	for engineIndex, engine := range engines {
		session := engine.driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: engine.database, AccessMode: neo4j.AccessModeWrite})
		for _, fixture := range fixtures {
			runFixture(ctx, session, fixture)
		}
		for queryIndex, query := range queries {
			all[engineIndex] = append(all[engineIndex], runProfile(ctx, session, query))
			fmt.Printf("%s PROFILE %d: %s\n  rows=%v\n  operators=%v\n", engine.name, queryIndex+1, query, all[engineIndex][queryIndex].rows, all[engineIndex][queryIndex].profile)
		}
		check(session.Close(ctx))
	}
	for index, query := range queries {
		if !sameResult(all[0][index], all[1][index], ignorePageCache) {
			describeProfileMismatch(all[0][index], all[1][index], ignorePageCache)
			fmt.Fprintf(os.Stderr, "PROFILE MISMATCH for %s\nNeo4j:    %#v\nGrafQLite: %#v\n", query, all[0][index], all[1][index])
			exitCode = 1
			break
		}
	}
	if exitCode == 0 {
		if ignorePageCache {
			fmt.Println("OPTIONAL QPP LOGICAL PROFILE PARITY: PASS (physical page-cache counters excluded)")
		} else {
			fmt.Println("OPTIONAL QPP PROFILE PARITY: PASS")
		}
	}
	return exitCode
}

func dropNeo4jDatabase(ctx context.Context, driver neo4j.DriverWithContext, database string) error {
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

func cleanupNeo4jFixtures(ctx context.Context, driver neo4j.DriverWithContext, database, suffix string) error {
	if err := validateFixtureSuffix(suffix); err != nil {
		return err
	}
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database, AccessMode: neo4j.AccessModeWrite})
	defer session.Close(ctx)
	result, err := session.Run(ctx,
		"MATCH (n) WHERE any(label IN labels(n) WHERE label ENDS WITH $suffix) DETACH DELETE n",
		map[string]any{"suffix": "_" + suffix},
	)
	if err != nil {
		return err
	}
	_, err = result.Consume(ctx)
	return err
}

func inspectNeo4jFixtures(ctx context.Context, driver neo4j.DriverWithContext, database, suffix string) error {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database, AccessMode: neo4j.AccessModeRead})
	defer session.Close(ctx)
	result, err := session.Run(ctx,
		"OPTIONAL MATCH (n) WHERE any(label IN labels(n) WHERE label ENDS WITH $suffix) "+
			"RETURN count(n) AS nodes, collect(DISTINCT labels(n)) AS labels",
		map[string]any{"suffix": "_" + suffix},
	)
	if err != nil {
		return err
	}
	for result.Next(ctx) {
		record := result.Record()
		fmt.Printf("QPP fixture inspection database=%s suffix=%s nodes=%v labels=%v\n", database, suffix,
			record.Values[0], record.Values[1])
	}
	if err := result.Err(); err != nil {
		return err
	}
	result, err = session.Run(ctx,
		"MATCH ()-[r]->() WHERE type(r) ENDS WITH $suffix "+
			"RETURN count(r) AS relationships, collect(DISTINCT type(r)) AS types",
		map[string]any{"suffix": "_" + suffix},
	)
	if err != nil {
		return err
	}
	for result.Next(ctx) {
		record := result.Record()
		fmt.Printf("QPP relationship inspection database=%s suffix=%s relationships=%v types=%v\n", database, suffix,
			record.Values[0], record.Values[1])
	}
	return result.Err()
}

func validateFixtureSuffix(suffix string) error {
	if len(suffix) != 12 {
		return fmt.Errorf("invalid QPP fixture suffix %q", suffix)
	}
	for _, char := range suffix {
		if char < '0' || char > '9' && char < 'a' || char > 'f' {
			return fmt.Errorf("invalid QPP fixture suffix %q", suffix)
		}
	}
	return nil
}

func describeProfileMismatch(left, right result, ignorePageCache bool) {
	if !reflect.DeepEqual(left.rows, right.rows) {
		fmt.Fprintf(os.Stderr, "row mismatch: Neo4j=%#v GrafQLite=%#v\n", left.rows, right.rows)
	}
	for index := 0; index < len(left.profile) && index < len(right.profile); index++ {
		neo, gql := left.profile[index], right.profile[index]
		if neo.operator != gql.operator {
			fmt.Fprintf(os.Stderr, "operator[%d] mismatch: Neo4j=%s GrafQLite=%s\n", index, neo.operator, gql.operator)
			continue
		}
		for _, key := range []string{"Id", "Rows", "DbHits", "EstimatedRows", "PageCacheHits", "PageCacheMisses"} {
			if ignorePageCache && (key == "PageCacheHits" || key == "PageCacheMisses") {
				continue
			}
			if key == "EstimatedRows" {
				neoRows, neoOK := numericEstimate(neo.arguments[key])
				gqlRows, gqlOK := numericEstimate(gql.arguments[key])
				if !neoOK || !gqlOK || math.Abs(neoRows-gqlRows) > 0.0005 {
					fmt.Fprintf(os.Stderr, "operator[%d] %s estimate mismatch: Neo4j=%#v GrafQLite=%#v\n", index, neo.operator, neo.arguments[key], gql.arguments[key])
				}
				continue
			}
			if !reflect.DeepEqual(neo.arguments[key], gql.arguments[key]) {
				fmt.Fprintf(os.Stderr, "operator[%d] %s %s mismatch: Neo4j=%#v GrafQLite=%#v\n", index, neo.operator, key, neo.arguments[key], gql.arguments[key])
			}
		}
		if neo.operator == "Sort" && !sameSortArguments(neo.arguments, gql.arguments) {
			fmt.Fprintf(os.Stderr, "Sort arguments mismatch: Neo4j Order=%#v Details=%#v GrafQLite Order=%#v Details=%#v\n", neo.arguments["Order"], neo.arguments["Details"], gql.arguments["Order"], gql.arguments["Details"])
		}
		if !reflect.DeepEqual(neo.arguments["Details"], gql.arguments["Details"]) {
			fmt.Fprintf(os.Stderr, "operator[%d] %s Details mismatch: Neo4j=%#v GrafQLite=%#v\n", index, neo.operator, neo.arguments["Details"], gql.arguments["Details"])
		}
	}
}

func sameResult(left, right result, ignorePageCache bool) bool {
	if !reflect.DeepEqual(left.rows, right.rows) || len(left.profile) != len(right.profile) {
		return false
	}
	for index := range left.profile {
		if left.profile[index].operator != right.profile[index].operator ||
			left.profile[index].rows != right.profile[index].rows ||
			left.profile[index].dbHits != right.profile[index].dbHits ||
			!sameProfileCounters(left.profile[index].arguments, right.profile[index].arguments, ignorePageCache) ||
			left.profile[index].operator == "Sort" && !sameSortArguments(left.profile[index].arguments, right.profile[index].arguments) {
			return false
		}
	}
	return sameProfileDetails(left.profile, right.profile)
}

func sameProfileDetails(left, right []operatorMetric) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index].operator != right[index].operator ||
			!reflect.DeepEqual(left[index].arguments["Details"], right[index].arguments["Details"]) {
			return false
		}
	}
	return true
}

func sameSortArguments(left, right map[string]any) bool {
	return reflect.DeepEqual(left["Order"], right["Order"]) && reflect.DeepEqual(left["Details"], right["Details"])
}

func sameProfileCounters(left, right map[string]any, ignorePageCache bool) bool {
	for _, key := range []string{"Id", "Rows", "DbHits", "EstimatedRows", "PageCacheHits", "PageCacheMisses"} {
		if ignorePageCache && (key == "PageCacheHits" || key == "PageCacheMisses") {
			continue
		}
		leftValue, leftOK := left[key]
		rightValue, rightOK := right[key]
		if !leftOK || !rightOK {
			return false
		}
		if key == "EstimatedRows" {
			leftRows, leftNumeric := numericEstimate(leftValue)
			rightRows, rightNumeric := numericEstimate(rightValue)
			// Neo4j's PROFILE wire plan rounds estimates to three decimal
			// places; compare within half of that least significant unit.
			if !leftNumeric || !rightNumeric || math.Abs(leftRows-rightRows) > 0.0005 {
				return false
			}
			continue
		}
		if !reflect.DeepEqual(leftValue, rightValue) {
			return false
		}
	}
	return true
}

func numericEstimate(value any) (float64, bool) {
	switch number := value.(type) {
	case float64:
		return number, true
	case int64:
		return float64(number), true
	default:
		return 0, false
	}
}

func runFixture(ctx context.Context, session neo4j.SessionWithContext, query string) {
	result, err := session.Run(ctx, query, nil)
	check(err)
	_, err = result.Consume(ctx)
	check(err)
}

func runProfile(ctx context.Context, session neo4j.SessionWithContext, query string) result {
	stream, err := session.Run(ctx, "PROFILE "+query, nil)
	check(err)
	var output result
	for stream.Next(ctx) {
		output.rows = append(output.rows, stream.Record().Values)
	}
	check(stream.Err())
	summary, err := stream.Consume(ctx)
	check(err)
	collectProfile(summary.Profile(), &output.profile)
	return output
}

func collectProfile(plan neo4j.ProfiledPlan, output *[]operatorMetric) {
	arguments := plan.Arguments()
	selected := make(map[string]any)
	for _, key := range []string{"Id", "Details", "Order", "EstimatedRows", "Rows", "DbHits", "PageCacheHits", "PageCacheMisses", "Memory"} {
		if value, ok := arguments[key]; ok {
			selected[key] = value
		}
	}
	*output = append(*output, operatorMetric{operator: strings.Split(plan.Operator(), "@")[0], arguments: selected, rows: plan.Records(), dbHits: plan.DbHits()})
	for _, child := range plan.Children() {
		collectProfile(child, output)
	}
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func ignorePhysicalPageCacheCounters() bool {
	value, configured := os.LookupEnv("QPP_IGNORE_PAGE_CACHE")
	if !configured || value == "" {
		return true
	}
	return value != "0" && !strings.EqualFold(value, "false")
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}
