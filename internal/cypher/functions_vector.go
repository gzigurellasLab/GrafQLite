package cypher

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func fnVector(args []any) (any, error) {
	if len(args) != 3 {
		return nil, fmt.Errorf("cypher: vector() takes three arguments")
	}
	if args[0] == nil || args[1] == nil || args[2] == nil {
		return nil, nil
	}
	dimension, ok := args[1].(int64)
	if !ok {
		return nil, wrongArgument(args[1], "INTEGER", "Invalid input for function '%s()': Expected an integer but got %s")
	}
	if dimension < 1 || dimension > maxVectorDimension {
		return nil, wrongDimension(dimension)
	}
	name, _ := args[2].(string)
	coordinateType := strings.ToUpper(name)
	if !slices.Contains(vectorCoordinateNames, coordinateType) {
		return nil, wrongArgument(args[2], "a coordinate type", "%s() has no coordinate type %s")
	}
	values, err := vectorInputValues(args[0])
	if err != nil {
		return nil, err
	}
	vector, err := NewVector(coordinateType, values)
	if err != nil {
		return nil, err
	}
	if len(values) != int(dimension) {
		expected, found := fmt.Sprintf("VECTOR<%s>(%d)", coordinateType, dimension), fmt.Sprintf("VECTOR<%s>(%d)", coordinateType, len(values))
		return nil, describeError(typeError("Expected a %s, but got %s", expected, found), "22G03", "22N01", vectorText(vector), expected, found)
	}
	return vector, nil
}

const maxVectorDimension = 4096

// NewVector returns a vector with numbers as its coordinates.
func NewVector(coordinateType string, numbers []any) (graph.Vector, error) {
	if len(numbers) == 0 || len(numbers) > maxVectorDimension {
		return graph.Vector{}, &describedError{argumentError("22NBE: Invalid vector dimensions. The number of vector dimensions must be between 1 and %d, but is %d.", maxVectorDimension, len(numbers)),
			gqlstatus.New("22NBE", maxVectorDimension, len(numbers))}
	}
	coordinates, err := vectorCoordinatesOf(numbers, coordinateType)
	if err != nil {
		return graph.Vector{}, err
	}
	return graph.NewVector(coordinateType, coordinates), nil
}

func wrongDimension(dimension int64) error {
	return argumentMistake(func(function string) error {
		return &describedError{argumentError("Function argument to '%s()' is out of range", function),
			gqlstatus.New("22N38", function).Because("22N03", "dimension", "INTEGER", 1, maxVectorDimension, dimension)}
	})
}

// vectorCoordinatesOf converts numbers to coordinates of a type.
func vectorCoordinatesOf(values []any, coordinateType string) ([]any, error) {
	coordinates, texts, finite := make([]any, len(values)), []string(nil), true
	for i, value := range values {
		number, ok := vectorNumber(value)
		if !ok {
			return nil, notACoordinate(value)
		}
		if strings.HasPrefix(coordinateType, "INTEGER") {
			if coordinates[i], ok = vectorInteger(value, coordinateType); !ok {
				return nil, &describedError{&ArithmeticError{"numeric value out of range"}, gqlstatus.New("22003", neo4jStringify(value)).Because("22N28", "vector()")}
			}
			continue
		}
		coordinates[i] = number
		if coordinateType == "FLOAT32" {
			coordinates[i], number = float32(number), float64(float32(number))
		}
		finite = finite && !math.IsNaN(number) && !math.IsInf(number, 0)
	}
	if !finite {
		for _, coordinate := range coordinates {
			texts = append(texts, coordinateText(coordinate))
		}
		text := "[" + strings.Join(texts, ", ") + "]"
		return nil, &describedError{argumentError("22NBG: Invalid vector coordinates. The vector coordinates must be finite, but are %s.", text), gqlstatus.New("22NBG", text)}
	}
	return coordinates, nil
}

func notACoordinate(value any) error {
	return wrongArgument(value, "INTEGER or FLOAT", "Invalid input for function '%s()': Expected a NUMBER, got: %s")
}

// coordinateText writes a coordinate. A FLOAT32 has the shortest text of its 32
// bits, and not of the value with 64.
func coordinateText(coordinate any) string {
	if number, isFloat32 := coordinate.(float32); isFloat32 {
		coordinate, _ = strconv.ParseFloat(strconv.FormatFloat(float64(number), 'g', -1, 32), 64)
	}
	return neo4jStringify(coordinate)
}

// vectorText writes a vector as the call that makes it.
func vectorText(vector graph.Vector) string {
	coordinates := vector.Coordinates()
	texts := make([]string, len(coordinates))
	for i, coordinate := range coordinates {
		texts[i] = coordinateText(coordinate)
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

func vectorInputValues(value any) ([]any, error) {
	switch value := value.(type) {
	case graph.Vector:
		return value.Coordinates(), nil
	case string:
		return vectorTextValues(value)
	case []any:
		return value, nil
	}
	if floats, ok := toFloat32Vec(value); ok {
		values := make([]any, len(floats))
		for i, coordinate := range floats {
			values[i] = coordinate
		}
		return values, nil
	}
	return nil, wrongArgument(value, "STRING or LIST<INTEGER | FLOAT>", "Invalid input for function '%s()': Expected a string or list but got %s")
}

// vectorTextValues reads a text such as "[1, 2.5]".
func vectorTextValues(text string) ([]any, error) {
	trimmed := strings.TrimSpace(text)
	if body, ok := strings.CutPrefix(trimmed, "["); ok && strings.HasSuffix(body, "]") {
		parts := strings.Split(strings.TrimSuffix(body, "]"), ",")
		values := make([]any, len(parts))
		for i, part := range parts {
			if values[i], ok = vectorTextNumber(strings.TrimSpace(part)); !ok {
				break
			}
		}
		if ok {
			return values, nil
		}
	}
	values, err := parseVectorText(text)
	var placed *placedError
	if errors.As(err, &placed) {
		placed.text, placed.elsewhere = text, true
	}
	return values, err
}

func vectorTextNumber(text string) (any, bool) {
	base := 10
	if digits := strings.ToLower(strings.TrimPrefix(text, "-")); strings.HasPrefix(digits, "0x") || strings.HasPrefix(digits, "0o") {
		base = 0 // the prefix gives it
	}
	if integer, err := strconv.ParseInt(text, base, 64); err == nil {
		return integer, true
	}
	number, err := strconv.ParseFloat(text, 64)
	if errors.Is(err, strconv.ErrRange) {
		return number, true // it is infinite
	}
	return number, err == nil && !math.IsNaN(number) && !math.IsInf(number, 0)
}

// parseVectorText reads the text as an expression, for what is no simple list of
// numbers.
func parseVectorText(text string) ([]any, error) {
	tokens, err := lex(text)
	if err != nil {
		return nil, syntaxError(err)
	}
	p := newParser(text, tokens)
	expression, err := p.parseExpr()
	if err != nil {
		return nil, syntaxError(err)
	}
	if next := p.peek(); next.kind != tEOF {
		input := text[next.start:next.end]
		return nil, syntaxError(&placedError{place: place{offset: next.start}, message: "Invalid input '" + input + "'", status: "42I06", args: []any{input, "nothing"}})
	}
	list, ok := expression.(ListExpr)
	if !ok {
		list = ListExpr{[]Expr{expression}}
	}
	values := make([]any, len(list.Elems))
	for i, element := range list.Elems {
		literal, isLiteral := constantValue(element)
		if number, isNumber := vectorNumber(literal); !isLiteral {
			return nil, argumentMistake(func(function string) error {
				return &describedError{typeError("Invalid input for function '%s': Expected a NUMBER, got: %s", function, exprText(element)),
					gqlstatus.New("22N38", function).Because("22N01", exprText(element), "INTEGER or FLOAT", "ANY")}
			})
		} else if !ok || !isNumber || math.IsNaN(number) || math.IsInf(number, 0) {
			return nil, notACoordinate(literal)
		}
		values[i] = literal
	}
	return values, nil
}

// constantValue returns the value of a literal, which can have a minus.
func constantValue(expression Expr) (any, bool) {
	switch expression := expression.(type) {
	case LitExpr:
		return expression.Val, true
	case UnExpr:
		value, ok := constantValue(expression.X)
		if number, isInteger := value.(int64); ok && isInteger && expression.Op == "-" {
			return -number, true
		}
		if number, isFloat := value.(float64); ok && isFloat && expression.Op == "-" {
			return -number, true
		}
	}
	return nil, false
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
	vector, ok := vectorFloats(args[0])
	if !ok {
		return nil, needsOther(args[0], "a VECTOR", "VECTOR")
	}
	return int64(len(vector)), nil
}

// vectorFloats returns the coordinates of a vector or of a list of numbers.
// Those that are too large for 32 bits become infinite.
func vectorFloats(value any) ([]float32, bool) {
	vector, ok := value.(graph.Vector)
	if !ok {
		floats, ok := toFloat32Vec(value)
		return floats, ok && len(floats) > 0
	}
	floats := make([]float32, 0, 8)
	for _, coordinate := range vector.Coordinates() {
		number, _ := vectorNumber(coordinate)
		floats = append(floats, float32(number))
	}
	return floats, true
}

// The similarities round as Neo4j does: products are added without rounding them
// first, and the cosine normalizes both vectors before that.
func fnVectorSimilarityCosine(args []any) (any, error) {
	first, second, err := vectorSimilarityInputs(args, true)
	if err != nil || first == nil {
		return nil, err
	}
	firstLength, secondLength := vectorLength(first), vectorLength(second)
	var product float32
	for i := range first {
		product = addProduct(product, float32(first[i]/firstLength), float32(second[i]/secondLength))
	}
	return float64(min(1, max(0, (1+product)/2))), nil
}

func vectorLength(vector []float64) float64 {
	var squares float64
	for _, coordinate := range vector {
		squares += coordinate * coordinate
	}
	return math.Sqrt(squares)
}

// addProduct returns sum + a*b, rounded once.
func addProduct(sum, a, b float32) float32 {
	return float32(float64(sum) + float64(a)*float64(b))
}

func fnVectorSimilarityEuclidean(args []any) (any, error) {
	first, second, err := vectorSimilarityInputs(args, false)
	if err != nil || first == nil {
		return nil, err
	}
	var squares float32
	for i := range first {
		difference := float32(first[i]) - float32(second[i])
		squares = addProduct(squares, difference, difference)
	}
	return float64(1 / (1 + squares)), nil
}

// vectorSimilarityInputs returns the coordinates of both arguments, or nil if
// one is null.
func vectorSimilarityInputs(args []any, hasDirection bool) (first, second []float64, err error) {
	if len(args) != 2 {
		return nil, nil, fmt.Errorf("cypher: vector similarity functions take two arguments")
	}
	if args[0] == nil || args[1] == nil {
		return nil, nil, nil
	}
	vectors := make([][]float64, 2)
	for i, name := range []string{"a", "b"} {
		_, isList := args[i].([]any)
		vector, ok := vectorFloats(args[i])
		if !ok && !isList {
			return nil, nil, wrongArgument(args[i], "LIST<INTEGER | FLOAT>", "%.0sExpected argument "+name+" to be a LIST<INTEGER | FLOAT>%.0s")
		}
		if !ok || !validVectorCoordinates(vector) || hasDirection && !slices.ContainsFunc(vector, func(coordinate float32) bool { return coordinate != 0 }) {
			return nil, nil, wrongSimilarity("Argument " + name + " is not a valid vector for this similarity function.")
		}
		vectors[i] = exactCoordinates(args[i], vector)
	}
	if len(vectors[0]) != len(vectors[1]) {
		return nil, nil, wrongSimilarity("The supplied vectors do not have the same number of dimensions.")
	}
	return vectors[0], vectors[1], nil
}

// exactCoordinates returns the coordinates of a value with 64 bits, if it has them.
func exactCoordinates(value any, floats []float32) []float64 {
	var values []any
	switch value := value.(type) {
	case []any:
		values = value
	case graph.Vector:
		values = value.Coordinates()
	}
	exact := make([]float64, len(floats))
	for i, coordinate := range floats {
		exact[i] = float64(coordinate)
		if values != nil {
			exact[i], _ = vectorNumber(values[i])
		}
	}
	return exact
}

func wrongSimilarity(reason string) error {
	return argumentMistake(func(function string) error {
		return &describedError{argumentError("Invalid input for '%s()': %s", function, reason), gqlstatus.New("22N38", function)}
	})
}

func needsVector(value any) error {
	return wrongArgument(value, "VECTOR", "Expected a vector value for `%s`, but got: %s.")
}

func fnVectorDistance(args []any) (any, error) {
	if len(args) != 3 {
		return nil, fmt.Errorf("cypher: vector_distance() takes three arguments")
	}
	if args[0] == nil || args[1] == nil || args[2] == nil {
		return nil, nil
	}
	first, ok := vectorFloats(args[0])
	if !ok {
		return nil, needsVector(args[0])
	}
	second, ok := vectorFloats(args[1])
	if !ok {
		return nil, needsVector(args[1])
	}
	if len(first) != len(second) {
		dimensions := fmt.Sprintf("`vector1` of dimension %d and `vector2` of dimension %d", len(first), len(second))
		return nil, &describedError{argumentError("The argument `vector1` and `vector2` in the `vector_distance()` function must be of the same dimension."),
			gqlstatus.New("22N38", "vector_distance").Because("22N04", dimensions, "vector1 and vector2", "'vector arguments must be the same dimension'")}
	}
	metric, ok := args[2].(string)
	if !ok {
		return nil, unknownMetric("vector_distance", ValueText(args[2]))
	}
	return vectorDistanceByMetric(first, second, metric)
}

// vectorMetrics are the last arguments of the functions.
var vectorMetrics = map[string][]string{
	"vector_distance": {"EUCLIDEAN", "EUCLIDEAN_SQUARED", "MANHATTAN", "COSINE", "DOT", "HAMMING"},
	"vector_norm":     {"EUCLIDEAN", "MANHATTAN"},
}

func unknownMetric(function, metric string) *placedError {
	return &placedError{place: place{offset: -1}, code: "42I62", args: []any{metric},
		message: "Invalid vector distance metric, expected " + joinWithOr(vectorMetrics[function])}
}

func fnVectorNorm(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: vector_norm() takes two arguments")
	}
	if args[0] == nil || args[1] == nil {
		return nil, nil
	}
	vector, ok := vectorFloats(args[0])
	if !ok {
		return nil, needsVector(args[0])
	}
	metric, ok := args[1].(string)
	if !ok {
		return nil, unknownMetric("vector_norm", ValueText(args[1]))
	}
	var total float32
	switch strings.ToUpper(metric) {
	case "EUCLIDEAN":
		for _, value := range vector {
			total += float32(value * value)
		}
		return float64(float32(math.Sqrt(float64(total)))), nil
	case "MANHATTAN":
		for _, value := range vector {
			total += float32(math.Abs(float64(value)))
		}
		return float64(total), nil
	default:
		return nil, unknownMetric("vector_norm", metric)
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

// The conversions keep processors from adding a product without rounding it.
func vectorDistanceByMetric(first, second []float32, metric string) (any, error) {
	var total float32
	switch strings.ToUpper(metric) {
	case "EUCLIDEAN", "EUCLIDEAN_SQUARED":
		for i, left := range first {
			delta := left - second[i]
			total += float32(delta * delta)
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
			dot += float32(left * right)
			firstNorm += float32(left * left)
			secondNorm += float32(right * right)
		}
		total = 1 - float32(float64(dot)/math.Sqrt(float64(firstNorm*secondNorm)))
	case "DOT":
		for i, left := range first {
			total += float32(left * second[i])
		}
		total = -total // which is -0.0 for 0
	case "HAMMING":
		for i, left := range first {
			if left != second[i] {
				total++
			}
		}
	default:
		return nil, unknownMetric("vector_distance", metric)
	}
	return float64(total), nil
}
