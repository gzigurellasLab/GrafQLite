// Command planner_label_subtraction_profile compares one PROFILE label
// subtraction shape over Bolt using an isolated standalone GrafQLite file.
package main

import (
	"context"
	"fmt"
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
	operator      string
	estimatedRows any
	rows          int64
	dbHits        int64
	details       string
}

type result struct {
	rows      [][]any
	operators []operatorMetric
}

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	password := env("NEO4J_PASSWORD", "password")
	neo, err := neo4j.NewDriverWithContext(env("NEO4J_URI", "bolt://127.0.0.1:17688"), neo4j.BasicAuth(env("NEO4J_USER", "neo4j"), password, ""))
	check(err)
	defer neo.Close(ctx)
	check(neo.VerifyConnectivity(ctx))
	neoDatabase := os.Getenv("NEO4J_DATABASE")
	if neoDatabase == "" {
		neoDatabase = "gqlite-label-subtract-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
		defer dropDisposableDatabase(ctx, neo, neoDatabase)
		createDisposableDatabase(ctx, neo, neoDatabase)
	}

	temp, err := os.MkdirTemp("", "gqlite-label-subtraction-profile-")
	check(err)
	defer os.RemoveAll(temp)
	database, err := db.OpenSingleFile(filepath.Join(temp, "profile.gqlite"))
	check(err)
	defer database.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	check(err)
	defer listener.Close()
	server := boltserver.NewServerWithAuth(database, "GrafQLite 1.0", "neo4j", password)
	go func() { _ = server.Serve(listener) }()
	gql, err := neo4j.NewDriverWithContext("bolt://"+listener.Addr().String(), neo4j.BasicAuth("neo4j", password, ""))
	check(err)
	defer gql.Close(ctx)
	check(gql.VerifyConnectivity(ctx))

	suffix := fmt.Sprintf("%x", time.Now().UnixNano())
	aLabel, bLabel := "ProfileSubtractA_"+suffix, "ProfileSubtractB_"+suffix
	engines := []struct {
		name     string
		driver   neo4j.DriverWithContext
		database string
	}{{"Neo4j", neo, neoDatabase}, {"GrafQLite", gql, "gql"}}
	fixture := []string{
		fmt.Sprintf("UNWIND range(1, 100) AS i CREATE (:%s:%s {id: i, name: 'common'})", aLabel, bLabel),
		fmt.Sprintf("UNWIND range(1, 400) AS i CREATE (:%s {id: i + 100, name: 'common'})", aLabel),
		fmt.Sprintf("UNWIND range(1, 200) AS i CREATE (:%s {id: i + 500, name: 'common'})", bLabel),
		fmt.Sprintf("UNWIND range(1, 300) AS i CREATE (:%s {id: i + 700, name: 'common'})", "ProfileSubtractOther_"+suffix),
	}
	queries := []string{
		fmt.Sprintf("MATCH (n) WHERE NOT n:%s AND n:%s AND n.id = 501 RETURN count(n) AS count", aLabel, bLabel),
		fmt.Sprintf("MATCH (n) WHERE n:%s AND n.id = 501 RETURN count(n) AS count", aLabel),
		fmt.Sprintf("MATCH (n) WHERE NOT n:%s AND n.id = 501 RETURN count(n) AS count", aLabel),
		fmt.Sprintf("MATCH (n) WHERE (n:%s OR n:%s) AND n.id = 501 RETURN count(n) AS count", aLabel, bLabel),
		fmt.Sprintf("MATCH (n) WHERE n:%s OR n.id = 501 RETURN count(n) AS count", aLabel),
		fmt.Sprintf("MATCH (n) WHERE NOT n:%s AND n:%s AND n.id > 501 RETURN count(n) AS count", aLabel, bLabel),
		fmt.Sprintf("MATCH (n) WHERE NOT n:%s AND n:%s AND n.id <> 501 RETURN count(n) AS count", aLabel, bLabel),
		fmt.Sprintf("MATCH (n) WHERE NOT n:%s AND n:%s AND NOT (n.id IN [501, 502]) RETURN count(n) AS count", aLabel, bLabel),
		fmt.Sprintf("MATCH (n) WHERE NOT n:%s AND n:%s AND (n.id IN [501, 502] OR n.id = 503) RETURN count(n) AS count", aLabel, bLabel),
		fmt.Sprintf("MATCH (n) WHERE NOT n:%s AND n:%s AND n.id IN [501, 502] AND n.id > 501 RETURN count(n) AS count", aLabel, bLabel),
		fmt.Sprintf("MATCH (n) WHERE NOT n:%s AND n:%s AND n.name STARTS WITH 'co' RETURN count(n) AS count", aLabel, bLabel),
		fmt.Sprintf("MATCH (n) WHERE NOT n:%s AND n:%s AND n.name ENDS WITH 'on' RETURN count(n) AS count", aLabel, bLabel),
		fmt.Sprintf("MATCH (n) WHERE NOT n:%s AND n:%s AND n.name CONTAINS 'omm' RETURN count(n) AS count", aLabel, bLabel),
	}
	queryParams := make(map[string]map[string]any)
	for listSize := 1; listSize <= 5; listSize++ {
		values := make([]string, listSize)
		for index := range values {
			values[index] = fmt.Sprint(501 + index)
		}
		queries = append(queries, fmt.Sprintf(
			"MATCH (n) WHERE NOT n:%s AND n:%s AND n.id IN [%s] RETURN count(n) AS count",
			aLabel, bLabel, strings.Join(values, ", "),
		))
	}
	for _, listSize := range []int{1, 2, 5} {
		values := make([]any, listSize)
		for index := range values {
			values[index] = int64(501 + index)
		}
		parameter := fmt.Sprintf("ids%d", listSize)
		query := fmt.Sprintf("MATCH (n) WHERE NOT n:%s AND n:%s AND n.id IN $%s RETURN count(n) AS count", aLabel, bLabel, parameter)
		queries = append(queries, query)
		queryParams[query] = map[string]any{parameter: values}
	}
	for _, listSize := range []int{1, 2, 5} {
		values := make([]any, listSize)
		for index := range values {
			values[index] = int64(501 + index)
		}
		parameter := fmt.Sprintf("inlineIds%d", listSize)
		query := fmt.Sprintf("MATCH (n:%s WHERE n.id IN $%s) RETURN count(n) AS count", bLabel, parameter)
		queries = append(queries, query)
		queryParams[query] = map[string]any{parameter: values}
	}
	results := make([][]result, 0, len(engines))
	for _, engine := range engines {
		session := engine.driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: engine.database, AccessMode: neo4j.AccessModeWrite})
		for _, statement := range fixture {
			res, runErr := session.Run(ctx, statement, nil)
			check(runErr)
			_, runErr = res.Consume(ctx)
			check(runErr)
		}
		engineResults := make([]result, 0, len(queries))
		for _, query := range queries {
			res, runErr := session.Run(ctx, "PROFILE "+query, queryParams[query])
			check(runErr)
			current := result{}
			for res.Next(ctx) {
				current.rows = append(current.rows, append([]any(nil), res.Record().Values...))
			}
			check(res.Err())
			summary, runErr := res.Consume(ctx)
			check(runErr)
			collect(summary.Profile(), &current.operators)
			engineResults = append(engineResults, current)
			fmt.Printf("%s PROFILE %s\n  rows=%v\n  operators=%v\n", engine.name, query, current.rows, current.operators)
		}
		check(session.Close(ctx))
		results = append(results, engineResults)
	}
	cleanupNeoFixture(ctx, neo, neoDatabase, aLabel, bLabel, "ProfileSubtractOther_"+suffix)
	for index, query := range queries {
		neoResult, gqlResult := results[0][index], results[1][index]
		property := "n.id"
		if strings.Contains(query, "n.name") {
			property = "n.name"
		}
		if !reflect.DeepEqual(neoResult.rows, gqlResult.rows) || !sameOperatorMetrics(neoResult.operators, gqlResult.operators) ||
			!hasResidualPropertyFilter(neoResult.operators, property) || !hasResidualPropertyFilter(gqlResult.operators, property) {
			panic(fmt.Sprintf("PROFILE mismatch for %s\nNeo4j:    %#v\nGrafQLite: %#v", query, neoResult, gqlResult))
		}
	}
	fmt.Printf("LABEL/PROPERTY RESIDUAL PROFILE PARITY: PASS (%d queries; rows, estimates, operator order, and dbHits)\n", len(queries))
}

func createDisposableDatabase(ctx context.Context, driver neo4j.DriverWithContext, database string) {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "system", AccessMode: neo4j.AccessModeWrite})
	defer session.Close(ctx)
	result, err := session.Run(ctx, "CREATE DATABASE `"+database+"` WAIT", nil)
	check(err)
	_, err = result.Consume(ctx)
	check(err)
}

func dropDisposableDatabase(ctx context.Context, driver neo4j.DriverWithContext, database string) {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "system", AccessMode: neo4j.AccessModeWrite})
	defer session.Close(ctx)
	result, err := session.Run(ctx, "DROP DATABASE `"+database+"` IF EXISTS WAIT", nil)
	check(err)
	_, err = result.Consume(ctx)
	check(err)
}

func hasResidualPropertyFilter(operators []operatorMetric, property string) bool {
	for _, metric := range operators {
		if metric.operator != "Filter" {
			continue
		}
		return strings.Contains(metric.details, property)
	}
	return false
}

func sameOperatorMetrics(left, right []operatorMetric) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index].operator != right[index].operator || !reflect.DeepEqual(left[index].estimatedRows, right[index].estimatedRows) || left[index].rows != right[index].rows || left[index].dbHits != right[index].dbHits {
			return false
		}
	}
	return true
}

func cleanupNeoFixture(ctx context.Context, driver neo4j.DriverWithContext, database string, labels ...string) {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database, AccessMode: neo4j.AccessModeWrite})
	defer session.Close(ctx)
	for _, label := range labels {
		result, err := session.Run(ctx, fmt.Sprintf("MATCH (n:%s) DETACH DELETE n", label), nil)
		check(err)
		_, err = result.Consume(ctx)
		check(err)
	}
}

func collect(plan neo4j.ProfiledPlan, output *[]operatorMetric) {
	operator := strings.Split(plan.Operator(), "@")[0]
	args := plan.Arguments()
	estimatedRows := args["EstimatedRows"]
	details, _ := args["Details"].(string)
	*output = append(*output, operatorMetric{operator: operator, estimatedRows: estimatedRows, rows: plan.Records(), dbHits: plan.DbHits(), details: details})
	for _, child := range plan.Children() {
		collect(child, output)
	}
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}
