package cypher

import (
	"errors"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestProcedureFunctionReadOnly verifies a function-based procedure can run arbitrary logic
// against the transaction's read API — something impossible with a static row table.
func TestProcedureFunctionReadOnly(t *testing.T) {
	g := graph.New()
	if _, err := g.AddNode([]string{"Person"}, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddNode([]string{"Person", "Engineer"}, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddNode([]string{"Company"}, map[string]any{}); err != nil {
		t.Fatal(err)
	}

	ResetProcedures() // drop any user procs, keep built-ins
	RegisterFn(&Procedure{
		Name: "test.countByLabel",
		Args: []ProcParam{{Name: "label", Type: "STRING"}},
		Outs: []ProcOut{{Name: "count"}},
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			label, _ := args[0].(string)
			return [][]any{{int64(len(tx.NodeIDsByLabel(label)))}}, nil
		},
	})

	res := run(t, g, `CALL test.countByLabel('Person') YIELD count RETURN count`)
	if got := col(res, 0); len(got) != 1 || got[0] != int64(2) {
		t.Fatalf("expected Person count 2, got %v", got)
	}
	res = run(t, g, `CALL test.countByLabel('Company') YIELD count RETURN count`)
	if got := col(res, 0); len(got) != 1 || got[0] != int64(1) {
		t.Fatalf("expected Company count 1, got %v", got)
	}
}

// TestProcedureWriteCommits verifies a write-mode procedure mutates the graph and the change
// persists (the query ran on an atomic working copy that was applied on success).
func TestProcedureWriteCommits(t *testing.T) {
	g := graph.New()
	before := g.NodeCount()

	ResetProcedures()
	RegisterFn(&Procedure{
		Name: "test.spawn",
		Outs: []ProcOut{{Name: "id"}},
		Mode: TxWrite,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			id, err := tx.AddNode([]string{"Spawned"}, map[string]any{"who": int64(1)})
			if err != nil {
				return nil, err
			}
			return [][]any{{int64(id)}}, nil
		},
	})

	res := run(t, g, `CALL test.spawn() YIELD id RETURN id`)
	if got := col(res, 0); len(got) != 1 {
		t.Fatalf("expected one spawned id row, got %v", got)
	}
	if want := before + 1; g.NodeCount() != want {
		t.Fatalf("expected node count to grow to %d, got %d (mutation did not commit)", want, g.NodeCount())
	}
	var found bool
	for _, n := range g.Nodes() {
		if containsLabel(n.Labels, "Spawned") && hasPropKey(n.Props, "who") {
			found = true
		}
	}
	if !found {
		t.Fatalf("spawned node not present with expected label/property: %v", g.Nodes())
	}
}

// TestProcedureWriteRollback verifies that when a write-mode procedure errors after mutating,
// the whole query rolls back and the committed graph is left unchanged.
func TestProcedureWriteRollback(t *testing.T) {
	g := graph.New()
	before := g.NodeCount()

	ResetProcedures()
	RegisterFn(&Procedure{
		Name: "test.spawnThenFail",
		Mode: TxWrite,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			if _, err := tx.AddNode([]string{"Ghost"}, map[string]any{}); err != nil {
				return nil, err
			}
			return nil, errors.New("boom: mid-procedure failure")
		},
	})

	q, err := Parse(`CALL test.spawnThenFail()`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	_, execErr := ExecParams(g, q, nil)
	if execErr == nil || !strings.Contains(execErr.Error(), "boom") {
		t.Fatalf("expected the procedure error to surface, got %v", execErr)
	}
	if g.NodeCount() != before {
		t.Fatalf("rollback failed: node count changed from %d to %d", before, g.NodeCount())
	}
	for _, n := range g.Nodes() {
		if containsLabel(n.Labels, "Ghost") {
			t.Fatalf("ghost node survived a rolled-back write procedure: %v", g.Nodes())
		}
	}
}

// TestBuiltinsSurviveReset verifies the engine built-ins remain available after ResetProcedures
// clears user-registered procedures (the TCK calls this between scenarios).
func TestBuiltinsSurviveReset(t *testing.T) {
	g := graph.New()
	if _, err := g.AddNode([]string{"Person"}, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	RegisterFn(&Procedure{Name: "test.temporary", Fn: func(*Tx, []any) ([][]any, error) { return nil, nil }})

	ResetProcedures()
	if _, ok := lookupProcedure("test.temporary"); ok {
		t.Fatalf("user procedure should have been cleared by ResetProcedures")
	}
	for _, name := range []string{"db.labels", "db.relationshipTypes", "db.propertyKeys"} {
		if !isBuiltinProcedure(name) {
			t.Fatalf("built-in %q missing after ResetProcedures", name)
		}
	}
	res := run(t, g, `CALL db.labels() YIELD label RETURN label`)
	got := map[any]bool{}
	for _, v := range col(res, 0) {
		got[v] = true
	}
	if !got["Person"] {
		t.Fatalf("db.labels should report Person, got %v", got)
	}
}

// TestTxFullSurface drives a single write-mode procedure that calls every Tx method — reads and
// writes alike — so the transaction handle's full surface is exercised. This also documents how
// a real plugin would use the ABI to inspect and reshape arbitrary parts of the graph.
func TestTxFullSurface(t *testing.T) {
	g := graph.New()
	ResetProcedures()

	RegisterFn(&Procedure{
		Name: "test.txTour",
		Outs: []ProcOut{{Name: "sum"}},
		Mode: TxWrite,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			a, err := tx.AddNode([]string{"A"}, map[string]any{"k": int64(1)})
			if err != nil {
				return nil, err
			}
			b, err := tx.AddNode([]string{"B"}, map[string]any{})
			if err != nil {
				return nil, err
			}
			r, err := tx.AddRel("KNOWS", a, b, map[string]any{"w": int64(2)})
			if err != nil {
				return nil, err
			}
			if err := tx.SetNodeProp(a, "k", int64(9)); err != nil {
				return nil, err
			}
			tx.RemoveNodeProp(b, "missing") // removing an absent key is a no-op
			if err := tx.ReplaceNodeProps(b, map[string]any{"fresh": true}); err != nil {
				return nil, err
			}
			if err := tx.AddNodeLabel(a, "Extra"); err != nil {
				return nil, err
			}
			tx.RemoveNodeLabel(b, "Absent") // no-op for a label not present
			if err := tx.SetRelProp(r, "w", int64(7)); err != nil {
				return nil, err
			}
			tx.RemoveRelProp(r, "missing") // no-op
			if err := tx.ReplaceRelProps(r, map[string]any{"only": int64(1)}); err != nil {
				return nil, err
			}

			counts := []int{tx.NodeCount(), tx.RelCount()}
			na, nb := tx.Node(a), tx.Node(b)
			if na == nil || nb == nil {
				return nil, errors.New("tx Node returned nil for a live id")
			}
			nbProps := len(nb.Props)
			rel := tx.Rel(r)
			if rel == nil {
				return nil, errors.New("tx Rel returned nil for a live id")
			}
			idsByLabel := len(tx.NodeIDsByLabel("A"))
			idsByType := len(tx.RelIDsByType("KNOWS"))
			labels := tx.Labels()
			types := tx.Types()
			nbrOut := len(tx.Neighbors(a, graph.Outgoing, ""))
			nbrIn := len(tx.Neighbors(b, graph.Incoming, "KNOWS"))
			_ = TxWrite.String()
			_ = TxReadOnly.String()

			if err := tx.DeleteRel(r); err != nil {
				return nil, err
			}
			if err := tx.DeleteNode(b, false); err != nil {
				return nil, err
			}

			sum := counts[0] + counts[1] + nbProps + idsByLabel + idsByType + len(labels) + len(types) + nbrOut + nbrIn
			return [][]any{{int64(sum)}}, nil
		},
	})

	res := run(t, g, `CALL test.txTour() YIELD sum RETURN sum`)
	if res.RowCount() != 1 {
		t.Fatalf("expected one result row from the tx tour, got %d", res.RowCount())
	}
	// After commit: node a (A + Extra) remains; b was deleted; the relationship was deleted.
	if g.NodeCount() != 1 || g.RelCount() != 0 {
		t.Fatalf("unexpected post-tour graph: %d nodes, %d rels", g.NodeCount(), g.RelCount())
	}
}

// small helpers local to this file.
func containsLabel(labels []string, want string) bool {
	for _, l := range labels {
		if l == want {
			return true
		}
	}
	return false
}

func hasPropKey(props map[string]any, key string) bool {
	_, ok := props[key]
	return ok
}

// TestTxReadOnlyGuard verifies that every mutating Tx method is refused when a procedure runs in
// read-only mode, exercising each guard's error branch. It also drives all three built-ins so
// their bodies are covered.
func TestTxReadOnlyGuard(t *testing.T) {
	g := graph.New()
	if _, err := g.AddNode([]string{"Person"}, map[string]any{"a": int64(1)}); err != nil {
		t.Fatal(err)
	}
	ResetProcedures()

	RegisterFn(&Procedure{
		Name: "test.guardTour",
		Outs: []ProcOut{{Name: "count"}},
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			if tx.CanWrite() {
				return nil, errors.New("expected read-only mode")
			}
			var errs []string
			add := func(op string, err error) {
				if !strings.Contains(err.Error(), "read-only transaction") {
					errs = append(errs, op+": "+err.Error())
				}
			}
			_, e1 := tx.AddNode([]string{"X"}, map[string]any{})
			add("AddNode", e1)
			e2 := tx.SetNodeProp(1, "k", int64(1))
			add("SetNodeProp", e2)
			e3 := tx.RemoveNodeProp(1, "k")
			add("RemoveNodeProp", e3)
			e4 := tx.ReplaceNodeProps(1, map[string]any{})
			add("ReplaceNodeProps", e4)
			e5 := tx.AddNodeLabel(1, "L")
			add("AddNodeLabel", e5)
			e6 := tx.RemoveNodeLabel(1, "L")
			add("RemoveNodeLabel", e6)
			_, e7 := tx.AddRel("T", 1, 2, map[string]any{})
			add("AddRel", e7)
			e8 := tx.SetRelProp(1, "k", int64(1))
			add("SetRelProp", e8)
			e9 := tx.RemoveRelProp(1, "k")
			add("RemoveRelProp", e9)
			e10 := tx.ReplaceRelProps(1, map[string]any{})
			add("ReplaceRelProps", e10)
			e11 := tx.DeleteRel(1)
			add("DeleteRel", e11)
			e12 := tx.DeleteNode(1, false)
			add("DeleteNode", e12)
			if len(errs) > 0 {
				return nil, errors.New(strings.Join(errs, "; "))
			}
			return [][]any{{int64(tx.NodeCount())}}, nil
		},
	})

	res := run(t, g, `CALL test.guardTour() YIELD count RETURN count`)
	if got := col(res, 0); len(got) != 1 || got[0] != int64(1) {
		t.Fatalf("expected single-node count from guard tour (no writes applied), got %v", got)
	}

	// Drive all three built-ins so their bodies are exercised.
	if r := run(t, g, `CALL db.labels() YIELD label RETURN label`); !colHas(r, "Person") {
		t.Fatalf("db.labels missing Person: %v", col(r, 0))
	}
	if r := run(t, g, `CALL db.propertyKeys() YIELD propertyKey RETURN propertyKey`); !colHas(r, "a") {
		t.Fatalf("db.propertyKeys missing 'a': %v", col(r, 0))
	}
	if r := run(t, g, `CALL db.relationshipTypes()`); r == nil {
		t.Fatalf("db.relationshipTypes returned a nil result")
	}
}

func colHas(res *Result, want any) bool {
	for _, v := range col(res, 0) {
		if v == want {
			return true
		}
	}
	return false
}

// TestRegisterFnGuards exercises RegisterFn's defensive early returns and procedureIsWrite's
// not-found path.
func TestRegisterFnGuards(t *testing.T) {
	ResetProcedures()
	RegisterFn(nil)                            // nil spec is ignored
	RegisterFn(&Procedure{Name: ""})           // empty name is ignored
	RegisterFn(&Procedure{Name: "x", Fn: nil}) // nil body is ignored
	if _, ok := lookupProcedure("x"); ok {
		t.Fatalf("procedure with a nil body must not be registered")
	}
	if procedureIsWrite("definitely.not.registered") {
		t.Fatalf("an unknown procedure must not report as write-mode")
	}
	if n, ok := procParamCount("definitely.not.registered"); ok || n != 0 {
		t.Fatalf("procParamCount for an unknown procedure should be (0,false), got (%d,%v)", n, ok)
	}
}

func TestProcedureShowMetadataIsDerivedFromRegistry(t *testing.T) {
	ResetProcedures()
	t.Cleanup(ResetProcedures)
	args := []ProcParam{{Name: "value", Type: "STRING", Optional: true, Default: "fallback", Description: "input value", IsDeprecated: true}}
	outs := []ProcOut{{Name: "result", Type: "INTEGER", Description: "computed result"}}
	RegisterFn(&Procedure{
		Name: "test.metadata", Args: args, Outs: outs, BuiltIn: false,
		IsDeprecated: true, DeprecatedBy: "test.replacement",
		Fn: func(*Tx, []any) ([][]any, error) { return nil, nil },
	})
	args[0].Name = "mutated"
	outs[0].Type = "BOOLEAN"

	argumentDescription, ok := ProcedureArgumentDescription("test.metadata")
	if !ok || len(argumentDescription) != 1 {
		t.Fatalf("argument metadata = %#v, ok=%v", argumentDescription, ok)
	}
	argument := argumentDescription[0].(map[string]any)
	if argument["name"] != "value" || argument["type"] != "STRING" || argument["default"] != "DefaultParameterValue{value=fallback, type=STRING}" || argument["description"] != "input value" || argument["isDeprecated"] != true {
		t.Fatalf("argument description = %#v", argument)
	}
	returnDescription, ok := ProcedureReturnDescription("test.metadata")
	if !ok || len(returnDescription) != 1 {
		t.Fatalf("return metadata = %#v, ok=%v", returnDescription, ok)
	}
	returned := returnDescription[0].(map[string]any)
	if returned["name"] != "result" || returned["type"] != "INTEGER" || returned["description"] != "computed result" || returned["isDeprecated"] != false {
		t.Fatalf("return description = %#v", returned)
	}
	if procedure, ok := ProcedureForCypherVersion("test.metadata", "5"); !ok || !procedure.IsDeprecated || procedure.DeprecatedBy != "test.replacement" {
		t.Fatalf("deprecation metadata = %#v, ok=%v", procedure, ok)
	}
}
