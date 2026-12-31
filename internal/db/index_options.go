package db

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/fulltext"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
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
// the index that it creates, and whether they name a provider.
func indexConfig(command *cypher.SchemaCommand, version string, params cypher.Params) (config map[string]any, provider bool, err error) {
	if command.Options == nil {
		return nil, false, nil
	}
	value, constant, err := cypher.EvaluateConstantExpression(command.Options, params)
	if err != nil {
		return nil, false, err
	}
	if !constant {
		return nil, false, commandErrorf(invalidArguments, "The options of a schema command must be literals or parameters.")
	}
	subject := command.Subject(version, false)
	failure := "Could not create " + subject + " with "
	options, isMap := value.(map[string]any)
	if !isMap || options == nil {
		return nil, false, commandErrorf(invalidArguments, "%soptions '%s'. Expected a map value.", failure, cypher.ValueText(value)).
			with(wrongOptionType(value, "'OPTIONS'", "MAP"))
	}
	for _, name := range slices.Sorted(maps.Keys(options)) {
		if !cypher.ValidOption(name, version) {
			message := strings.TrimPrefix(command.InvalidOption(name, version, false).Error(), "cypher: ")
			expected := []string{"indexProvider", "indexConfig"}
			if version == "25" {
				expected = expected[1:]
			}
			return nil, false, commandErrorf(invalidArguments, "%s", message).with(invalidOption(name, "'OPTIONS'", expected))
		}
	}
	kind := command.Kind
	switch kind {
	case "UNIQUE", "KEY":
		kind = "RANGE"
	case "NOT NULL", "TYPED":
		if len(options) != 0 {
			_, constraint, _ := strings.Cut(subject, " ")
			return nil, false, commandErrorf(invalidArguments, "Could not create %s: %ss have no valid options values.", subject, constraint).
				with(gqlstatus.New("22N81", "'OPTIONS'", command.Subject("25", false)+"s"))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(options)) {
		value := options[name]
		if value == nil {
			continue
		}
		if strings.EqualFold(name, "indexProvider") {
			name, text := value.(string)
			providers := indexProviders[kind]
			if !text {
				return nil, false, commandErrorf(invalidArguments, "%sspecified index provider '%s'. Expected String value.", failure, cypher.ValueText(value)).
					with(wrongOptionType(value, "'indexProvider'", "STRING"))
			}
			if !slices.ContainsFunc(providers, func(known string) bool { return strings.EqualFold(known, name) }) {
				return nil, false, commandErrorf(invalidArguments, "%sspecified index provider '%s'.\n%sThe available index providers for the given type: ['%s'].",
					failure, name, otherIndexHint(name), strings.Join(providers, "', '")).
					with(invalidOption(name, "index provider", providers))
			}
			provider = true
			continue
		}
		if config, err = checkIndexConfig(kind, command.Constraint, failure, value); err != nil {
			return nil, false, err
		}
	}
	return config, provider, nil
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
	report := func(problem string) *CommandError {
		return commandErrorf(invalidArguments, "%sspecified index config '%s'%s", failure, cypher.OptionValueText(value), problem)
	}
	invalid := func(problem string) error {
		return report(problem).with(invalidOption(cypher.OptionValueText(value), "index config", indexSettings[kind]))
	}
	types := map[string][2]string{
		"POINT":    {" from String to Double[]", "<STRING, LIST<FLOAT>>"},
		"FULLTEXT": {" from String to Strings and Booleans", "<STRING, BOOLEAN | STRING>"},
		"VECTOR":   {" from String to Booleans, Strings, Integers and Doubles", "<STRING, BOOLEAN | STRING | INTEGER | FLOAT>"},
	}[kind]
	wrongType := report(". Expected a map" + types[0] + ".").with(wrongOptionType(value, "'indexConfig'", "MAP"+types[1]))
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

// indexSettings has the settings of each kind of index.
var indexSettings = map[string][]string{
	"POINT":    slices.Sorted(maps.Keys(defaultPointIndexConfig())),
	"FULLTEXT": {"fulltext.analyzer", "fulltext.eventually_consistent"},
	"VECTOR":   vectorSettings,
}

func unknownIndexSetting(name string) error {
	known := slices.Concat(indexSettings["FULLTEXT"], indexSettings["POINT"], indexSettings["VECTOR"])
	return commandErrorf(argumentError, "Invalid index config key '%s', it was not recognized as an index setting.", name).
		with(gqlstatus.New("22G03").Because("22N27", name, "index setting", alternatives(known)))
}

// wrongOptionType is the status of an option with a value of another type.
func wrongOptionType(value any, option, expected string) *gqlstatus.Status {
	return gqlstatus.New("22G03").Because("22N27", cypher.OptionValueText(value), option, expected)
}

// invalidOption is the status of an option that has none of the valid values.
func invalidOption(value, option string, valid []string) *gqlstatus.Status {
	expected := "nothing"
	if len(valid) != 0 {
		quoted := make([]string, len(valid))
		for i, name := range valid {
			quoted[i] = "'" + name + "'"
		}
		expected = alternatives(quoted)
	}
	return gqlstatus.New("42001").Because("22N04", value, option, expected)
}

// alternatives lists the items as "a, b or c".
func alternatives(items []string) string {
	last := len(items) - 1
	if last <= 0 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:last], ", ") + " or " + items[last]
}

// outOfRange is the status of a number that a setting does not allow.
func outOfRange(value any, setting, kind, minimum, maximum string) *gqlstatus.Status {
	number := cypher.OptionValueText(value)
	return gqlstatus.New("22003", number).Because("22N03", setting, kind+" NOT NULL", minimum, maximum, number)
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
			return nil, commandErrorf(argumentError, "Invalid spatial index settings.").with(gqlstatus.New("22000"))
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
			if analyzer, text := config[name].(string); !text || !fulltext.IsAnalyzer(analyzer) {
				return commandErrorf(argumentError, "No such full-text analyzer: '%v'.", config[name]).
					with(gqlstatus.New("22G03").Because("22N27", fmt.Sprint(config[name]), "analyzer name", alternatives(fulltext.AnalyzerNames())))
			}
		case "fulltext.eventually_consistent":
			if _, boolean := config[name].(bool); !boolean {
				return commandErrorf(argumentError, "Wrong type for %s. Expected Boolean, got String", name).
					with(gqlstatus.New("22G03").Because("22N01", config[name], "Boolean", "String"))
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
		expected := func(kind, gqlType string) error {
			return commandErrorf(invalidArguments, "%sspecified index config '%s'. Expected %s.", failure, name, kind).
				with(wrongOptionType(value, "'"+name+"'", gqlType))
		}
		number, numeric := pointIndexCoordinateNumber(value)
		_, float := value.(float64)
		switch name {
		case vectorDimensions, vectorM, vectorConstruction:
			if !numeric || float {
				return nil, expected("an Integer", "INTEGER")
			}
			maximum := map[string]float64{vectorDimensions: 4096, vectorM: 512, vectorConstruction: 3200}[name]
			if number < 1 || number > maximum {
				return nil, commandErrorf(invalidArguments, "'%s' must be between 1 and %.0f inclusively", name, maximum).
					with(outOfRange(value, name, "INTEGER", "1", fmt.Sprintf("%.0f", maximum)))
			}
			settings[name] = int(number)
		case vectorExpansion:
			if !numeric {
				return nil, expected("a Double", "FLOAT")
			}
			if !(number >= 1 && number <= 10000) {
				return nil, commandErrorf(invalidArguments, "'%s' must be between 1.0 and 10000.0 inclusively", name).
					with(outOfRange(value, name, "FLOAT", "1.0", "10000.0"))
			}
			settings[name] = number
		case vectorQuantized:
			if _, boolean := value.(bool); !boolean {
				return nil, expected("a Boolean", "BOOLEAN")
			}
		default:
			text, ok := value.(string)
			if !ok {
				return nil, expected("a String", "STRING")
			}
			// inner_product is an extension of GrafQLite.
			if name == vectorSimilarity && strings.EqualFold(text, "l2") {
				text = "euclidean" // another extension
			}
			known, supported := []string{"cosine", "euclidean", "inner_product"}, []string{"COSINE", "EUCLIDEAN"}
			if name == vectorQuantization {
				known, supported = []string{"binary", "none", "scalar"}, []string{"BINARY", "NONE", "SCALAR"}
			}
			if !slices.Contains(known, strings.ToLower(text)) {
				return nil, commandErrorf(invalidArguments, "'%s' is an unsupported '%s'. Supported: [%s]",
					strings.ToUpper(text), name, strings.Join(supported, ", ")).with(invalidOption(strings.ToUpper(text), name, supported))
			}
			settings[name] = strings.ToLower(text)
		}
	}
	if enabled, given := settings[vectorQuantized].(bool); given && settings[vectorQuantization] != nil {
		if quantization := settings[vectorQuantization]; enabled == (quantization == "none") {
			return nil, commandErrorf(argumentError, "'%s' %v conflicts with '%s' %s.",
				vectorQuantized, enabled, vectorQuantization, strings.ToUpper(quantization.(string))).with(gqlstatus.New("22N05", enabled, vectorQuantized))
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
