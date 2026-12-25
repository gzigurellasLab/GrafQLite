package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestStandaloneSchedulerProceduresExposeEmptyLocalScheduler(t *testing.T) {
	wantSignatures := map[string]string{
		"dbms.scheduler.groups":     `dbms.scheduler.groups() :: (group :: STRING, threads :: INTEGER)`,
		"dbms.scheduler.jobs":       `dbms.scheduler.jobs() :: (jobId :: STRING, group :: STRING, submitted :: STRING, database :: STRING, submitter :: STRING, description :: STRING, type :: STRING, scheduledAt :: STRING, period :: STRING, state :: STRING, currentStateDescription :: STRING)`,
		"dbms.scheduler.failedJobs": `dbms.scheduler.failedJobs() :: (jobId :: STRING, group :: STRING, database :: STRING, submitter :: STRING, description :: STRING, type :: STRING, submitted :: STRING, executionStart :: STRING, failureTime :: STRING, failureDescription :: STRING)`,
	}
	for name, want := range wantSignatures {
		if got, ok := ProcedureSignature(name); !ok || got != want {
			t.Errorf("ProcedureSignature(%q) = %q, %t; want %q", name, got, ok, want)
		}
		if !ProcedureIsBuiltIn(name) || !ProcedureIsAdmin(name) || !ProcedureIsReadOnly(name) {
			t.Errorf("%s must be a built-in, read-only DBMS procedure", name)
		}
	}

	for _, query := range []string{
		`CALL dbms.scheduler.groups() YIELD group AS schedulerGroup, threads RETURN schedulerGroup, threads`,
		`CALL dbms.scheduler.jobs() YIELD jobId RETURN jobId`,
		`CALL dbms.scheduler.failedJobs() YIELD jobId RETURN jobId`,
	} {
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
			continue
		}
		if result.RowCount() != 0 {
			t.Errorf("%s returned %d rows; standalone runtime has no background scheduler", query, result.RowCount())
		}
	}
}
