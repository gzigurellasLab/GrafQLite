package cypher

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/vectordb"
)

// --- built-in procedures ----------------------------------------------------------

func queryRelationshipVectorIndex(tx *Tx, args []any) ([][]any, error) {
	read, err := readVectorQuery(tx, "db.index.vector.queryRelationships", "RELATIONSHIP", args)
	if err != nil {
		return nil, err
	}
	index, k, query := read.index, read.limit, read.vector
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
	for _, rel := range tx.g.Rels() {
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
	scored = visibleHits(tx, scored, k, append([]string{index.Property}, index.FilterProperties...), func(hit scoredRelationship) any { return hit.rel })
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

// setVectorPropertyProcedure checks the arguments in the order of Neo4j.
func setVectorPropertyProcedure(tx *Tx, args []any, entity, procedure string) ([][]any, error) {
	call := callOfIndexProcedure(procedure, tx)
	for i, argument := range []string{entity, "key", "vector"} {
		if args[i] == nil {
			return nil, call.exception(javaNullPointer + "'" + argument + "' must not be null")
		}
	}
	coordinates, isList := queriedCoordinates(args[2])
	if !isList {
		return nil, call.exception(javaIllegalArgument + "'vector' must be a non-null numerical array")
	}
	vector, finite := toFloat32Vec(args[2])
	infinite := slices.ContainsFunc(vector, func(number float32) bool { return math.IsInf(float64(number), 0) || math.IsNaN(float64(number)) })
	if !finite || infinite || len(vector) == 0 {
		return nil, call.notFinite("Vector must only contain finite values", coordinates)
	}
	property := args[1].(string)
	if !validTokenName(property) {
		return nil, call.exception("org.neo4j.internal.kernel.api.exceptions.schema.IllegalTokenNameException: " + invalidTokenName("'"+property+"'"))
	}
	unknown := func(id uint64) error {
		return call.exception(fmt.Sprintf("org.neo4j.internal.kernel.api.exceptions.EntityNotFoundException: Unable to load %s %d.", strings.ToUpper(entity), id))
	}
	var err error
	switch entity := args[0].(type) {
	case *graph.Node:
		if entity.Deleted {
			return nil, unknown(entity.ID)
		}
		if err = tx.SetNodeProp(entity.ID, property, graph.Float32List(vector)); err == nil && property == nodeVectorProp {
			syncNodeVector(tx.g, entity.ID)
		}
	case *graph.Relationship:
		if entity.Deleted {
			return nil, unknown(entity.ID)
		}
		err = tx.SetRelProp(entity.ID, property, graph.Float32List(vector))
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", procedure, err)
	}
	return nil, nil
}
