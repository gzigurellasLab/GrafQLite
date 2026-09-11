// Package vectordb provides native, disk-persistent approximate nearest-neighbor (ANN) search that is integrated into the
// graph database's storage engine and transaction manager. Vectors are first-class entities referenced by node ID; they live in a
// dedicated binary segment store (kept separate from node/relationship records to avoid per-record deserialization overhead) and
// are indexed for sub-linear similarity search by an on-disk HNSW graph.
package vectordb

import "math"

// Metric selects the distance function used both by the `<->` operator and by the ANN index, so exact and approximate results
// agree in ordering. Lower distance means more similar.
type Metric int

const (
	// Cosine ranks vectors by cosine similarity; 0 is identical direction, 2 opposite. Standard for embeddings.
	Cosine Metric = iota
	// L2 ranks vectors by squared Euclidean distance.
	L2
	// InnerProduct ranks vectors by negative dot product (higher overlap = lower score).
	InnerProduct
)

// Name returns a stable textual label for the metric, used in index files and diagnostics.
func (m Metric) Name() string {
	switch m {
	case Cosine:
		return "cosine"
	case L2:
		return "l2"
	case InnerProduct:
		return "inner_product"
	default:
		return "cosine"
	}
}

// Distance computes the distance between a and b under metric m. The inputs must have equal, non-zero length; otherwise it
// returns +Inf so callers treat mismatched vectors as maximally dissimilar rather than panicking mid-scan.
func Distance(m Metric, a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return math.Inf(1)
	}
	switch m {
	case L2:
		var s float64
		for i := range a {
			d := float64(a[i]) - float64(b[i])
			s += d * d
		}
		return s
	case InnerProduct:
		var s float64
		for i := range a {
			s += float64(a[i]) * float64(b[i])
		}
		return -s
	default: // Cosine
		var dot, na, nb float64
		for i := range a {
			dot += float64(a[i]) * float64(b[i])
			na += float64(a[i]) * float64(a[i])
			nb += float64(b[i]) * float64(b[i])
		}
		if na == 0 || nb == 0 {
			return math.Inf(1)
		}
		cos := dot / (math.Sqrt(na) * math.Sqrt(nb))
		// Clamp against tiny numeric overshoot before the final transform.
		if cos > 1 {
			cos = 1
		} else if cos < -1 {
			cos = -1
		}
		return 1 - cos
	}
}
