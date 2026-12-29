package cypher

import (
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/vectordb"
	"math"
	"sort"
	"strings"
)

// --- built-in procedures ----------------------------------------------------------

func queryRelationshipVectorIndex(tx *Tx, args []any) ([][]any, error) {
	if len(args) != 3 {
		return nil, fmt.Errorf("db.index.vector.queryRelationships: expected index name, k and query vector")
	}
	name, ok := args[0].(string)
	if !ok || strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("db.index.vector.queryRelationships: index name must be a non-empty string")
	}
	index, ok := tx.VectorIndex(name)
	if !ok || index.EntityType != "RELATIONSHIP" {
		return nil, fmt.Errorf("db.index.vector.queryRelationships: index %q does not exist", name)
	}
	k, ok := args[1].(int64)
	if !ok {
		if value, isInt := args[1].(int); isInt {
			k = int64(value)
		} else {
			return nil, fmt.Errorf("db.index.vector.queryRelationships: k must be an integer")
		}
	}
	if k <= 0 {
		return nil, fmt.Errorf("db.index.vector.queryRelationships: k must be positive")
	}
	query, ok := toFloat32Vec(args[2])
	if !ok || len(query) == 0 {
		return nil, fmt.Errorf("db.index.vector.queryRelationships: query vector must be a non-empty numeric list")
	}
	if index.Dimensions > 0 && len(query) != index.Dimensions {
		return nil, fmt.Errorf("db.index.vector.queryRelationships: query vector has dimension %d, index requires %d", len(query), index.Dimensions)
	}
	metric := vectordb.Cosine
	if index.Similarity == "euclidean" || index.Similarity == "l2" {
		metric = vectordb.L2
	} else if index.Similarity == "inner_product" {
		metric = vectordb.InnerProduct
	}
	type scoredRelationship struct {
		rel    *graph.Relationship
		vector []float32
		dist   float64
		score  float64
	}
	scored := make([]scoredRelationship, 0)
	for _, rel := range tx.Rels() {
		if err := tx.CheckCancelled(); err != nil {
			return nil, err
		}
		if rel == nil || rel.Deleted || !containsString(index.RelationshipTypes, rel.Type) {
			continue
		}
		vector, valid := toFloat32Vec(rel.Props[index.Property])
		if !valid || (index.Dimensions > 0 && len(vector) != index.Dimensions) {
			continue
		}
		distance := vectordb.Distance(metric, query, vector)
		if math.IsInf(distance, 0) {
			continue
		}
		scored = append(scored, scoredRelationship{rel: rel, vector: vector, dist: distance})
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
			if score, ok := quantizer.score(query, scored[i].vector); ok {
				scored[i].score = score
			}
		}
		sort.SliceStable(scored, func(i, j int) bool {
			if scored[i].score == scored[j].score {
				return scored[i].rel.ID < scored[j].rel.ID
			}
			return scored[i].score > scored[j].score
		})
	} else {
		sort.SliceStable(scored, func(i, j int) bool {
			if scored[i].dist == scored[j].dist {
				return scored[i].rel.ID < scored[j].rel.ID
			}
			return scored[i].dist < scored[j].dist
		})
	}
	if int64(len(scored)) > k {
		scored = scored[:k]
	}
	out := make([][]any, 0, len(scored))
	for _, hit := range scored {
		score := vectorSimilarityScore(metric, hit.dist)
		if quantizer != nil {
			score = hit.score
		}
		out = append(out, []any{hit.rel, score})
	}
	return out, nil
}

// vectorSimilarityScore converts the engine's ascending distance into the
// score exposed by Neo4j's vector procedures. Cosine distance is 1-cosine,
// while Neo4j maps it to 1-distance/2 so the public score remains in [0, 1]
// even for opposite vectors. Euclidean distance is squared L2, whose public
// score is 1/(1+distance).
func vectorSimilarityScore(metric vectordb.Metric, distance float64) float64 {
	switch metric {
	case vectordb.Cosine:
		// Neo4j's vector score is materialized as a JVM float. Preserve that
		// precision at the Bolt boundary instead of leaking float64-only
		// rounding differences into differential comparisons.
		score := float64(float32(1 - distance/2))
		if score > 1 {
			return 1
		}
		if score < 0 {
			return 0
		}
		return score
	case vectordb.L2:
		return 1 / (1 + distance)
	case vectordb.InnerProduct:
		return maximumInnerProductScore(float32(-distance))
	default:
		return 0
	}
}

// maximumInnerProductScore maps a raw dot product to Lucene's non-negative
// maximum-inner-product score. Positive dot products retain their magnitude;
// negative products are compressed into (0, 1].
func maximumInnerProductScore(dot float32) float64 {
	if dot < 0 {
		return float64(1 / (1 - dot))
	}
	return float64(dot + 1)
}

func setVectorPropertyProcedure(tx *Tx, args []any, node bool, procedure string) ([][]any, error) {
	if len(args) != 3 {
		return nil, fmt.Errorf("%s: expected entity, property name and vector", procedure)
	}
	property, ok := args[1].(string)
	if !ok || strings.TrimSpace(property) == "" {
		return nil, fmt.Errorf("%s: property name must be a non-empty string", procedure)
	}
	vector, ok := toFloat32Vec(args[2])
	if !ok || len(vector) == 0 {
		return nil, fmt.Errorf("%s: vector must be a non-empty numeric list", procedure)
	}
	stored := graph.Float32List(vector)
	if node {
		entity, valid := args[0].(*graph.Node)
		if !valid || entity == nil || entity.Deleted {
			return nil, fmt.Errorf("%s: first argument must be a live node", procedure)
		}
		if err := tx.SetNodeProp(entity.ID, property, stored); err != nil {
			return nil, fmt.Errorf("%s: %w", procedure, err)
		}
		if property == nodeVectorProp {
			syncNodeVector(tx.g, entity.ID)
		}
		return nil, nil
	}
	entity, valid := args[0].(*graph.Relationship)
	if !valid || entity == nil || entity.Deleted {
		return nil, fmt.Errorf("%s: first argument must be a live relationship", procedure)
	}
	if err := tx.SetRelProp(entity.ID, property, stored); err != nil {
		return nil, fmt.Errorf("%s: %w", procedure, err)
	}
	return nil, nil
}
