package cypher

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func fnVector(args []any) (any, error) {
	if len(args) != 3 {
		return nil, fmt.Errorf("cypher: vector() takes three arguments")
	}
	if args[0] == nil || args[1] == nil || args[2] == nil {
		return nil, nil
	}
	dimension, ok := vectorDimension(args[1])
	if !ok || dimension <= 0 || dimension > 4096 {
		return nil, fmt.Errorf("cypher: vector() dimension must be an integer between 1 and 4096")
	}
	coordinateType, ok := args[2].(string)
	if !ok {
		return nil, fmt.Errorf("cypher: vector() coordinate type must be one of INTEGER64, INTEGER32, INTEGER16, INTEGER8, FLOAT64, or FLOAT32")
	}
	coordinateType = strings.ToUpper(coordinateType)
	allowed := map[string]bool{"INTEGER64": true, "INTEGER32": true, "INTEGER16": true, "INTEGER8": true, "FLOAT64": true, "FLOAT32": true}
	if !allowed[coordinateType] {
		return nil, fmt.Errorf("cypher: unsupported vector() coordinate type %q", coordinateType)
	}
	values, err := vectorInputValues(args[0])
	if err != nil {
		return nil, err
	}
	if len(values) != dimension {
		return nil, fmt.Errorf("cypher: vector() dimension is %d, but input contains %d coordinates", dimension, len(values))
	}
	if coordinateType == "FLOAT32" {
		coordinates := make([]any, dimension)
		for index, value := range values {
			number, ok := vectorNumber(value)
			if !ok || math.IsNaN(number) || math.IsInf(number, 0) || math.Abs(number) > math.MaxFloat32 {
				return nil, fmt.Errorf("cypher: vector() coordinate %d is not a finite FLOAT32", index)
			}
			coordinates[index] = float32(number)
		}
		return graph.NewVector(coordinateType, coordinates), nil
	}
	coordinates := make([]any, dimension)
	for index, value := range values {
		if strings.HasPrefix(coordinateType, "INTEGER") {
			integer, ok := vectorInteger(value, coordinateType)
			if !ok {
				return nil, fmt.Errorf("cypher: vector() coordinate %d overflows %s", index, coordinateType)
			}
			coordinates[index] = integer
			continue
		}
		number, ok := vectorNumber(value)
		if !ok || math.IsNaN(number) || math.IsInf(number, 0) {
			return nil, fmt.Errorf("cypher: vector() coordinate %d is not finite numeric data", index)
		}
		coordinates[index] = number
	}
	return graph.NewVector(coordinateType, coordinates), nil
}

// vectorText writes a vector as the call that makes it.
func vectorText(vector graph.Vector) string {
	coordinates := vector.Coordinates()
	texts := make([]string, len(coordinates))
	for i, coordinate := range coordinates {
		if number, isFloat32 := coordinate.(float32); isFloat32 {
			// The shortest text of the 32 bits, and not of the value with 64.
			coordinate, _ = strconv.ParseFloat(strconv.FormatFloat(float64(number), 'g', -1, 32), 64)
		}
		texts[i] = neo4jStringify(coordinate)
	}
	return fmt.Sprintf("vector([%s], %d, %s)", strings.Join(texts, ", "), len(texts), vector.CoordinateType())
}

// compareVectors orders vectors by coordinate type, dimension and coordinates.
func compareVectors(a, b graph.Vector) int {
	first, second := a.Coordinates(), b.Coordinates()
	typeOrder := func(v graph.Vector) int { return slices.Index(vectorCoordinateNames, v.CoordinateType()) }
	order := cmp.Or(cmp.Compare(typeOrder(a), typeOrder(b)), cmp.Compare(len(first), len(second)))
	if order != 0 {
		return order
	}
	return slices.CompareFunc(first, second, func(x, y any) int {
		if left, isInteger := x.(int64); isInteger {
			return cmp.Compare(left, y.(int64))
		}
		left, _ := vectorNumber(x)
		right, _ := vectorNumber(y)
		return cmp.Compare(left, right)
	})
}

// vectorInteger converts a coordinate and cuts off its decimal places.
func vectorInteger(value any, coordinateType string) (int64, bool) {
	bits := map[string]int{"INTEGER8": 8, "INTEGER16": 16, "INTEGER32": 32, "INTEGER64": 64}[coordinateType]
	if bits == 0 {
		return 0, false
	}
	var integer int64
	switch number := value.(type) {
	case int:
		integer = int64(number)
	case int64:
		integer = number
	case float32:
		f := float64(number)
		if math.IsNaN(f) || math.IsInf(f, 0) || f < math.Ldexp(1, bits-1)*-1 || f >= math.Ldexp(1, bits-1) {
			return 0, false
		}
		integer = int64(number)
	case float64:
		if math.IsNaN(number) || math.IsInf(number, 0) || number < math.Ldexp(1, bits-1)*-1 || number >= math.Ldexp(1, bits-1) {
			return 0, false
		}
		integer = int64(number)
	default:
		return 0, false
	}
	if bits < 64 {
		limit := int64(1) << (bits - 1)
		if integer < -limit || integer >= limit {
			return 0, false
		}
	}
	return integer, true
}

func vectorDimension(value any) (int, bool) {
	switch dimension := value.(type) {
	case int64:
		if dimension > int64(^uint(0)>>1) || dimension < -int64(^uint(0)>>1)-1 {
			return 0, false
		}
		return int(dimension), true
	case int:
		return dimension, true
	default:
		return 0, false
	}
}

func vectorInputValues(value any) ([]any, error) {
	if vector, ok := value.(graph.Vector); ok {
		return vector.Coordinates(), nil
	}
	if text, ok := value.(string); ok {
		trimmed := strings.TrimSpace(text)
		if len(trimmed) < 2 || trimmed[0] != '[' || trimmed[len(trimmed)-1] != ']' {
			return nil, fmt.Errorf("cypher: vector() string input must be enclosed in square brackets")
		}
		body := strings.TrimSpace(trimmed[1 : len(trimmed)-1])
		if body == "" {
			return nil, fmt.Errorf("cypher: vector() input cannot be empty")
		}
		parts := strings.Split(body, ",")
		values := make([]any, len(parts))
		for index, part := range parts {
			part = strings.TrimSpace(part)
			base := 10
			if digits := strings.ToLower(strings.TrimPrefix(part, "-")); strings.HasPrefix(digits, "0x") || strings.HasPrefix(digits, "0o") {
				base = 0 // the prefix gives it
			}
			if integer, err := strconv.ParseInt(part, base, 64); err == nil {
				values[index] = integer
				continue
			}
			number, err := strconv.ParseFloat(part, 64)
			if err != nil {
				return nil, fmt.Errorf("cypher: vector() invalid coordinate %d: %w", index, err)
			}
			values[index] = number
		}
		return values, nil
	}
	if _, ok := toFloat32Vec(value); !ok {
		return nil, fmt.Errorf("cypher: vector() input must be a string or numeric list")
	}
	values, ok := value.([]any)
	if !ok {
		vector, _ := toFloat32Vec(value)
		values = make([]any, len(vector))
		for index, coordinate := range vector {
			values[index] = coordinate
		}
	}
	return values, nil
}

func vectorNumber(value any) (float64, bool) {
	switch number := value.(type) {
	case int:
		return float64(number), true
	case int64:
		return float64(number), true
	case float32:
		return float64(number), true
	case float64:
		return number, true
	default:
		return 0, false
	}
}

func fnVectorDimensionCount(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: vector_dimension_count() takes one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	vector, ok := toFloat32Vec(args[0])
	if !ok || len(vector) == 0 {
		return nil, fmt.Errorf("cypher: vector_dimension_count() requires a non-empty numeric vector")
	}
	if !validVectorCoordinates(vector) {
		return nil, fmt.Errorf("cypher: vector_dimension_count() requires finite vector coordinates")
	}
	return int64(len(vector)), nil
}

func fnVectorSimilarityCosine(args []any) (any, error) {
	first, second, err := vectorSimilarityInputs(args, "vector.similarity.cosine")
	if err != nil || first == nil {
		return nil, err
	}
	var dot, firstNorm, secondNorm float32
	for index, left := range first {
		right := second[index]
		dot += left * right
		firstNorm += left * left
		secondNorm += right * right
	}
	if firstNorm == 0 || secondNorm == 0 {
		return nil, fmt.Errorf("cypher: vector.similarity.cosine() requires non-zero vectors")
	}
	denominator := float32(math.Sqrt(float64(firstNorm * secondNorm)))
	score := (dot/denominator + 1) / 2
	score = float32(math.Max(0, math.Min(1, float64(score))))
	return float64(score), nil
}

func fnVectorSimilarityEuclidean(args []any) (any, error) {
	first, second, err := vectorSimilarityInputs(args, "vector.similarity.euclidean")
	if err != nil || first == nil {
		return nil, err
	}
	var squaredDistance float32
	for index, left := range first {
		delta := left - second[index]
		squaredDistance += delta * delta
	}
	return float64(float32(1 / (1 + squaredDistance))), nil
}

func vectorSimilarityInputs(args []any, name string) ([]float32, []float32, error) {
	if len(args) != 2 {
		return nil, nil, fmt.Errorf("cypher: %s() takes two arguments", name)
	}
	if args[0] == nil || args[1] == nil {
		return nil, nil, nil
	}
	for _, argument := range args {
		_, isList := argument.([]any)
		if _, isVector := toFloat32Vec(argument); !isList && !isVector {
			return nil, nil, typeError("%s() requires a list of numbers or a vector, got %s", name, describe(argument))
		}
	}
	first, ok := toFloat32Vec(args[0])
	if !ok || len(first) == 0 || !validVectorCoordinates(first) {
		return nil, nil, fmt.Errorf("cypher: %s() requires a non-empty finite numeric list as its first argument", name)
	}
	second, ok := toFloat32Vec(args[1])
	if !ok || len(second) == 0 || !validVectorCoordinates(second) {
		return nil, nil, fmt.Errorf("cypher: %s() requires a non-empty finite numeric list as its second argument", name)
	}
	if len(first) != len(second) {
		return nil, nil, fmt.Errorf("cypher: %s() requires vectors of equal dimension, got %d and %d", name, len(first), len(second))
	}
	return first, second, nil
}

func fnVectorDistance(args []any) (any, error) {
	if len(args) != 3 {
		return nil, fmt.Errorf("cypher: vector_distance() takes three arguments")
	}
	if args[0] == nil || args[1] == nil || args[2] == nil {
		return nil, nil
	}
	first, ok := toFloat32Vec(args[0])
	if !ok || len(first) == 0 {
		return nil, fmt.Errorf("cypher: vector_distance() requires non-empty numeric vectors")
	}
	if !validVectorCoordinates(first) {
		return nil, fmt.Errorf("cypher: vector_distance() requires finite vector coordinates")
	}
	second, ok := toFloat32Vec(args[1])
	if !ok || len(second) == 0 {
		return nil, fmt.Errorf("cypher: vector_distance() requires non-empty numeric vectors")
	}
	if !validVectorCoordinates(second) {
		return nil, fmt.Errorf("cypher: vector_distance() requires finite vector coordinates")
	}
	if len(first) != len(second) {
		return nil, fmt.Errorf("cypher: vector_distance() requires vectors of equal dimension, got %d and %d", len(first), len(second))
	}
	metric, ok := args[2].(string)
	if !ok {
		return nil, fmt.Errorf("cypher: vector_distance() metric must be one of EUCLIDEAN, EUCLIDEAN_SQUARED, MANHATTAN, COSINE, DOT, or HAMMING")
	}
	return vectorDistanceByMetric(first, second, metric)
}

func fnVectorNorm(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: vector_norm() takes two arguments")
	}
	if args[0] == nil || args[1] == nil {
		return nil, nil
	}
	vector, ok := toFloat32Vec(args[0])
	if !ok || len(vector) == 0 {
		return nil, fmt.Errorf("cypher: vector_norm() requires a non-empty numeric vector")
	}
	if !validVectorCoordinates(vector) {
		return nil, fmt.Errorf("cypher: vector_norm() requires finite vector coordinates")
	}
	metric, ok := args[1].(string)
	if !ok {
		return nil, fmt.Errorf("cypher: vector_norm() metric must be EUCLIDEAN or MANHATTAN")
	}
	var total float32
	switch strings.ToUpper(metric) {
	case "EUCLIDEAN":
		for _, value := range vector {
			total += value * value
		}
		return float64(float32(math.Sqrt(float64(total)))), nil
	case "MANHATTAN":
		for _, value := range vector {
			total += float32(math.Abs(float64(value)))
		}
		return float64(total), nil
	default:
		return nil, fmt.Errorf("cypher: unsupported vector_norm() metric %q", metric)
	}
}

func validVectorCoordinates(vector []float32) bool {
	for _, coordinate := range vector {
		if math.IsNaN(float64(coordinate)) || math.IsInf(float64(coordinate), 0) {
			return false
		}
	}
	return true
}

func vectorDistanceByMetric(first, second []float32, metric string) (any, error) {
	var total float32
	switch strings.ToUpper(metric) {
	case "EUCLIDEAN", "EUCLIDEAN_SQUARED":
		for i, left := range first {
			delta := left - second[i]
			total += delta * delta
		}
		if strings.EqualFold(metric, "EUCLIDEAN") {
			total = float32(math.Sqrt(float64(total)))
		}
	case "MANHATTAN":
		for i, left := range first {
			total += float32(math.Abs(float64(left - second[i])))
		}
	case "COSINE":
		var dot, firstNorm, secondNorm float32
		for i, left := range first {
			right := second[i]
			dot += left * right
			firstNorm += left * left
			secondNorm += right * right
		}
		if firstNorm == 0 || secondNorm == 0 {
			return nil, fmt.Errorf("cypher: cosine vector distance is undefined for a zero vector")
		}
		cosine := dot / (float32(math.Sqrt(float64(firstNorm))) * float32(math.Sqrt(float64(secondNorm))))
		if cosine > 1 {
			cosine = 1
		} else if cosine < -1 {
			cosine = -1
		}
		total = 1 - cosine
	case "DOT":
		for i, left := range first {
			total -= left * second[i]
		}
	case "HAMMING":
		for i, left := range first {
			if left != second[i] {
				total++
			}
		}
	default:
		return nil, fmt.Errorf("cypher: unsupported vector_distance() metric %q", metric)
	}
	return float64(total), nil
}
