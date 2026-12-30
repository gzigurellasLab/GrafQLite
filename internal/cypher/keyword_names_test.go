package cypher

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// No keyword is reserved in Neo4j.
func TestKeywordsAsVariableNames(t *testing.T) {
	for query, want := range map[string]string{
		"WITH 1 AS K RETURN K AS r":                                                               "[[1]]",
		"WITH 1 AS K RETURN K":                                                                    "[[1]]",
		"WITH 1 AS K RETURN DISTINCT K AS r":                                                      "[[1]]",
		"WITH 1 AS K RETURN K, 2 AS r":                                                            "[[1 2]]",
		"WITH 1 AS K RETURN (K) AS r ORDER BY K LIMIT 1":                                          "[[1]]",
		"WITH 1 AS K RETURN [K, K] AS r":                                                          "[[[1 1]]]",
		"WITH 1 AS K RETURN 2 * K + K AS r":                                                       "[[3]]",
		"WITH 1 AS K RETURN K IS NULL AS r":                                                       "[[false]]",
		"WITH 1 AS K RETURN CASE K WHEN 1 THEN K ELSE 0 END AS r":                                 "[[1]]",
		"WITH 1 AS K CALL (K) { RETURN K + 1 AS s } RETURN s AS r":                                "[[2]]",
		"WITH {a: 1} AS K RETURN K.a AS r":                                                        "[[1]]",
		"WITH {a: 1} AS K RETURN K{.a}.a AS r":                                                    "[[1]]",
		"OPTIONAL MATCH K = ()-->() RETURN K AS r":                                                "[[<nil>]]",
		"UNWIND [1] AS K RETURN [K] AS r":                                                         "[[[1]]]",
		"UNWIND [1] AS x WITH x AS K WHERE K = 1 RETURN abs(-1) AS r":                             "[[1]]",
		"RETURN [K IN [1, 2] WHERE [K][0] > 1 | [K][0]] AS r":                                     "[[[2]]]",
		"RETURN any(K IN [1] WHERE 1 = [K][0]) AS r":                                              "[[true]]",
		"RETURN reduce(K = 0, x IN [1] | [K][0] + x) AS r":                                        "[[1]]",
		"RETURN reduce(x = 0, K IN [1] | [K][0] + x) AS r":                                        "[[1]]",
		"CREATE (K:A {k: 1})-[:R]->(b) SET K.k = 2, K:B REMOVE K:A RETURN labels(K) + [K.k] AS r": "[[[B 2]]]",
		"CREATE (a)-[K:R]->(b) RETURN type(K) AS r":                                               "[[R]]",
		"CREATE K = (a)-[:R]->(b) RETURN length(K) AS r":                                          "[[1]]",
		"CREATE (a) FOREACH (K IN [1] | SET a.k = K) RETURN a.k AS r":                             "[[1]]",
	} {
		var failed []string
		var first string
		for _, keyword := range slices.Sorted(maps.Keys(keywords)) {
			switch keyword {
			case "true", "false", "null":
				continue // these are values, see the next test
			}
			// A sign or WHEN after these two starts their operand.
			if keyword == "case" && (strings.Contains(query, "K +") || strings.Contains(query, "K WHEN")) || keyword == "not" && strings.Contains(query, "K +") {
				continue
			}
			if keyword == "distinct" || keyword == "all" {
				if strings.Contains(query, "(K)") {
					continue // count(DISTINCT x)
				}
			}
			source := strings.ReplaceAll(query, "K", keyword)
			source = strings.ReplaceAll(source, keyword+"EY", "KEY")
			parsed, err := Parse(source)
			var result *Result
			if err == nil {
				result, err = Exec(graph.New(), parsed)
			}
			if err != nil || fmt.Sprint(result.Rows) != want {
				failed = append(failed, keyword)
				if first == "" && err != nil {
					first = err.Error()
				}
			}
		}
		if failed != nil {
			t.Errorf("%s: %d fail: %v\n%s", query, len(failed), failed, first)
		}
	}
}

func TestKeywordsKeepTheirMeaning(t *testing.T) {
	for query, want := range map[string]string{
		"RETURN DISTINCT [1][0]":                                  "[[1]]",
		"RETURN DISTINCT (1)":                                     "[[1]]",
		"RETURN DISTINCT -1":                                      "[[-1]]",
		"RETURN NOT true AND false":                               "[[false]]",
		"RETURN NOT (true)":                                       "[[false]]",
		"WITH true AS order RETURN NOT order AS r":                "[[false]]",
		"WITH 1 AS status RETURN CASE status WHEN 1 THEN 'a' END": "[[a]]",
		"WITH 1 AS in RETURN CASE in WHEN 1 THEN 'a' END":         "[[a]]",
		"RETURN CASE WHEN true THEN 1 END":                        "[[1]]",
		"RETURN CASE [1] WHEN [1] THEN 1 END":                     "[[1]]",
		"UNWIND [2, 1] AS x RETURN x ORDER BY x SKIP 1":           "[[2]]",
		"RETURN all(x IN [1] WHERE x = 1)":                        "[[true]]",
		"RETURN EXISTS { MATCH (n) }":                             "[[false]]",
	} {
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil || fmt.Sprint(result.Rows) != want {
			t.Errorf("%s: got %v, %v, want %s", query, result, err, want)
		}
	}
	for _, query := range []string{"RETURN NOT AS r", "RETURN 1 + AS r", "RETURN 1, AS r", "MATCH (n) WHERE RETURN n", "RETURN CASE END AS r", "RETURN DISTINCT", "RETURN", "MATCH (n) RETURN CASE"} {
		parsed, err := Parse(query)
		if err == nil {
			_, err = Exec(graph.New(), parsed)
		}
		if err == nil {
			t.Errorf("%s was accepted", query)
		}
	}
}

func TestDistinctStarAndProduct(t *testing.T) {
	for query, want := range map[string]string{
		"UNWIND [1, 1] AS a RETURN DISTINCT *":              "[[1]]",
		"UNWIND [1, 1] AS a WITH DISTINCT * RETURN a":       "[[1]]",
		"UNWIND [1, 1] AS a RETURN DISTINCT * ORDER BY a":   "[[1]]",
		"UNWIND [1, 1] AS a RETURN DISTINCT *, a + 1 AS b":  "[[1 2]]",
		"UNWIND [3, 3] AS distinct RETURN distinct * 2":     "[[6] [6]]",
		"UNWIND [3, 3] AS distinct RETURN distinct * (1+1)": "[[6] [6]]",
	} {
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil || fmt.Sprint(result.Rows) != want {
			t.Errorf("%s: got %v, %v, want %s", query, result, err, want)
		}
	}
}
