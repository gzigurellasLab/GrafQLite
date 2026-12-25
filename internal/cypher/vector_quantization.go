package cypher

import (
	"math"
	"sort"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/vectordb"
)

// scalarVectorQuantizer mirrors the legacy Lucene 7-bit scalar quantizer used
// by Neo4j's quantized vector index. It is deliberately local: Lucene remains
// an offline parity oracle, not a runtime dependency.
type scalarVectorQuantizer struct {
	metric       vectordb.Metric
	min, max     float32
	alpha, scale float32
}

type vectorScoreQuantizer interface {
	score(query, candidate []float32) (float64, bool)
}

// optimizedScalarVectorQuantizer mirrors Lucene's post-legacy scalar profile
// used by current Neo4j vector indexes. Unlike the legacy profile above, it
// computes a normalized segment centroid and an optimized interval for each
// vector, then applies the stored corrective terms during scoring.
type optimizedScalarVectorQuantizer struct {
	metric     vectordb.Metric
	centroid   []float32
	centroidDP float32
	bits       int
	lambda     float32
	iterations int
}

var optimizedMSEGrid = [][2]float32{
	{-0.798, 0.798}, {-1.493, 1.493}, {-2.051, 2.051}, {-2.514, 2.514},
	{-2.916, 2.916}, {-3.278, 3.278}, {-3.611, 3.611}, {-3.922, 3.922},
}

func newOptimizedScalarVectorQuantizer(vectors [][]float32, metric vectordb.Metric) *optimizedScalarVectorQuantizer {
	if len(vectors) == 0 || metric == vectordb.InnerProduct {
		return nil
	}
	dim := len(vectors[0])
	centroid := make([]float32, dim)
	count := 0
	for _, vector := range vectors {
		if len(vector) != dim {
			continue
		}
		prepared := append([]float32(nil), vector...)
		if metric == vectordb.Cosine {
			if !normalizeFloat32(prepared) {
				continue
			}
		}
		for i, value := range prepared {
			centroid[i] += value
		}
		count++
	}
	if count == 0 {
		return nil
	}
	for i := range centroid {
		centroid[i] /= float32(count)
	}
	if metric == vectordb.Cosine && !normalizeFloat32(centroid) {
		return nil
	}
	var centroidDP float32
	for _, value := range centroid {
		centroidDP += value * value
	}
	return &optimizedScalarVectorQuantizer{metric: metric, centroid: centroid, centroidDP: centroidDP, bits: 7, lambda: 0.1, iterations: 5}
}

// newVectorScoreQuantizer selects the current Neo4j-compatible scalar profile
// for cosine/L2 indexes. The older quantizer remains the fallback for metrics
// without an optimized Lucene profile, including GrafQLite's inner-product
// extension.
func newVectorScoreQuantizer(vectors [][]float32, metric vectordb.Metric) vectorScoreQuantizer {
	if optimized := newOptimizedScalarVectorQuantizer(vectors, metric); optimized != nil {
		return optimized
	}
	legacy := newScalarVectorQuantizer(vectors, metric)
	if legacy == nil {
		return nil
	}
	return legacy
}

func normalizeFloat32(vector []float32) bool {
	var norm float64
	for _, value := range vector {
		norm += float64(value) * float64(value)
	}
	if norm == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) {
		return false
	}
	norm = math.Sqrt(norm)
	for i := range vector {
		vector[i] = float32(float64(vector[i]) / norm)
	}
	return true
}

type optimizedQuantizedVector struct {
	values       []int
	lower, upper float32
	componentSum int
	additional   float32
}

func (q *optimizedScalarVectorQuantizer) quantize(vector []float32) (optimizedQuantizedVector, bool) {
	if len(vector) != len(q.centroid) {
		return optimizedQuantizedVector{}, false
	}
	prepared := append([]float32(nil), vector...)
	if q.metric == vectordb.Cosine && !normalizeFloat32(prepared) {
		return optimizedQuantizedVector{}, false
	}
	centered := make([]float32, len(prepared))
	var norm2, mean, minValue, maxValue float64
	minValue = math.MaxFloat64
	maxValue = -math.MaxFloat64
	for i, value := range prepared {
		if q.metric == vectordb.Cosine {
			// cosine quantization is centered on the normalized segment centroid
			centered[i] = value - q.centroid[i]
		} else {
			centered[i] = value - q.centroid[i]
		}
		f := float64(centered[i])
		delta := f - mean
		mean += delta / float64(i+1)
		norm2 += f * f
		if f < minValue {
			minValue = f
		}
		if f > maxValue {
			maxValue = f
		}
	}
	if len(centered) == 0 || norm2 == 0 {
		return optimizedQuantizedVector{}, false
	}
	variance := 0.0
	for _, value := range centered {
		delta := float64(value) - mean
		variance += delta * delta
	}
	variance /= float64(len(centered))
	std := float32(math.Sqrt(variance))
	grid := optimizedMSEGrid[q.bits-1]
	lower := float32(math.Max(minValue, float64(grid[0]*std+float32(mean))))
	upper := float32(math.Min(maxValue, float64(grid[1]*std+float32(mean))))
	points := 1 << q.bits
	lower, upper = q.optimizeInterval(centered, lower, upper, points, float32(norm2))
	step := (upper - lower) / float32(points-1)
	if step == 0 || math.IsNaN(float64(step)) {
		return optimizedQuantizedVector{}, false
	}
	values := make([]int, len(centered))
	sum := 0
	for i, value := range centered {
		clipped := float32(math.Max(float64(lower), math.Min(float64(upper), float64(value))))
		assignment := int(math.Floor(float64((clipped-lower)/step) + 0.5))
		if assignment < 0 {
			assignment = 0
		}
		if assignment >= points {
			assignment = points - 1
		}
		values[i], sum = assignment, sum+assignment
	}
	var additional float32
	if q.metric == vectordb.L2 {
		additional = float32(norm2)
	} else {
		for i, value := range prepared {
			additional += value * q.centroid[i]
		}
	}
	return optimizedQuantizedVector{values: values, lower: lower, upper: upper, componentSum: sum, additional: additional}, true
}

func (q *optimizedScalarVectorQuantizer) optimizeInterval(vector []float32, lower, upper float32, points int, norm2 float32) (float32, float32) {
	if upper <= lower || norm2 == 0 {
		return lower, upper
	}
	loss := func(a, b float32) float64 {
		step := float64(b-a) / float64(points-1)
		if step == 0 {
			return math.Inf(1)
		}
		var xe, e float64
		for _, value := range vector {
			clipped := math.Max(float64(a), math.Min(float64(b), float64(value)))
			quantized := float64(a) + step*math.Floor((clipped-float64(a))/step+0.5)
			error := float64(value) - quantized
			xe += float64(value) * error
			e += error * error
		}
		return float64(1-q.lambda)*xe*xe/float64(norm2) + float64(q.lambda)*e
	}
	initial := loss(lower, upper)
	for i := 0; i < q.iterations; i++ {
		stepInv := float32(points-1) / (upper - lower)
		var daa, dab, dbb, dax, dbx float64
		for _, value := range vector {
			clipped := float32(math.Max(float64(lower), math.Min(float64(upper), float64(value))))
			k := math.Floor(float64((clipped-lower)*stepInv) + 0.5)
			s := k / float64(points-1)
			daa += (1 - s) * (1 - s)
			dab += (1 - s) * s
			dbb += s * s
			dax += float64(value) * (1 - s)
			dbx += float64(value) * s
		}
		scale := float64(1-q.lambda) / float64(norm2)
		m0 := scale*dax*dax + float64(q.lambda)*daa
		m1 := scale*dax*dbx + float64(q.lambda)*dab
		m2 := scale*dbx*dbx + float64(q.lambda)*dbb
		determinant := m0*m2 - m1*m1
		if determinant == 0 {
			break
		}
		nextLower := float32((m2*dax - m1*dbx) / determinant)
		nextUpper := float32((m0*dbx - m1*dax) / determinant)
		if math.Abs(float64(lower-nextLower)) < 1e-8 && math.Abs(float64(upper-nextUpper)) < 1e-8 {
			break
		}
		nextLoss := loss(nextLower, nextUpper)
		if nextLoss > initial || math.IsNaN(nextLoss) {
			break
		}
		lower, upper, initial = nextLower, nextUpper, nextLoss
	}
	return lower, upper
}

func (q *optimizedScalarVectorQuantizer) score(query, candidate []float32) (float64, bool) {
	queryValue, ok := q.quantize(query)
	if !ok {
		return 0, false
	}
	candidateValue, ok := q.quantize(candidate)
	if !ok || len(queryValue.values) != len(candidateValue.values) {
		return 0, false
	}
	queryScale := (queryValue.upper - queryValue.lower) / 127
	candidateScale := (candidateValue.upper - candidateValue.lower) / 127
	var dot float32
	for i, value := range queryValue.values {
		dot += float32(value * candidateValue.values[i])
	}
	score := queryValue.lower*candidateValue.lower*float32(len(queryValue.values)) +
		candidateValue.lower*queryScale*float32(queryValue.componentSum) +
		queryValue.lower*candidateScale*float32(candidateValue.componentSum) +
		queryScale*candidateScale*dot
	if q.metric == vectordb.L2 {
		distance := queryValue.additional + candidateValue.additional - 2*score
		if distance < 0 {
			distance = 0
		}
		return float64(float32(1) / (1 + distance)), true
	}
	score += queryValue.additional + candidateValue.additional - q.centroidDP
	if score < -1 {
		score = -1
	} else if score > 1 {
		score = 1
	}
	return float64((1 + score) / 2), true
}

func quantizedVectorIndex(index graph.VectorIndex) bool {
	if index.QuantizationType == "none" || index.QuantizationType == "binary" {
		return false
	}
	if index.QuantizationEnabled == nil {
		return true // Neo4j 5.23+ default
	}
	return *index.QuantizationEnabled
}

func binaryVectorIndex(index graph.VectorIndex) bool {
	if index.QuantizationType != "binary" {
		return false
	}
	return index.QuantizationEnabled == nil || *index.QuantizationEnabled
}

func newScalarVectorQuantizer(vectors [][]float32, metric vectordb.Metric) *scalarVectorQuantizer {
	if metric != vectordb.Cosine && metric != vectordb.L2 && metric != vectordb.InnerProduct || len(vectors) == 0 {
		return nil
	}
	values := make([]float32, 0)
	for _, vector := range vectors {
		prepared, ok := prepareQuantizedVector(vector, metric)
		if !ok {
			continue
		}
		values = append(values, prepared...)
	}
	if len(values) == 0 {
		return nil
	}
	sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
	selectorIndex := int(float32(len(values))*(1-0.95)/2 + 0.5)
	if selectorIndex*2 >= len(values) {
		selectorIndex = 0
	}
	minValue, maxValue := values[selectorIndex], values[len(values)-selectorIndex-1]
	if minValue == maxValue {
		minValue -= 127
		maxValue += 127
	}
	return &scalarVectorQuantizer{metric: metric, min: minValue, max: maxValue, alpha: (maxValue - minValue) / 127, scale: 127 / (maxValue - minValue)}
}

func prepareQuantizedVector(vector []float32, metric vectordb.Metric) ([]float32, bool) {
	prepared := append([]float32(nil), vector...)
	if metric != vectordb.Cosine {
		return prepared, true
	}
	var norm float32
	for _, value := range prepared {
		norm += value * value
	}
	if norm == 0 || math.IsNaN(float64(norm)) || math.IsInf(float64(norm), 0) {
		return nil, false
	}
	norm = float32(math.Sqrt(float64(norm)))
	for i := range prepared {
		prepared[i] /= norm
	}
	return prepared, true
}

func (q *scalarVectorQuantizer) quantize(vector []float32) ([]uint8, float32, bool) {
	prepared, ok := prepareQuantizedVector(vector, q.metric)
	if !ok || len(prepared) == 0 {
		return nil, 0, false
	}
	quantized := make([]uint8, len(prepared))
	var correction float32
	for i, value := range prepared {
		dx := value - q.min
		clamped := float32(math.Max(float64(q.min), math.Min(float64(q.max), float64(value)))) - q.min
		rounded := int(math.Floor(float64(q.scale*clamped) + 0.5))
		if rounded < 0 {
			rounded = 0
		} else if rounded > 127 {
			rounded = 127
		}
		dxq := float32(rounded) * q.alpha
		correction += q.min*(value-q.min/2) + (dx-dxq)*dxq
		quantized[i] = uint8(rounded)
	}
	return quantized, correction, true
}

func (q *scalarVectorQuantizer) score(query, candidate []float32) (float64, bool) {
	queryBytes, queryCorrection, ok := q.quantize(query)
	if !ok {
		return 0, false
	}
	candidateBytes, candidateCorrection, ok := q.quantize(candidate)
	if !ok || len(queryBytes) != len(candidateBytes) {
		return 0, false
	}
	if q.metric == vectordb.L2 {
		var distance float32
		for i := range queryBytes {
			delta := float32(int(queryBytes[i]) - int(candidateBytes[i]))
			distance += delta * delta
		}
		distance *= q.alpha * q.alpha
		return float64(float32(1) / (float32(1) + distance)), true
	}
	var dot int
	for i := range queryBytes {
		dot += int(queryBytes[i]) * int(candidateBytes[i])
	}
	adjusted := float32(dot)*q.alpha*q.alpha + queryCorrection + candidateCorrection
	if q.metric == vectordb.InnerProduct {
		return maximumInnerProductScore(adjusted), true
	}
	score := float32((float32(1) + adjusted) / 2)
	if score < 0 {
		score = 0
	} else if score > 1 {
		score = 1
	}
	return float64(score), true
}
