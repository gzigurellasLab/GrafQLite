// planner_composite_range_limit_parity compares composite range seeks and
// ordering against Neo4j using a temporary single-file GrafQLite database.
// Build this package and run the binary from inside the Neo4j container when
// the host-published Bolt port resets driver connections; NEO4J_URI,
// NEO4J_DATABASE, NEO4J_USER, and NEO4J_PASSWORD select the reference target.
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

type metric struct {
	operator string
	details  string
	rows     int64
	hits     int64
}

type probe struct {
	name       string
	query      string
	localQuery string
}

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	neoURI := env("NEO4J_URI", "bolt://127.0.0.1:7687")
	neoDB := env("NEO4J_DATABASE", "neo4j")
	user := env("NEO4J_USER", "neo4j")
	password := env("NEO4J_PASSWORD", "password")

	tempDir, err := os.MkdirTemp("", "gqlite-composite-range-profile-")
	check("create temporary directory: %v", err)
	defer os.RemoveAll(tempDir)
	local, err := db.OpenSingleFile(filepath.Join(tempDir, "profile.gqlite"))
	check("open temporary single-file GrafQLite database: %v", err)
	defer local.Close() //nolint:errcheck

	server := boltserver.NewServerWithAuth(local, "GrafQLite 1.0", user, password)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	check("listen for GrafQLite Bolt: %v", err)
	defer listener.Close()
	go func() { _ = server.Serve(listener) }()

	neoDriver, err := neo4j.NewDriverWithContext(neoURI, neo4j.BasicAuth(user, password, ""))
	check("connect to Neo4j: %v", err)
	defer neoDriver.Close(ctx)
	gqlDriver, err := neo4j.NewDriverWithContext("bolt://"+listener.Addr().String(), neo4j.BasicAuth(user, password, ""))
	check("connect to single-file GrafQLite: %v", err)
	defer gqlDriver.Close(ctx)

	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	label := "CRL_" + suffix
	multiLabel := "CRLM_" + suffix
	index := "crl_tenant_age_" + suffix
	multiIndex := "crl_tenant_age_score_" + suffix
	relType := "CRLR_" + suffix
	relIndex := "crl_rel_tenant_weight_" + suffix
	setup := []string{
		fmt.Sprintf("UNWIND range(0, 99) AS age CREATE (n:%s {tenant: CASE WHEN age %% 2 = 0 THEN 'acme' ELSE 'other' END, age: age, score: age %% 3})", label),
		fmt.Sprintf("UNWIND range(0, 99) AS age CREATE (n:%s {tenant: CASE WHEN age %% 2 = 0 THEN 'acme' ELSE 'other' END, age: age, score: age %% 3})", multiLabel),
		fmt.Sprintf("CREATE RANGE INDEX %s FOR (n:%s) ON (n.tenant, n.age)", index, label),
		fmt.Sprintf("CREATE RANGE INDEX %s FOR (n:%s) ON (n.tenant, n.age, n.score)", multiIndex, multiLabel),
		fmt.Sprintf("CREATE (a:CRLRoot_%s), (b:CRLRoot_%s) WITH a,b UNWIND range(0,99) AS age CREATE (a)-[:%s {tenant: CASE WHEN age %% 2 = 0 THEN 'acme' ELSE 'other' END, weight: age}]->(b)", suffix, suffix, relType),
		fmt.Sprintf("CREATE RANGE INDEX %s FOR ()-[r:%s]-() ON (r.tenant, r.weight)", relIndex, relType),
	}
	neoSession := neoDriver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: neoDB, AccessMode: neo4j.AccessModeWrite})
	defer func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		cleanup := neoDriver.NewSession(cleanupCtx, neo4j.SessionConfig{DatabaseName: neoDB, AccessMode: neo4j.AccessModeWrite})
		for _, statement := range []string{
			fmt.Sprintf("MATCH (n:%s) DETACH DELETE n", label),
			fmt.Sprintf("MATCH (n:%s) DETACH DELETE n", multiLabel),
			fmt.Sprintf("MATCH (a:CRLRoot_%s) DETACH DELETE a", suffix),
			fmt.Sprintf("DROP INDEX %s IF EXISTS", relIndex),
			fmt.Sprintf("DROP INDEX %s IF EXISTS", multiIndex),
			fmt.Sprintf("DROP INDEX %s IF EXISTS", index),
		} {
			result, cleanupErr := cleanup.Run(cleanupCtx, statement, nil)
			if cleanupErr == nil {
				_, cleanupErr = result.Consume(cleanupCtx)
			}
			if cleanupErr != nil {
				fmt.Fprintf(os.Stderr, "cleanup Neo4j fixture with %q: %v\n", statement, cleanupErr)
			}
		}
		_ = cleanup.Close(cleanupCtx)
	}()
	for _, statement := range setup {
		result, runErr := neoSession.Run(ctx, statement, nil)
		if runErr == nil {
			_, runErr = result.Consume(ctx)
		}
		check("Neo4j fixture %q: %v", statement, runErr)
	}
	awaitResult, err := neoSession.Run(ctx, "CALL db.awaitIndexes(30000)", nil)
	if err == nil {
		_, err = awaitResult.Consume(ctx)
	}
	check("await Neo4j index: %v", err)
	check("close Neo4j setup session: %v", neoSession.Close(ctx))

	for _, statement := range setup {
		_, err = local.Query(statement)
		check("GrafQLite fixture %q: %v", statement, err)
	}

	queries := []probe{
		{
			name:  "composite equality-prefix, descending LIMIT 2",
			query: fmt.Sprintf("MATCH (n:%s {tenant: 'acme'}) WHERE n.age >= 0 RETURN n.age ORDER BY n.age DESC LIMIT 2", label),
		},
		{
			name:  "composite equality-prefix, ascending LIMIT 2",
			query: fmt.Sprintf("MATCH (n:%s {tenant: 'acme'}) WHERE n.age >= 0 RETURN n.age ORDER BY n.age ASC LIMIT 2", label),
		},
		{
			name:  "composite equality-prefix, descending without LIMIT",
			query: fmt.Sprintf("MATCH (n:%s {tenant: 'acme'}) WHERE n.age >= 0 RETURN n.age ORDER BY n.age DESC", label),
		},
		{
			name:  "composite equality-prefix, descending LIMIT 10",
			query: fmt.Sprintf("MATCH (n:%s {tenant: 'acme'}) WHERE n.age >= 0 RETURN n.age ORDER BY n.age DESC LIMIT 10", label),
		},
		{
			name:  "composite equality-prefix without range, descending LIMIT 2",
			query: fmt.Sprintf("MATCH (n:%s) WHERE n.tenant = 'acme' RETURN n.age ORDER BY n.age DESC LIMIT 2", label),
		},
		{
			name:  "composite exact seek, descending LIMIT 2",
			query: fmt.Sprintf("MATCH (n:%s {tenant: 'acme', age: 98}) RETURN n.age ORDER BY n.age DESC LIMIT 2", label),
		},
		{
			name:       "composite equality-prefix, range suffix, multi-key order",
			query:      fmt.Sprintf("MATCH (n:%s) USING RANGE INDEX n:%s(tenant, age, score) WHERE n.tenant = 'acme' AND n.age > 18 AND n.score >= 0 RETURN n.age, n.score ORDER BY n.age, n.score", multiLabel, multiLabel),
			localQuery: fmt.Sprintf("MATCH (n:%s) WHERE n.tenant = 'acme' AND n.age > 18 AND n.score >= 0 RETURN n.age, n.score ORDER BY n.age, n.score", multiLabel),
		},
		{
			name:       "composite equality-prefix, range suffix, multi-key descending order",
			query:      fmt.Sprintf("MATCH (n:%s) USING RANGE INDEX n:%s(tenant, age, score) WHERE n.tenant = 'acme' AND n.age > 18 AND n.score >= 0 RETURN n.age, n.score ORDER BY n.age DESC, n.score DESC", multiLabel, multiLabel),
			localQuery: fmt.Sprintf("MATCH (n:%s) WHERE n.tenant = 'acme' AND n.age > 18 AND n.score >= 0 RETURN n.age, n.score ORDER BY n.age DESC, n.score DESC", multiLabel),
		},
		{
			name:  "relationship composite equality-prefix, descending LIMIT 2",
			query: fmt.Sprintf("MATCH ()-[r:%s {tenant: 'acme'}]->() WHERE r.weight >= 0 RETURN r.weight ORDER BY r.weight DESC LIMIT 2", relType),
		},
		{
			name:  "relationship composite equality-prefix, descending without LIMIT",
			query: fmt.Sprintf("MATCH ()-[r:%s {tenant: 'acme'}]->() WHERE r.weight >= 0 RETURN r.weight ORDER BY r.weight DESC", relType),
		},
	}

	var failures []string
	for _, test := range queries {
		neoSession := neoDriver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: neoDB, AccessMode: neo4j.AccessModeRead})
		neoRows, neoPlan := profileNeo4j(ctx, neoSession, test.query)
		check("close Neo4j PROFILE session: %v", neoSession.Close(ctx))
		localQuery := test.localQuery
		if localQuery == "" {
			localQuery = test.query
		}
		localResult, localErr := local.Query("PROFILE " + localQuery)
		check("GrafQLite PROFILE %s: %v", test.name, localErr)
		gqlRows := localResult.Rows
		gqlPlan := collectLocal(localResult.Profile)

		fmt.Printf("\n%s\nNeo4j rows=%d plan=%v\nGrafQLite rows=%d plan=%v\n",
			test.name, len(neoRows), neoPlan, len(gqlRows), gqlPlan)
		if !reflect.DeepEqual(neoRows, gqlRows) {
			failures = append(failures, test.name+": result rows differ")
		}
		if difference := comparePlans(neoPlan, gqlPlan); difference != "" {
			failures = append(failures, test.name+": "+difference)
		}
	}
	if len(failures) > 0 {
		for _, failure := range failures {
			fmt.Fprintln(os.Stderr, "DIFFERENTIAL:", failure)
		}
		panic("composite range LIMIT differential found mismatches")
	}
	fmt.Println("COMPOSITE RANGE LIMIT DIFFERENTIAL: PASS")
}

func profileNeo4j(ctx context.Context, session neo4j.SessionWithContext, query string) ([][]any, []metric) {
	result, err := session.Run(ctx, "PROFILE "+query, nil)
	check("Neo4j PROFILE: %v", err)
	var rows [][]any
	for result.Next(ctx) {
		rows = append(rows, append([]any(nil), result.Record().Values...))
	}
	check("consume Neo4j PROFILE rows: %v", result.Err())
	summary, err := result.Consume(ctx)
	check("consume Neo4j PROFILE summary: %v", err)
	var plan []metric
	collectNeo4j(summary.Profile(), &plan)
	return rows, plan
}

func collectNeo4j(plan neo4j.ProfiledPlan, output *[]metric) {
	if plan == nil {
		return
	}
	args := plan.Arguments()
	*output = append(*output, metric{operator: strings.TrimSuffix(plan.Operator(), "@neo4j"), details: fmt.Sprint(args["Details"]), rows: plan.Records(), hits: plan.DbHits()})
	for _, child := range plan.Children() {
		collectNeo4j(child, output)
	}
}

func collectLocal(value any) []metric {
	var output []metric
	var walk func(any)
	walk = func(value any) {
		node, ok := value.(map[string]any)
		if !ok {
			return
		}
		args, _ := node["args"].(map[string]any)
		rows, _ := node["rows"].(int64)
		hits, _ := node["dbHits"].(int64)
		output = append(output, metric{operator: fmt.Sprint(node["operatorType"]), details: fmt.Sprint(args["Details"]), rows: rows, hits: hits})
		children, _ := node["children"].([]any)
		for _, child := range children {
			walk(child)
		}
	}
	walk(value)
	return output
}

func comparePlans(neo, gql []metric) string {
	if len(neo) != len(gql) {
		return fmt.Sprintf("operator counts differ (Neo4j=%d GrafQLite=%d)", len(neo), len(gql))
	}
	for index := range neo {
		if neo[index].operator != gql[index].operator || neo[index].rows != gql[index].rows || neo[index].hits != gql[index].hits {
			return fmt.Sprintf("operator %d differs: Neo4j=%+v GrafQLite=%+v", index, neo[index], gql[index])
		}
	}
	return ""
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func check(format string, args ...any) {
	if args[len(args)-1] != nil {
		panic(fmt.Sprintf(format, args...))
	}
}
