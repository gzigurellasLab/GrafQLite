// This tool inventories the complete procedure-name/signature overlap between
// a Neo4j oracle and GrafQLite over Bolt. It reports every missing shared name
// instead of relying on the focused behavior gate's hand-picked list.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

type procedure struct{ name, signature, metadata string }

func main() {
	neoURI := flag.String("neo4j", "bolt://127.0.0.1:7687", "Neo4j Bolt URI")
	gqlURI := flag.String("gql", "bolt://127.0.0.1:7688", "GrafQLite Bolt URI")
	neoDatabase := flag.String("neo4j-database", "neo4j", "Neo4j database name")
	gqlDatabase := flag.String("gql-database", "gql", "GrafQLite database name")
	user := flag.String("user", "neo4j", "Bolt username")
	password := flag.String("password", "password", "Bolt password")
	strict := flag.Bool("strict", false, "exit nonzero when Neo4j procedures are missing or signatures differ")
	strictMetadata := flag.Bool("strict-metadata", false, "also fail when argument/return descriptions differ")
	verbose := flag.Bool("verbose", false, "print full argument/return metadata for mismatches")
	only := flag.String("only", "", "comma-separated procedure names to compare")
	cypherVersion := flag.String("cypher-version", "", "optional Cypher language version for SHOW PROCEDURES, for example 25")
	flag.Parse()
	ctx := context.Background()
	versionPrefix := ""
	if *cypherVersion != "" {
		versionPrefix = "CYPHER " + *cypherVersion + " "
	}
	neoRows, err := readProcedures(ctx, *neoURI, *neoDatabase, *user, *password, versionPrefix)
	if err != nil {
		fatalf("read Neo4j procedure catalog: %v", err)
	}
	gqlRows, err := readProcedures(ctx, *gqlURI, *gqlDatabase, *user, *password, versionPrefix)
	if err != nil {
		fatalf("read GrafQLite procedure catalog: %v", err)
	}
	missing, signatureMismatches, metadataMismatches := 0, 0, 0
	selected := make(map[string]bool)
	for _, name := range strings.Split(*only, ",") {
		if name = strings.TrimSpace(name); name != "" {
			selected[name] = true
		}
	}
	for _, name := range sortedNames(neoRows) {
		if len(selected) > 0 && !selected[name] {
			continue
		}
		neoSignatures := signatureSet(neoRows[name])
		gqlSignatures, found := gqlRows[name]
		if !found {
			missing++
			fmt.Printf("MISSING %s\n  neo4j: %s\n", name, strings.Join(neoSignatures, " | "))
			continue
		}
		gqlSignatureSet := signatureSet(gqlSignatures)
		if !sameStrings(neoSignatures, gqlSignatureSet) {
			signatureMismatches++
			fmt.Printf("SIGNATURE %s\n  neo4j: %s\n  gql:   %s\n", name, strings.Join(neoSignatures, " | "), strings.Join(gqlSignatureSet, " | "))
			continue
		}
		if !sameStrings(metadataSet(neoRows[name]), metadataSet(gqlSignatures)) {
			metadataMismatches++
			fmt.Printf("ARGUMENT/RETURN METADATA %s\n", name)
			if *verbose {
				for _, row := range neoRows[name] {
					fmt.Printf("  neo4j: %s %s\n", row.signature, row.metadata)
				}
				for _, row := range gqlSignatures {
					fmt.Printf("  gql:   %s %s\n", row.signature, row.metadata)
				}
			}
		}
	}
	fmt.Printf("neo4j_procedures=%d gql_procedures=%d missing_names=%d signature_mismatches=%d metadata_mismatches=%d\n", rowCount(neoRows), rowCount(gqlRows), missing, signatureMismatches, metadataMismatches)
	if (*strict || *strictMetadata) && (missing != 0 || signatureMismatches != 0) || *strictMetadata && metadataMismatches != 0 {
		os.Exit(1)
	}
}

func readProcedures(ctx context.Context, uri, database, user, password, versionPrefix string) (map[string][]procedure, error) {
	driver, err := neo4j.NewDriverWithContext(uri, neo4j.BasicAuth(user, password, ""))
	if err != nil {
		return nil, err
	}
	defer driver.Close(ctx)
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database, AccessMode: neo4j.AccessModeRead})
	defer session.Close(ctx)
	query := versionPrefix + "SHOW PROCEDURES YIELD name, signature, argumentDescription, returnDescription RETURN name, signature, argumentDescription, returnDescription ORDER BY name"
	result, err := session.Run(ctx, query, nil)
	if err != nil {
		return nil, err
	}
	rows := make(map[string][]procedure)
	for result.Next(ctx) {
		record := result.Record()
		name, _ := record.Get("name")
		signature, _ := record.Get("signature")
		arguments, _ := record.Get("argumentDescription")
		returns, _ := record.Get("returnDescription")
		metadata, err := json.Marshal(struct {
			Arguments any `json:"arguments"`
			Returns   any `json:"returns"`
		}{normalizeDescriptionMetadata(arguments), normalizeDescriptionMetadata(returns)})
		if err != nil {
			return nil, fmt.Errorf("encode procedure metadata for %s: %w", name, err)
		}
		row := procedure{name: fmt.Sprint(name), signature: strings.TrimSpace(fmt.Sprint(signature)), metadata: string(metadata)}
		rows[row.name] = append(rows[row.name], row)
	}
	if err := result.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

func normalizeDescriptionMetadata(value any) any {
	switch typed := value.(type) {
	case []any:
		result := make([]any, len(typed))
		for index, item := range typed {
			result[index] = normalizeDescriptionMetadata(item)
		}
		return result
	case map[string]any:
		result := make(map[string]any, len(typed))
		for key, item := range typed {
			if key == "default" {
				continue // signature comparison already covers default values
			}
			result[key] = normalizeDescriptionMetadata(item)
		}
		return result
	default:
		return value
	}
}

func metadataSet(rows []procedure) []string {
	values := make([]string, 0, len(rows))
	for _, row := range rows {
		values = append(values, row.signature+"\x00"+row.metadata)
	}
	sort.Strings(values)
	return values
}

func signatureSet(rows []procedure) []string {
	values := make([]string, 0, len(rows))
	for _, row := range rows {
		values = append(values, row.signature)
	}
	sort.Strings(values)
	return values
}

func sortedNames(rows map[string][]procedure) []string {
	names := make([]string, 0, len(rows))
	for name := range rows {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func sameStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func rowCount(rows map[string][]procedure) int {
	count := 0
	for _, overloads := range rows {
		count += len(overloads)
	}
	return count
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
