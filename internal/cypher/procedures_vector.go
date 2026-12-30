package cypher

import (
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/vectordb"
	"math"
	"sort"
	"strings"
)

func vectorIndexLabels(index graph.VectorIndex) []string {
	if len(index.Labels) > 0 {
		return index.Labels
	}
	if index.Label != "" {
		return []string{index.Label}
	}
	return nil
}

// registerVectorBuiltinsLocked registers the vector built-ins. Caller holds procMu.
func registerVectorBuiltinsLocked() {
	storeUnlocked(&Procedure{
		Name:        "db.index.vector.createNodeIndex",
		Description: "Create a named node vector index for the specified label and property with the given vector dimensionality using either the EUCLIDEAN or COSINE similarity function.\nBoth similarity functions are case-insensitive.\nUse the `db.index.vector.queryNodes` procedure to query the named index.\n",
		Args: []ProcParam{
			{Name: "indexName", Type: "STRING", Description: "indexName :: STRING"},
			{Name: "label", Type: "STRING", Description: "label :: STRING"},
			{Name: "propertyKey", Type: "STRING", Description: "propertyKey :: STRING"},
			{Name: "vectorDimension", Type: "INTEGER", Description: "vectorDimension :: INTEGER"},
			{Name: "vectorSimilarityFunction", Type: "STRING", Description: "vectorSimilarityFunction :: STRING"},
		},
		Mode: TxWrite, DisplayMode: "SCHEMA", BuiltIn: true,
		IsDeprecated: true, DeprecatedBy: "CREATE VECTOR INDEX", Options: map[string]any{"deprecated": true},
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			return nil, fmt.Errorf("db.index.vector.createNodeIndex must be invoked through a database query")
		},
	})
	storeUnlocked(&Procedure{
		Name:        "db.create.setNodeVectorProperty",
		Description: "Set a vector property on a given node in a more space efficient representation than Cypher's SET.",
		Args: []ProcParam{
			{Name: "node", Type: "NODE", Description: "The node on which the new property will be stored."},
			{Name: "key", Type: "STRING", Description: "The name of the new property."},
			{Name: "vector", Type: "ANY", Description: "The object containing the embedding."},
		},
		Mode:          TxWrite,
		PreflightSafe: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			return setVectorPropertyProcedure(tx, args, true, "db.create.setNodeVectorProperty")
		},
	})
	storeUnlocked(&Procedure{
		Name:        "db.create.setRelationshipVectorProperty",
		Description: "Set a vector property on a given relationship in a more space efficient representation than Cypher's SET.",
		Args: []ProcParam{
			{Name: "relationship", Type: "RELATIONSHIP", Description: "The relationship on which the new property will be stored."},
			{Name: "key", Type: "STRING", Description: "The name of the new property."},
			{Name: "vector", Type: "ANY", Description: "The object containing the embedding."},
		},
		Mode:          TxWrite,
		PreflightSafe: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			return setVectorPropertyProcedure(tx, args, false, "db.create.setRelationshipVectorProperty")
		},
	})
	storeUnlocked(&Procedure{
		Name:         "db.create.setVectorProperty",
		Description:  "Set a vector property on a given node in a more space efficient representation than Cypher's SET.",
		IsDeprecated: true, DeprecatedBy: "db.create.setNodeVectorProperty", Options: map[string]any{"deprecated": true},
		Args: []ProcParam{
			{Name: "node", Type: "NODE", Description: "The node on which the new property will be stored."},
			{Name: "key", Type: "STRING", Description: "The name of the new property."},
			{Name: "vector", Type: "ANY", Description: "The object containing the embedding."},
		},
		Outs:          []ProcOut{{Name: "node", Type: "NODE", Description: "The node on which the vector property was set."}},
		Mode:          TxWrite,
		PreflightSafe: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			if _, err := setVectorPropertyProcedure(tx, args, true, "db.create.setVectorProperty"); err != nil {
				return nil, err
			}
			return [][]any{{tx.Node(args[0].(*graph.Node).ID)}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:         "db.index.vector.queryNodes",
		Description:  "Query the given node vector index.\nReturns requested number of nearest neighbors to the provided query vector,\nand their similarity score to that query vector, based on the configured similarity function for the index.\nThe similarity score is a value between [0, 1]; where 0 indicates least similar, 1 most similar.\n",
		IsDeprecated: true, DeprecatedBy: "SEARCH", Options: map[string]any{"deprecated": true},
		Args: []ProcParam{
			{Name: "indexName", Type: "STRING", Description: "The name of the vector index."},
			{Name: "numberOfNearestNeighbours", Type: "INTEGER", Description: "The size of the vector neighbourhood."},
			{Name: "query", Type: "ANY", Description: "The object to find approximate matches for."},
		},
		Outs: []ProcOut{
			{Name: "node", Type: "NODE", Description: "A node which contains a vector property similar to the query object."},
			{Name: "score", Type: "FLOAT", Description: "The score measuring how similar the node property is to the query object."},
		},
		Mode:    TxReadOnly,
		BuiltIn: true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			if len(args) != 3 {
				return nil, fmt.Errorf("db.index.vector.queryNodes: expected index name, k and query vector")
			}
			name, ok := args[0].(string)
			if !ok || strings.TrimSpace(name) == "" {
				return nil, fmt.Errorf("db.index.vector.queryNodes: index name must be a non-empty string")
			}
			index, ok := tx.VectorIndex(name)
			if !ok {
				return nil, fmt.Errorf("db.index.vector.queryNodes: index %q does not exist", name)
			}
			k := 0
			switch value := args[1].(type) {
			case int64:
				k = int(value)
			case int:
				k = value
			default:
				return nil, fmt.Errorf("db.index.vector.queryNodes: k must be an integer")
			}
			if k <= 0 {
				return nil, fmt.Errorf("db.index.vector.queryNodes: k must be positive")
			}
			vector, ok := toFloat32Vec(args[2])
			if !ok || len(vector) == 0 {
				return nil, fmt.Errorf("db.index.vector.queryNodes: query vector must be a non-empty numeric list")
			}
			if index.Dimensions > 0 && len(vector) != index.Dimensions {
				return nil, fmt.Errorf("db.index.vector.queryNodes: query vector has dimension %d, index requires %d", len(vector), index.Dimensions)
			}
			metric := vectordb.Cosine
			switch index.Similarity {
			case "euclidean", "l2":
				metric = vectordb.L2
			case "inner_product":
				metric = vectordb.InnerProduct
			}
			type scoredNode struct {
				node   *graph.Node
				vector []float32
				dist   float64
				score  float64
			}
			scored := make([]scoredNode, 0)
			for _, node := range tx.Nodes() {
				if err := tx.CheckCancelled(); err != nil {
					return nil, err
				}
				if node == nil || node.Deleted || !nodeHasAnyLabel(node, vectorIndexLabels(index)) {
					continue
				}
				candidate, valid := toFloat32Vec(node.Props[index.Property])
				if !valid || (index.Dimensions > 0 && len(candidate) != index.Dimensions) {
					continue
				}
				distance := vectordb.Distance(metric, vector, candidate)
				if math.IsInf(distance, 0) {
					continue
				}
				scored = append(scored, scoredNode{node: node, vector: candidate, dist: distance})
			}
			var quantizer vectorScoreQuantizer
			if quantizedVectorIndex(index) {
				vectors := make([][]float32, 0, len(scored))
				for _, hit := range scored {
					vectors = append(vectors, hit.vector)
				}
				quantizer = newVectorScoreQuantizer(vectors, metric)
			}
			if quantizer != nil {
				for i := range scored {
					if score, ok := quantizer.score(vector, scored[i].vector); ok {
						scored[i].score = score
					}
				}
				sort.SliceStable(scored, func(i, j int) bool {
					if scored[i].score == scored[j].score {
						return scored[i].node.ID < scored[j].node.ID
					}
					return scored[i].score > scored[j].score
				})
			} else {
				sort.SliceStable(scored, func(i, j int) bool {
					if scored[i].dist == scored[j].dist {
						return scored[i].node.ID < scored[j].node.ID
					}
					return scored[i].dist < scored[j].dist
				})
			}
			if len(scored) > k {
				scored = scored[:k]
			}
			out := make([][]any, 0, len(scored))
			for _, hit := range scored {
				score := vectorSimilarityScore(metric, hit.dist)
				if quantizer != nil {
					score = hit.score
				}
				out = append(out, []any{hit.node, score})
			}
			return out, nil
		},
	})

	storeUnlocked(&Procedure{
		Name:         "db.index.vector.queryRelationships",
		Description:  "Query the given relationship vector index.\nReturns requested number of nearest neighbors to the provided query vector,\nand their similarity score to that query vector, based on the configured similarity function for the index.\nThe similarity score is a value between [0, 1]; where 0 indicates least similar, 1 most similar.\n",
		IsDeprecated: true, DeprecatedBy: "SEARCH", Options: map[string]any{"deprecated": true},
		Args: []ProcParam{
			{Name: "indexName", Type: "STRING", Description: "The name of the vector index."},
			{Name: "numberOfNearestNeighbours", Type: "INTEGER", Description: "The size of the vector neighbourhood."},
			{Name: "query", Type: "ANY", Description: "The object to find approximate matches for."},
		},
		Outs: []ProcOut{
			{Name: "relationship", Type: "RELATIONSHIP", Description: "A relationship which contains a vector property similar to the query object."},
			{Name: "score", Type: "FLOAT", Description: "The score measuring how similar the relationship property is to the query object."},
		},
		Mode:    TxReadOnly,
		BuiltIn: true,
		Fn:      queryRelationshipVectorIndex,
	})

}
