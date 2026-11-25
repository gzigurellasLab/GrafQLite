// function_catalog_parity compares SHOW FUNCTIONS rows over Bolt, optionally
// under an explicit Cypher language version. It makes catalog parity
// measurable against a selected Neo4j oracle release.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

type functionRow struct {
	Name        string
	Description string
	Signature   string
	Category    string
	Arguments   string
	Return      string
	Aggregating string
	Deprecated  string
}

func main() {
	neoURI := flag.String("neo4j", "bolt://127.0.0.1:7687", "Neo4j Bolt URI")
	gqlURI := flag.String("gql", "bolt://127.0.0.1:7688", "GrafQLite Bolt URI")
	neoDatabase := flag.String("neo4j-database", "neo4j", "Neo4j database name")
	gqlDatabase := flag.String("gql-database", "gql", "GrafQLite database name")
	user := flag.String("user", "neo4j", "Bolt username")
	password := flag.String("password", "password", "Bolt password")
	strict := flag.Bool("strict", false, "fail if a shared function description/signature/category differs")
	strictMetadata := flag.Bool("strict-metadata", false, "also fail on argument and return metadata differences")
	strictNames := flag.Bool("strict-names", false, "fail if GrafQLite is missing a Neo4j function name")
	showMissing := flag.Bool("show-missing", false, "list Neo4j function names not exposed by GrafQLite")
	cypherVersion := flag.String("cypher-version", "", "optional Cypher language version for SHOW FUNCTIONS, for example 25")
	flag.Parse()
	ctx := context.Background()
	versionPrefix := ""
	if *cypherVersion != "" {
		versionPrefix = "CYPHER " + *cypherVersion + " "
	}
	neoRows, err := readCatalog(ctx, *neoURI, *neoDatabase, *user, *password, versionPrefix)
	if err != nil {
		fatalf("read Neo4j function catalog: %v", err)
	}
	gqlRows, err := readCatalog(ctx, *gqlURI, *gqlDatabase, *user, *password, versionPrefix)
	if err != nil {
		fatalf("read GrafQLite function catalog: %v", err)
	}
	shared, descriptionMismatches, signatureMismatches, categoryMismatches, metadataMismatches := 0, 0, 0, 0, 0
	missingNames := make([]string, 0)
	for _, overloads := range neoRows {
		for _, row := range overloads {
			candidates := gqlRows[row.Name]
			if len(candidates) == 0 {
				missingNames = append(missingNames, row.Name)
				continue // Function support has its own capability/parity inventory.
			}
			shared++
			var candidate *functionRow
			for i := range candidates {
				if candidates[i].Signature == row.Signature {
					candidate = &candidates[i]
					break
				}
			}
			if candidate == nil {
				signatureMismatches++
				fmt.Printf("%s signature mismatch\n  neo4j: %s\n  gql:   %s\n", row.Name, row.Signature, signatures(candidates))
				continue
			}
			if candidate.Description != row.Description {
				descriptionMismatches++
				fmt.Printf("%s\n  neo4j: %s\n  gql:   %s\n", row.Name, row.Description, candidate.Description)
			}
			if candidate.Category != row.Category {
				categoryMismatches++
				fmt.Printf("%s category mismatch\n  neo4j: %s\n  gql:   %s\n", row.Name, row.Category, candidate.Category)
			}
			for field, pair := range map[string][2]string{
				"argumentDescription": {row.Arguments, candidate.Arguments},
				"returnDescription":   {row.Return, candidate.Return},
				"aggregating":         {row.Aggregating, candidate.Aggregating},
				"deprecation":         {row.Deprecated, candidate.Deprecated},
			} {
				if pair[0] != pair[1] {
					metadataMismatches++
					fmt.Printf("%s %s mismatch\n  neo4j: %s\n  gql:   %s\n", row.Name, field, pair[0], pair[1])
				}
			}
		}
	}
	missingNames = uniqueSorted(missingNames)
	fmt.Printf("neo4j=%d gql=%d shared=%d missing_names=%d description_mismatches=%d signature_mismatches=%d category_mismatches=%d metadata_mismatches=%d\n", rowCount(neoRows), rowCount(gqlRows), shared, len(missingNames), descriptionMismatches, signatureMismatches, categoryMismatches, metadataMismatches)
	if *showMissing {
		for _, name := range missingNames {
			fmt.Println("missing:", name)
		}
	}
	if *strict && (descriptionMismatches != 0 || signatureMismatches != 0 || categoryMismatches != 0) ||
		*strictMetadata && metadataMismatches != 0 ||
		*strictNames && len(missingNames) != 0 {
		os.Exit(1)
	}
}

func uniqueSorted(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func readCatalog(ctx context.Context, uri, database, user, password, versionPrefix string) (map[string][]functionRow, error) {
	driver, err := neo4j.NewDriverWithContext(uri, neo4j.BasicAuth(user, password, ""))
	if err != nil {
		return nil, err
	}
	defer driver.Close(ctx)
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database, AccessMode: neo4j.AccessModeRead})
	defer session.Close(ctx)
	query := versionPrefix + "SHOW FUNCTIONS YIELD name, description, signature, category, argumentDescription, returnDescription, aggregating, isDeprecated RETURN name, description, signature, category, argumentDescription, returnDescription, aggregating, isDeprecated ORDER BY name"
	result, err := session.Run(ctx, query, nil)
	if err != nil {
		return nil, err
	}
	rows := make(map[string][]functionRow)
	for result.Next(ctx) {
		record := result.Record()
		name, _ := record.Get("name")
		description, _ := record.Get("description")
		signature, _ := record.Get("signature")
		category, _ := record.Get("category")
		arguments, _ := record.Get("argumentDescription")
		returnDescription, _ := record.Get("returnDescription")
		aggregating, _ := record.Get("aggregating")
		deprecated, _ := record.Get("isDeprecated")
		row := functionRow{
			Name: stringValue(name), Description: stringValue(description), Signature: stringValue(signature), Category: stringValue(category),
			Arguments: stringValue(arguments), Return: stringValue(returnDescription), Aggregating: stringValue(aggregating), Deprecated: stringValue(deprecated),
		}
		rows[row.Name] = append(rows[row.Name], row)
	}
	if err := result.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

func signatures(rows []functionRow) string {
	values := make([]string, 0, len(rows))
	for _, row := range rows {
		values = append(values, row.Signature)
	}
	return strings.Join(values, "\n       ")
}

func rowCount(rows map[string][]functionRow) int {
	count := 0
	for _, overloads := range rows {
		count += len(overloads)
	}
	return count
}

func stringValue(value any) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(value))
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
