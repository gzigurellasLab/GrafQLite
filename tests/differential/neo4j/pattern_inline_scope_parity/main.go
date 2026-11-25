// pattern_inline_scope_parity checks whether element predicates can reference
// variables introduced earlier in the same path pattern. GrafQLite is always
// served from the selected standalone file; Neo4j may use an isolated database.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

type endpoint struct {
	name     string
	uri      string
	database string
	user     string
	password string
}

type queryOutcome struct {
	rows   [][]any
	code   string
	status string
}

func main() {
	neoURI := flag.String("neo4j", "bolt://127.0.0.1:7687", "Neo4j Bolt URI")
	gqlURI := flag.String("gql", "bolt://127.0.0.1:7688", "GrafQLite Bolt URI")
	neoDatabase := flag.String("neo4j-database", "neo4j", "Neo4j database")
	gqlDatabase := flag.String("gql-database", "gql", "GrafQLite database")
	neoUser := flag.String("neo4j-user", "neo4j", "Neo4j Bolt username")
	neoPassword := flag.String("neo4j-password", "password", "Neo4j Bolt password")
	gqlUser := flag.String("gql-user", "neo4j", "GrafQLite Bolt username")
	gqlPassword := flag.String("gql-password", "password", "GrafQLite Bolt password")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	endpoints := []endpoint{
		{name: "Neo4j", uri: *neoURI, database: *neoDatabase, user: *neoUser, password: *neoPassword},
		{name: "GrafQLite", uri: *gqlURI, database: *gqlDatabase, user: *gqlUser, password: *gqlPassword},
	}
	drivers := make([]neo4j.DriverWithContext, 0, len(endpoints))
	defer func() {
		for _, driver := range drivers {
			_ = driver.Close(ctx)
		}
	}()
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	label, relType := "InlineScope"+suffix, "INLINE_SCOPE_"+suffix
	queries := []struct {
		name  string
		query string
	}{
		{
			name: "node predicate references prior path variable",
			query: fmt.Sprintf("MATCH (a:%s)-[:%s]->(b:%s WHERE b.value > a.value) "+
				"RETURN a.value, b.value", label, relType, label),
		},
		{
			name: "relationship predicate references prior path variable",
			query: fmt.Sprintf("MATCH (a:%s)-[r:%s WHERE r.weight > a.value]->(b:%s) "+
				"RETURN a.value, b.value", label, relType, label),
		},
		{
			name: "node predicate references a later path variable",
			query: fmt.Sprintf("MATCH (a:%s WHERE a.value < b.value)-[:%s]->(b:%s) "+
				"RETURN a.value, b.value", label, relType, label),
		},
		{
			name: "relationship predicate references a later path variable",
			query: fmt.Sprintf("MATCH (a:%s)-[r:%s WHERE r.weight < b.value]->(b:%s) "+
				"RETURN a.value, b.value", label, relType, label),
		},
		{
			name: "prior node predicate filters a false result",
			query: fmt.Sprintf("MATCH (a:%s)-[:%s]->(b:%s WHERE b.value < a.value) "+
				"RETURN a.value, b.value", label, relType, label),
		},
		{
			name: "forward node predicate filters a false result",
			query: fmt.Sprintf("MATCH (a:%s WHERE a.value > b.value)-[:%s]->(b:%s) "+
				"RETURN a.value, b.value", label, relType, label),
		},
		{
			name: "prior relationship predicate filters a false result",
			query: fmt.Sprintf("MATCH (a:%s)-[r:%s WHERE r.weight < a.value]->(b:%s) "+
				"RETURN a.value, b.value", label, relType, label),
		},
		{
			name: "forward relationship predicate filters a false result",
			query: fmt.Sprintf("MATCH (a:%s)-[r:%s WHERE r.weight > b.value]->(b:%s) "+
				"RETURN a.value, b.value", label, relType, label),
		},
		{
			name: "node predicate with null filters candidate",
			query: fmt.Sprintf("MATCH (a:%s)-[:%s]->(b:%s WHERE null) "+
				"RETURN a.value, b.value", label, relType, label),
		},
		{
			name: "relationship predicate with null filters candidate",
			query: fmt.Sprintf("MATCH (a:%s)-[r:%s WHERE null]->(b:%s) "+
				"RETURN a.value, b.value", label, relType, label),
		},
	}

	for _, target := range endpoints {
		driver, err := neo4j.NewDriverWithContext(target.uri, neo4j.BasicAuth(target.user, target.password, ""))
		check("connect %s: %v", target.name, err)
		drivers = append(drivers, driver)
		cleanupPreviousFixture(ctx, driver, target)
		session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: target.database, AccessMode: neo4j.AccessModeWrite})
		_, err = session.ExecuteWrite(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
			result, runErr := tx.Run(ctx, fmt.Sprintf(
				"CREATE (a:%s {value: 1})-[:%s {weight: 2}]->(b:%s {value: 3})", label, relType, label), nil)
			if runErr != nil {
				return nil, runErr
			}
			return nil, result.Err()
		})
		check("create fixture in %s: %v", target.name, err)
		check("close fixture session for %s: %v", target.name, session.Close(ctx))
		defer cleanup(ctx, driver, target, label)
	}

	for _, test := range queries {
		results := make([]queryOutcome, len(endpoints))
		for endpointIndex, target := range endpoints {
			session := drivers[endpointIndex].NewSession(ctx, neo4j.SessionConfig{DatabaseName: target.database, AccessMode: neo4j.AccessModeRead})
			result, runErr := session.Run(ctx, test.query, nil)
			if runErr != nil {
				results[endpointIndex] = queryOutcomeForError(runErr)
			} else {
				var values [][]any
				for result.Next(ctx) {
					values = append(values, result.Record().Values)
				}
				if resultErr := result.Err(); resultErr != nil {
					results[endpointIndex] = queryOutcomeForError(resultErr)
				} else {
					results[endpointIndex] = queryOutcome{rows: values}
				}
			}
			if closeErr := session.Close(ctx); closeErr != nil {
				panic(fmt.Sprintf("close %s query session: %v", target.name, closeErr))
			}
		}
		if !reflect.DeepEqual(results[0], results[1]) {
			panic(fmt.Sprintf("%s differs: Neo4j=%#v GrafQLite=%#v", test.name, results[0], results[1]))
		}
		if results[0].code != "" {
			fmt.Printf("PASS %s: matching rejection %s (%s)\n", test.name, results[0].code, results[0].status)
		} else {
			fmt.Printf("PASS %s: %#v\n", test.name, results[0].rows)
		}
	}
}

func queryOutcomeForError(err error) queryOutcome {
	var neoError *neo4j.Neo4jError
	if errors.As(err, &neoError) {
		return queryOutcome{code: neoError.Code, status: neoError.GqlStatus}
	}
	return queryOutcome{code: fmt.Sprintf("%T", err)}
}

func cleanup(ctx context.Context, driver neo4j.DriverWithContext, target endpoint, label string) {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: target.database, AccessMode: neo4j.AccessModeWrite})
	defer session.Close(ctx)
	_, err := session.ExecuteWrite(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		result, runErr := tx.Run(ctx, fmt.Sprintf("MATCH (n:%s) DETACH DELETE n", label), nil)
		if runErr != nil {
			return nil, runErr
		}
		_, consumeErr := result.Consume(ctx)
		return nil, consumeErr
	})
	if err != nil {
		log.Printf("cleanup %s inline-scope fixture: %v", target.name, err)
	}
}

func cleanupPreviousFixture(ctx context.Context, driver neo4j.DriverWithContext, target endpoint) {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: target.database, AccessMode: neo4j.AccessModeWrite})
	defer session.Close(ctx)
	_, err := session.ExecuteWrite(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		result, runErr := tx.Run(ctx,
			"MATCH (a)-[r]->(b) WHERE type(r) =~ 'INLINE_SCOPE_[0-9a-f]{12}' "+
				"AND any(label IN labels(a) WHERE label =~ 'InlineScope[0-9a-f]{12}') DETACH DELETE a, b", nil)
		if runErr != nil {
			return nil, runErr
		}
		_, consumeErr := result.Consume(ctx)
		return nil, consumeErr
	})
	check("remove previous isolated probe fixture from %s: %v", target.name, err)
}

func check(format string, args ...any) {
	if len(args) == 0 || args[len(args)-1] != nil {
		panic(fmt.Sprintf(format, args...))
	}
}
