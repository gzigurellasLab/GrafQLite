package cypher

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestTemporalClockDoesNotUseTheZoneOfTheServer(t *testing.T) {
	previous := time.Local
	time.Local = time.FixedZone("Server", 5*3600)
	defer func() { time.Local = previous }()

	for _, function := range []string{
		"datetime()", "datetime.transaction()", "datetime.statement()", "datetime.realtime()",
		"time()", "time.transaction()", "time.statement()", "time.realtime()",
	} {
		for _, params := range []Params{nil, {TransactionTimeParam: time.Now()}} {
			result, err := ExecParams(graph.New(), mustParse(t, "RETURN "+function), params)
			if err != nil {
				t.Fatalf("%s: %v", function, err)
			}
			if got := fmt.Sprint(result.RawRows[0][0]); !strings.HasSuffix(got, "Z") {
				t.Errorf("%s = %s, want it in UTC", function, got)
			}
		}
	}
}
