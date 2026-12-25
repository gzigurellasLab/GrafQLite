package cypher

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestContextualProcedurePropertyReadsHonorBoostedExecution(t *testing.T) {
	const name = "tests.readprocedureproperty"
	ResetProcedures()
	t.Cleanup(ResetProcedures)
	RegisterContextualProcedure(&Procedure{
		Name: name,
		Args: []ProcParam{{Name: "entity", Type: "ANY"}},
		Outs: []ProcOut{{Name: "value", Type: "STRING"}},
	}, func(ctx ProcedureContext, args []any) ([][]any, error) {
		if _, leaked := args[0].(*graph.Node); leaked {
			return nil, fmt.Errorf("contextual procedure received an unwrapped graph node")
		}
		value, exists, err := ctx.Property(args[0], "secret")
		if err != nil {
			return nil, err
		}
		if !exists {
			return [][]any{{nil}}, nil
		}
		return [][]any{{value}}, nil
	})

	g := graph.New()
	id, err := g.AddNode([]string{"Document"}, graph.Properties{"secret": "classified"})
	if err != nil {
		t.Fatal(err)
	}
	filter := EntityPropertyAccessFilter(func(_ string, _ any, property string, _ *graph.Graph) (bool, error) {
		return property == "public", nil
	})
	query := mustParse(t, "CALL "+name+"($entity) YIELD value RETURN value")
	params := Params{"entity": g.Node(id), EntityPropertyAccessFilterParam: filter}
	ordinary, err := ExecParams(g, query, params)
	if err != nil || !reflect.DeepEqual(ordinary.Rows, [][]any{{nil}}) {
		t.Fatalf("ordinary contextual procedure read = %#v, err=%v; want hidden property", ordinary, err)
	}
	params[ProcedureBoostsParam] = map[string]bool{name: true}
	boosted, err := ExecParams(g, query, params)
	if err != nil || !reflect.DeepEqual(boosted.Rows, [][]any{{"classified"}}) {
		t.Fatalf("boosted contextual procedure read = %#v, err=%v; want classified property", boosted, err)
	}
}
