package cypher

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// The errors were observed on Neo4j 2026.11.
func TestErrorsOfArgumentCountsShowTheSignature(t *testing.T) {
	const required = "The procedure or function call does not provide the required number of arguments; "
	for _, tc := range []struct {
		query, message, place, status string
	}{
		{"MATCH (n) WHERE toupper() = 'A' RETURN n",
			"Insufficient parameters for function 'toUpper'", "(offset: 16)",
			required + "expected 1 but got 0. The procedure or function toUpper() has the signature: toUpper(input :: STRING) :: STRING."},
		{"RETURN substring('a', 1), substring('a', 1, 2, 3)",
			"Too many parameters for function 'substring'", "(offset: 26)",
			required + "expected 3 but got 4. The procedure or function substring() has the signature: substring(original :: STRING, start :: INTEGER) :: STRING or substring(original :: STRING, start :: INTEGER, length :: INTEGER) :: STRING."},
		{"RETURN duration.between(date())",
			"Function call does not provide the required number of arguments: expected 2 got 1.\n\n" +
				"Function duration.between has signature: duration.between(from :: ANY, to :: ANY) :: DURATION\n" +
				"meaning that it expects 2 arguments of type ANY, ANY\nDescription: Computes the `DURATION` between ", "(offset: 7)",
			required + "expected 2 but got 1. The procedure or function duration.between() has the signature: duration.between(from :: ANY, to :: ANY) :: DURATION."},
		{"RETURN date(1, 2)",
			"Function call does not provide the required number of arguments: expected 1 got 2.\n\n" +
				"Function date has signature: date(input  =  'DEFAULT_TEMPORAL_ARGUMENT' :: ANY) :: DATE\n" +
				"meaning that it expects 1 argument of type ANY\nDescription: Creates a `DATE` instant.", "(offset: 7)",
			required + "expected 1 but got 2. The procedure or function date() has the signature: date(input  =  'DEFAULT_TEMPORAL_ARGUMENT' :: ANY) :: DATE."},
		{"MATCH (n) CALL db.labels(n) YIELD label RETURN label",
			"Procedure call provides too many arguments: got 1 expected none.\n\n" +
				"Procedure db.labels has signature: db.labels() :: label :: STRING\n" +
				"meaning that it expects no arguments\nDescription: List all labels ", "(offset: 10)",
			required + "expected 0 but got 1. The procedure or function db.labels() has the signature: db.labels() :: label :: STRING."},
		{"CALL db.index.fulltext.queryNodes('a') YIELD node RETURN node",
			"Procedure call does not provide the required number of arguments: got 1 expected at least 2 (total: 3, 1 of which have default values).\n\n" +
				"Procedure db.index.fulltext.queryNodes has signature: db.index.fulltext.queryNodes(indexName :: STRING, queryString :: STRING, options  =  Map{} :: MAP) :: node :: NODE, score :: FLOAT\n" +
				"meaning that it expects at least 2 arguments of types STRING, STRING\nDescription: ", "(offset: 0)",
			required + "expected 2 but got 1. "},
		{"CALL db.awaitIndexes(1, 2)",
			"Procedure call provides too many arguments: got 2 expected no more than 1.\n\n" +
				"Procedure db.awaitIndexes has signature: db.awaitIndexes(timeOutSeconds  =  300 :: INTEGER", "(offset: 0)",
			required + "expected 1 but got 2. "},
	} {
		query, err := Parse(tc.query)
		if err == nil {
			err = AnalyzeQuery(query)
		}
		if err == nil || !strings.HasPrefix(err.Error(), "cypher: "+tc.message) {
			t.Errorf("%s: %v, want %s", tc.query, err, tc.message)
			continue
		}
		if place, _ := ErrorPlace(err, tc.query); !strings.Contains(place, tc.place) {
			t.Errorf("%s: place %q, want %s", tc.query, place, tc.place)
		}
		status := gqlstatus.Of(err)
		if status == nil || status.Cause == nil || status.Cause.Code != "42I13" || !strings.Contains(status.Cause.Description(), tc.status) {
			t.Errorf("%s: status %+v, want %s", tc.query, status.Cause, tc.status)
		}
	}
}
