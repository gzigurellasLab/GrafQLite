package cypher

import (
	"errors"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestDatabaseCheckpointProcedureSyntaxAndStorageContext(t *testing.T) {
	query, err := Parse(`CALL db.checkpoint() YIELD success, message RETURN success, message`)
	if err != nil {
		t.Fatalf("parse db.checkpoint: %v", err)
	}
	if _, err := ExecParams(graph.New(), query, nil); err == nil {
		t.Fatal("db.checkpoint without a database storage context unexpectedly succeeded")
	}

	checkpointErr := errors.New("checkpoint failed")
	failed, err := ExecParams(graph.New(), query, Params{DatabaseCheckpointParam: func() error { return checkpointErr }})
	if err != nil {
		t.Fatalf("execute failed checkpoint: %v", err)
	}
	if len(failed.Rows) != 1 || len(failed.Rows[0]) != 2 || failed.Rows[0][0] != false || failed.Rows[0][1] != checkpointErr.Error() {
		t.Fatalf("failed checkpoint result = %#v", failed.Rows)
	}

	succeeded, err := ExecParams(graph.New(), query, Params{DatabaseCheckpointParam: func() error { return nil }})
	if err != nil || len(succeeded.Rows) != 1 || succeeded.Rows[0][0] != true || succeeded.Rows[0][1] != "Checkpoint completed." {
		t.Fatalf("successful checkpoint result = %#v, err=%v", succeeded, err)
	}
	if _, err := ExecParams(graph.New(), query, Params{DatabaseCheckpointParam: "not a callback"}); err == nil {
		t.Fatal("db.checkpoint accepted an invalid storage context")
	}

	if _, err := Parse(`CALL db.checkpoint(true)`); err != nil {
		t.Fatalf("parse checkpoint with an argument: %v", err)
	} else if _, err := ExecParams(graph.New(), mustParse(t, `CALL db.checkpoint(true)`), Params{DatabaseCheckpointParam: func() error { return nil }}); err == nil {
		t.Fatal("db.checkpoint unexpectedly accepted an argument")
	}
}
