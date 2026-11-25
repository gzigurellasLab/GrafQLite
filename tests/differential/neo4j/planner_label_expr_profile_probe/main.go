package main

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strings"

	"github.com/google/uuid"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

type metric struct {
	operator string
	rows     int64
	hits     int64
}

func main() {
	ctx := context.Background()
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	labels := []string{
		"PlannerLabelA_" + suffix,
		"PlannerLabelB_" + suffix,
		"PlannerLabelC_" + suffix,
		"PlannerOptionalJoinTarget_" + suffix,
	}
	relationshipType := "PlannerOptionalJoinR_" + suffix
	fixture := []string{
		fmt.Sprintf("UNWIND range(1,20) AS i CREATE (:%s:%s {id: i})", labels[0], labels[1]),
		fmt.Sprintf("UNWIND range(1,30) AS i CREATE (:%s {id: 20 + i})", labels[0]),
		fmt.Sprintf("UNWIND range(1,20) AS i CREATE (:%s {id: 50 + i})", labels[1]),
		fmt.Sprintf("UNWIND range(1,30) AS i CREATE (:%s {id: 70 + i})", labels[2]),
		fmt.Sprintf("UNWIND range(1,5) AS i MATCH (a:%s {id: i}) CREATE (a)-[:%s]->(:%s {id: i})", labels[0], relationshipType, labels[3]),
	}
	queries := []string{
		fmt.Sprintf("MATCH (n:%s|%s) RETURN n.id", labels[0], labels[1]),
		fmt.Sprintf("MATCH (n:%s&%s) RETURN n.id", labels[0], labels[1]),
		fmt.Sprintf("MATCH (n:%s&%s) RETURN n", labels[0], labels[1]),
		fmt.Sprintf("MATCH (n:%s&%s) RETURN count(n)", labels[0], labels[1]),
		fmt.Sprintf("MATCH (n:%s|%s {id: 42}) RETURN n.id", labels[0], labels[1]),
		fmt.Sprintf("MATCH (n:%s|%s WHERE n.id = 42) RETURN n.id", labels[0], labels[1]),
		fmt.Sprintf("MATCH (a:%s|%s) OPTIONAL MATCH (a)-[:%s]->(b:%s) USING JOIN ON a RETURN a.id, b.id ORDER BY a.id, b.id", labels[0], labels[1], relationshipType, labels[3]),
		fmt.Sprintf("MATCH (a:%s&%s) OPTIONAL MATCH (a)-[:%s]->(b:%s) USING JOIN ON a RETURN a.id, b.id ORDER BY a.id, b.id", labels[0], labels[1], relationshipType, labels[3]),
		fmt.Sprintf("MATCH (a:%s&!%s) OPTIONAL MATCH (a)-[:%s]->(b:%s) USING JOIN ON a RETURN a.id, b.id ORDER BY a.id, b.id", labels[0], labels[1], relationshipType, labels[3]),
		fmt.Sprintf("MATCH (a:%s&!%s) RETURN a.id ORDER BY a.id", labels[0], labels[1]),
	}
	all := make([][][]metric, 0, len(os.Args)-1)
	allRows := make([][][][]any, 0, len(os.Args)-1)
	for index, uri := range os.Args[1:] {
		database := "neo4j"
		if index > 0 {
			database = "gql"
		}
		driver, err := neo4j.NewDriverWithContext(uri, neo4j.BasicAuth("neo4j", "password", ""))
		if err != nil {
			fail("driver %s: %v", uri, err)
		}
		session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database, AccessMode: neo4j.AccessModeWrite})
		for _, statement := range fixture {
			result, err := session.Run(ctx, statement, nil)
			if err == nil {
				_, err = result.Consume(ctx)
			}
			if err != nil {
				fail("seed %s: %v", uri, err)
			}
		}
		engine := make([][]metric, 0, len(queries))
		engineRows := make([][][]any, 0, len(queries))
		for _, query := range queries {
			var queryRows [][]any
			result, err := session.Run(ctx, query, nil)
			if err != nil {
				fail("run %s on %s: %v", query, uri, err)
			}
			for result.Next(ctx) {
				queryRows = append(queryRows, normalizeBoltRow(result.Record().Values))
			}
			if err := result.Err(); err != nil {
				fail("consume rows %s on %s: %v", query, uri, err)
			}
			engineRows = append(engineRows, queryRows)
			result, err = session.Run(ctx, "PROFILE "+query, nil)
			if err != nil {
				fail("PROFILE %s on %s: %v", query, uri, err)
			}
			summary, err := result.Consume(ctx)
			if err != nil {
				fail("consume %s on %s: %v", query, uri, err)
			}
			var current []metric
			collect(summary.Profile(), &current)
			engine = append(engine, current)
		}
		for _, label := range labels {
			result, err := session.Run(ctx, "MATCH (n:"+label+") DETACH DELETE n", nil)
			if err == nil {
				_, err = result.Consume(ctx)
			}
			if err != nil {
				fail("clean fixture label %s on %s: %v", label, uri, err)
			}
		}
		all = append(all, engine)
		allRows = append(allRows, engineRows)
		_ = session.Close(ctx)
		_ = driver.Close(ctx)
	}
	if len(all) != 2 {
		fail("need Neo4j and GrafQLite URIs")
	}
	failed := false
	for index, query := range queries {
		neo, gql := all[0][index], all[1][index]
		fmt.Printf("%s\nNeo4j:    %v\nGrafQLite: %v\n", query, neo, gql)
		if !reflect.DeepEqual(neo, gql) {
			failed = true
		}
		neoRows, gqlRows := allRows[0][index], allRows[1][index]
		if !reflect.DeepEqual(neoRows, gqlRows) {
			fmt.Printf("Neo4j rows:    %v\nGrafQLite rows: %v\n", neoRows, gqlRows)
			failed = true
		}
	}
	if failed {
		os.Exit(1)
	}
	fmt.Println("LABEL-EXPRESSION PROFILE PARITY: PASS")
}

func collect(plan neo4j.ProfiledPlan, output *[]metric) {
	operator := strings.Split(plan.Operator(), "@")[0]
	*output = append(*output, metric{operator: operator, rows: plan.Records(), hits: plan.DbHits()})
	for _, child := range plan.Children() {
		collect(child, output)
	}
}

func normalizeBoltRow(row []any) []any {
	normalized := make([]any, len(row))
	for index, value := range row {
		normalized[index] = normalizeBoltValue(value)
	}
	return normalized
}

func normalizeBoltValue(value any) any {
	switch current := value.(type) {
	case neo4j.Node:
		return map[string]any{
			"labels": append([]string(nil), current.Labels...), "properties": normalizeBoltValue(current.Props),
		}
	case map[string]any:
		normalized := make(map[string]any, len(current))
		for key, nested := range current {
			normalized[key] = normalizeBoltValue(nested)
		}
		return normalized
	case []any:
		normalized := make([]any, len(current))
		for index, nested := range current {
			normalized[index] = normalizeBoltValue(nested)
		}
		return normalized
	default:
		return value
	}
}

func fail(format string, args ...any) {
	fmt.Printf(format+"\n", args...)
	os.Exit(2)
}
