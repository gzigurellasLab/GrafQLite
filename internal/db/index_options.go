package db

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

var indexProviders = map[string][]string{
	"RANGE":    {"range-1.0"},
	"TEXT":     {"text-1.0", "text-2.0"},
	"POINT":    {"point-1.0"},
	"LOOKUP":   {"token-lookup-1.0"},
	"FULLTEXT": {"fulltext-1.0"},
	"VECTOR":   {"vector-1.0", "vector-2.0"},
}

// indexConfig evaluates the options of a command and returns the settings of
// the index that it creates.
func indexConfig(command *cypher.SchemaCommand, version string, params cypher.Params) (map[string]any, error) {
	if command.Options == nil {
		return nil, nil
	}
	value, constant, err := cypher.EvaluateConstantExpression(command.Options, params)
	if err != nil {
		return nil, err
	}
	if !constant {
		return nil, commandErrorf(invalidArguments, "The options of a schema command must be literals or parameters.")
	}
	subject := command.Subject(version, false)
	failure := "Could not create " + subject + " with "
	options, isMap := value.(map[string]any)
	if !isMap || options == nil {
		return nil, commandErrorf(invalidArguments, "%soptions '%s'. Expected a map value.", failure, cypher.ValueText(value))
	}
	for _, name := range slices.Sorted(maps.Keys(options)) {
		if !cypher.ValidOption(name, version) {
			message := strings.TrimPrefix(command.InvalidOption(name, version, false).Error(), "cypher: ")
			return nil, commandErrorf(invalidArguments, "%s", message)
		}
	}
	kind := command.Kind
	switch kind {
	case "UNIQUE", "KEY":
		kind = "RANGE"
	case "NOT NULL", "TYPED":
		if len(options) != 0 {
			_, constraint, _ := strings.Cut(subject, " ")
			return nil, commandErrorf(invalidArguments, "Could not create %s: %ss have no valid options values.", subject, constraint)
		}
	}
	var config map[string]any
	for _, name := range slices.Sorted(maps.Keys(options)) {
		value := options[name]
		if value == nil {
			continue
		}
		if strings.EqualFold(name, "indexProvider") {
			provider, text := value.(string)
			providers := indexProviders[kind]
			if !text {
				return nil, commandErrorf(invalidArguments, "%sspecified index provider '%s'. Expected String value.", failure, cypher.ValueText(value))
			}
			if !slices.ContainsFunc(providers, func(known string) bool { return strings.EqualFold(known, provider) }) {
				return nil, commandErrorf(invalidArguments, "%sspecified index provider '%s'.\n%sThe available index providers for the given type: ['%s'].",
					failure, provider, otherIndexHint(provider), strings.Join(providers, "', '"))
			}
			continue
		}
		if config, err = checkIndexConfig(kind, command.Constraint, failure, value); err != nil {
			return nil, err
		}
	}
	return config, nil
}

// otherIndexHint says how to create the index that a provider is for.
func otherIndexHint(provider string) string {
	if provider == "native-btree-1.0" {
		return "Invalid index type b-tree, use range, point or text index instead.\n"
	}
	for kind, providers := range indexProviders {
		if slices.Contains(providers, provider) {
			name := strings.ToLower(kind)
			if kind == "LOOKUP" {
				name = "token lookup"
			}
			return fmt.Sprintf("To create %s index, please use 'CREATE %s INDEX ...'.\n", name, kind)
		}
	}
	return ""
}

// checkIndexConfig returns the settings with the types that the index needs.
func checkIndexConfig(kind string, constraint bool, failure string, value any) (map[string]any, error) {
	invalid := func(problem string) error {
		return commandErrorf(invalidArguments, "%sspecified index config '%s'%s", failure, cypher.OptionValueText(value), problem)
	}
	types := map[string]string{
		"POINT": " from String to Double[]", "FULLTEXT": " from String to Strings and Booleans",
		"VECTOR": " from String to Booleans, Strings, Integers and Doubles",
	}[kind]
	wrongType := invalid(". Expected a map" + types + ".")
	config, isMap := value.(map[string]any)
	if !isMap {
		return nil, wrongType
	}
	plainRange := kind == "RANGE" && !constraint
	for _, other := range []struct{ prefix, kind, options string }{
		{"vector.", "VECTOR", "vector config options"},
		{"fulltext.", "FULLTEXT", "fulltext config options"},
		{"spatial.", "POINT", "spatial config settings options"},
	} {
		if other.kind == kind || other.kind == "VECTOR" && plainRange {
			continue
		}
		for name := range config {
			if strings.HasPrefix(strings.ToLower(name), other.prefix) {
				return nil, invalid(fmt.Sprintf(", contains %s.\nTo create %s index, please use 'CREATE %s INDEX ...'.",
					other.options, strings.ToLower(other.kind), other.kind))
			}
		}
	}
	switch kind {
	case "POINT":
		return pointIndexConfig(config, wrongType)
	case "FULLTEXT":
		return config, checkFulltextConfig(config, wrongType)
	case "VECTOR":
		return vectorIndexConfig(config, failure, invalid, wrongType)
	}
	if len(config) != 0 {
		return nil, invalid(": " + strings.ToLower(kind) + " indexes have no valid config values.")
	}
	return nil, nil
}

func unknownIndexSetting(name string) error {
	return commandErrorf(argumentError, "Invalid index config key '%s', it was not recognized as an index setting.", name)
}

func pointIndexConfig(config map[string]any, wrongType error) (map[string]any, error) {
	points := make(map[string]any, len(config))
	for name, value := range config {
		point, ok := coordinates(value)
		if !ok {
			return nil, wrongType
		}
		points[name] = point
	}
	defaults := defaultPointIndexConfig()
	for _, name := range slices.Sorted(maps.Keys(points)) {
		if _, known := defaults[name]; !known {
			return nil, unknownIndexSetting(name)
		}
	}
	effective := effectivePointIndexConfig(points)
	for name, value := range effective {
		point := value.([]float64)
		valid := len(point) == len(defaults[name].([]float64))
		if system, isMinimum := strings.CutSuffix(name, ".min"); isMinimum && valid {
			maximum := effective[system+".max"].([]float64)
			valid = len(maximum) == len(point)
			for i := 0; valid && i < len(point); i++ {
				valid = point[i] <= maximum[i]
			}
		}
		if !valid || slices.ContainsFunc(point, func(number float64) bool { return math.IsNaN(number) || math.IsInf(number, 0) }) {
			return nil, commandErrorf(argumentError, "Invalid spatial index settings.")
		}
	}
	return points, nil
}

func coordinates(value any) ([]float64, bool) {
	switch list := value.(type) {
	case []float64:
		return slices.Clone(list), true
	case []any:
		point := make([]float64, len(list))
		for i, item := range list {
			number, ok := pointIndexCoordinateNumber(item)
			if !ok {
				return nil, false
			}
			point[i] = number
		}
		return point, true
	}
	return nil, false
}

func checkFulltextConfig(config map[string]any, wrongType error) error {
	names := slices.Sorted(maps.Keys(config))
	for _, name := range names {
		switch config[name].(type) {
		case string, bool:
		default:
			return wrongType
		}
	}
	for _, name := range names {
		switch name {
		case "fulltext.analyzer":
			if analyzer, text := config[name].(string); !text || analyzer == "" || !cypher.IsKnownFulltextAnalyzer(analyzer) {
				return commandErrorf(argumentError, "No such full-text analyzer: '%v'.", config[name])
			}
		case "fulltext.eventually_consistent":
			if _, boolean := config[name].(bool); !boolean {
				return commandErrorf(argumentError, "Wrong type for %s. Expected Boolean, got String", name)
			}
		default:
			return unknownIndexSetting(name)
		}
	}
	return nil
}

const (
	vectorDimensions   = "vector.dimensions"
	vectorSimilarity   = "vector.similarity_function"
	vectorQuantized    = "vector.quantization.enabled"
	vectorQuantization = "vector.quantization.type"
	vectorExpansion    = "vector.default_search_expansion_factor"
	vectorM            = "vector.hnsw.m"
	vectorConstruction = "vector.hnsw.ef_construction"
)

var vectorSettings = []string{
	vectorExpansion, vectorDimensions, vectorConstruction, vectorM, vectorQuantized, vectorQuantization, vectorSimilarity,
}

// vectorIndexConfig returns the settings under their lower-case names.
func vectorIndexConfig(config map[string]any, failure string, invalid func(string) error, wrongType error) (map[string]any, error) {
	names := slices.Sorted(maps.Keys(config))
	for _, name := range names {
		switch config[name].(type) {
		case []any, []float64, map[string]any:
			return nil, wrongType
		}
	}
	settings := make(map[string]any, len(config))
	for _, name := range names {
		if !slices.Contains(vectorSettings, strings.ToLower(name)) {
			return nil, invalid(fmt.Sprintf(". '%s' is an unrecognized setting. Supported: [%s]", name, strings.Join(vectorSettings, ", ")))
		}
		if config[name] != nil {
			settings[strings.ToLower(name)] = config[name]
		}
	}
	for _, name := range vectorSettings {
		value, given := settings[name]
		if !given {
			continue
		}
		expected := func(kind string) error {
			return commandErrorf(invalidArguments, "%sspecified index config '%s'. Expected %s.", failure, name, kind)
		}
		number, numeric := pointIndexCoordinateNumber(value)
		_, float := value.(float64)
		switch name {
		case vectorDimensions, vectorM, vectorConstruction:
			if !numeric || float {
				return nil, expected("an Integer")
			}
			maximum := map[string]float64{vectorDimensions: 4096, vectorM: 512, vectorConstruction: 3200}[name]
			if number < 1 || number > maximum {
				return nil, commandErrorf(invalidArguments, "'%s' must be between 1 and %.0f inclusively", name, maximum)
			}
			settings[name] = int(number)
		case vectorExpansion:
			if !numeric {
				return nil, expected("a Double")
			}
			if !(number >= 1 && number <= 10000) {
				return nil, commandErrorf(invalidArguments, "'%s' must be between 1.0 and 10000.0 inclusively", name)
			}
			settings[name] = number
		case vectorQuantized:
			if _, boolean := value.(bool); !boolean {
				return nil, expected("a Boolean")
			}
		default:
			text, ok := value.(string)
			if !ok {
				return nil, expected("a String")
			}
			// inner_product is an extension of GrafQLite.
			known, supported := []string{"cosine", "euclidean", "inner_product"}, "COSINE, EUCLIDEAN"
			if name == vectorQuantization {
				known, supported = []string{"binary", "none", "scalar"}, "BINARY, NONE, SCALAR"
			}
			if !slices.Contains(known, strings.ToLower(text)) {
				return nil, commandErrorf(invalidArguments, "'%s' is an unsupported '%s'. Supported: [%s]", strings.ToUpper(text), name, supported)
			}
			settings[name] = strings.ToLower(text)
		}
	}
	if enabled, given := settings[vectorQuantized].(bool); given && settings[vectorQuantization] != nil {
		if quantization := settings[vectorQuantization]; enabled == (quantization == "none") {
			return nil, commandErrorf(argumentError, "'%s' %v conflicts with '%s' %s.",
				vectorQuantized, enabled, vectorQuantization, strings.ToUpper(quantization.(string)))
		}
	}
	if quantization, given := settings[vectorQuantization]; given {
		settings[vectorQuantized] = quantization != "none"
	}
	return settings, nil
}

func vectorIndexFromConfig(config map[string]any) graph.VectorIndex {
	index := graph.VectorIndex{Similarity: "cosine"}
	index.Dimensions, _ = config[vectorDimensions].(int)
	index.HNSWM, _ = config[vectorM].(int)
	index.HNSWEFConstruction, _ = config[vectorConstruction].(int)
	index.DefaultSearchExpansionFactor, _ = config[vectorExpansion].(float64)
	index.QuantizationType, _ = config[vectorQuantization].(string)
	if similarity, given := config[vectorSimilarity].(string); given {
		index.Similarity = similarity
	}
	if enabled, given := config[vectorQuantized].(bool); given {
		index.QuantizationEnabled = &enabled
	}
	return index
}
