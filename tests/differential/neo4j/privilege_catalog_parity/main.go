// privilege_catalog_parity compares the local grantable privilege catalog
// with Neo4j Enterprise over Bolt. GrafQLite-only rows are reported as
// extensions; duplicate local rows and missing Neo4j rows fail the gate.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

type privilegeRow struct {
	action, qualifier, target, scope, description string
}

func main() { os.Exit(run()) }

func run() int {
	neoURI := flag.String("neo4j", env("NEO4J_URI", "bolt://127.0.0.1:17688"), "Neo4j Enterprise Bolt URI")
	gqlURI := flag.String("gql", env("GQL_URI", "bolt://127.0.0.1:17689"), "GrafQLite Bolt URI")
	neoDatabase := flag.String("neo4j-database", env("NEO4J_DATABASE", "neo4j"), "Neo4j database")
	gqlDatabase := flag.String("gql-database", env("GQL_DATABASE", "gql"), "GrafQLite database; use empty for endpoint default")
	neoUser := flag.String("neo4j-user", env("NEO4J_USER", "neo4j"), "Neo4j username")
	neoPassword := flag.String("neo4j-password", env("NEO4J_PASSWORD", "password"), "Neo4j password")
	gqlUser := flag.String("gql-user", env("GQL_USER", "neo4j"), "GrafQLite username")
	gqlPassword := flag.String("gql-password", env("GQL_PASSWORD", "password"), "GrafQLite password")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	neoDriver, err := neo4j.NewDriverWithContext(*neoURI, neo4j.BasicAuth(*neoUser, *neoPassword, ""))
	if err != nil {
		return fail("connect Neo4j: %v", err)
	}
	defer neoDriver.Close(ctx)
	gqlDriver, err := neo4j.NewDriverWithContext(*gqlURI, neo4j.BasicAuth(*gqlUser, *gqlPassword, ""))
	if err != nil {
		return fail("connect GrafQLite: %v", err)
	}
	defer gqlDriver.Close(ctx)

	expected, err := loadCatalog(ctx, neoDriver, *neoDatabase)
	if err != nil {
		return fail("read Neo4j privilege catalog: %v", err)
	}
	actual, err := loadCatalog(ctx, gqlDriver, *gqlDatabase)
	if err != nil {
		return fail("read GrafQLite privilege catalog: %v", err)
	}

	missing := multisetDifference(expected, actual)
	duplicates := duplicateRows(actual)
	if len(missing) > 0 {
		fmt.Println("MISSING/DIFFERENT NEO4J PRIVILEGE ROWS:")
		for _, row := range sortedRows(missing) {
			fmt.Printf("  %dx %s\n", missing[row], row)
		}
	}
	if len(duplicates) > 0 {
		fmt.Println("DUPLICATE GRAFQLITE PRIVILEGE ROWS:")
		for _, row := range sortedRows(duplicates) {
			fmt.Printf("  %dx %s\n", duplicates[row], row)
		}
	}
	extra := multisetDifference(actual, expected)
	if len(extra) > 0 {
		count := 0
		for _, n := range extra {
			count += n
		}
		fmt.Printf("GrafQLite-only extension rows: %d\n", count)
	}
	if len(missing) > 0 || len(duplicates) > 0 {
		return 1
	}
	fmt.Printf("PRIVILEGE CATALOG PARITY: PASS (Neo4j rows=%d, GrafQLite rows=%d, GrafQLite extensions=%d)\n",
		len(expected), len(actual), countRows(extra))
	return 0
}

func loadCatalog(ctx context.Context, driver neo4j.DriverWithContext, database string) ([]privilegeRow, error) {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database, AccessMode: neo4j.AccessModeRead})
	defer session.Close(ctx)
	result, err := session.Run(ctx, "SHOW SUPPORTED PRIVILEGES", nil)
	if err != nil {
		return nil, err
	}
	var rows []privilegeRow
	for result.Next(ctx) {
		record := result.Record()
		get := func(key string) string {
			value, _ := record.Get(key)
			return fmt.Sprint(value)
		}
		rows = append(rows, privilegeRow{
			action: get("action"), qualifier: get("qualifier"), target: get("target"),
			scope: normalizeScope(record), description: get("description"),
		})
	}
	if err := result.Err(); err != nil {
		return nil, err
	}
	return rows, result.Err()
}

func normalizeScope(record *neo4j.Record) string {
	value, _ := record.Get("scope")
	items, ok := value.([]any)
	if !ok {
		return fmt.Sprint(value)
	}
	parts := make([]string, len(items))
	for index, item := range items {
		parts[index] = fmt.Sprint(item)
	}
	return strings.Join(parts, ",")
}

func multisetDifference(left, right []privilegeRow) map[privilegeRow]int {
	counts := make(map[privilegeRow]int, len(left))
	for _, row := range left {
		counts[row]++
	}
	for _, row := range right {
		if counts[row] > 0 {
			counts[row]--
		}
	}
	for row, count := range counts {
		if count == 0 {
			delete(counts, row)
		}
	}
	return counts
}

func duplicateRows(rows []privilegeRow) map[privilegeRow]int {
	counts := make(map[privilegeRow]int, len(rows))
	for _, row := range rows {
		counts[row]++
	}
	for row, count := range counts {
		if count < 2 {
			delete(counts, row)
		}
	}
	return counts
}

func sortedRows(counts map[privilegeRow]int) []privilegeRow {
	rows := make([]privilegeRow, 0, len(counts))
	for row := range counts {
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return fmt.Sprint(rows[i]) < fmt.Sprint(rows[j]) })
	return rows
}

func countRows(counts map[privilegeRow]int) int {
	total := 0
	for _, count := range counts {
		total += count
	}
	return total
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func fail(format string, args ...any) int {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	return 2
}
