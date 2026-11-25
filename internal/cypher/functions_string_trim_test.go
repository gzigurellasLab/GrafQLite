package cypher

import (
	"reflect"
	"strings"
	"testing"
)

func TestNeo4jStringTrimFunctionsAndSpecifications(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		query string
		want  any
	}{
		{`RETURN btrim('   hello   ')`, "hello"},
		{`RETURN btrim('xxyyhelloxyxy', 'xy')`, "hello"},
		{`RETURN ltrim('xxyyhelloxyxy', 'xy')`, "helloxyxy"},
		{`RETURN rtrim('xxyyhelloxyxy', 'xy')`, "xxyyhello"},
		{`RETURN ltrim('  hello  ')`, "hello  "},
		{`RETURN rtrim('  hello  ')`, "  hello"},
		{`RETURN trim('  hello  ')`, "hello"},
		{`RETURN trim(FROM '  hello  ')`, "hello"},
		{`RETURN trim(BOTH FROM '  hello  ')`, "hello"},
		{`RETURN trim('xy' FROM 'xxyyhelloxyxy')`, "hello"},
		{`RETURN trim(BOTH 'xy' FROM 'xxyyhelloxyxy')`, "hello"},
		{`RETURN trim(LEADING 'xy' FROM 'xxyyhelloxyxy')`, "helloxyxy"},
		{`RETURN trim(TRAILING 'xy' FROM 'xxyyhelloxyxy')`, "xxyyhello"},
		{`RETURN trim(LEADING FROM '  hello  ')`, "hello  "},
		{`RETURN trim(TRAILING FROM '  hello  ')`, "  hello"},
		{`RETURN btrim('x')`, "x"},
		{`RETURN btrim('hello', '')`, "hello"},
		{`RETURN trim(' hello ')`, "hello"},
		{`RETURN btrim(null), ltrim(null, 'x'), rtrim('hello', null), trim(null FROM 'x')`, nil},
	}
	for _, test := range cases {
		result := run(t, g, test.query)
		if got := col(result, 0); !reflect.DeepEqual(got, []any{test.want}) {
			t.Errorf("%s = %#v, want %#v", test.query, got, test.want)
		}
	}
	for _, query := range []string{
		`RETURN btrim('x', 1)`,
		`RETURN ltrim('x', 1)`,
		`RETURN rtrim('x', 1)`,
		`RETURN trim('x', 1)`,
		`RETURN trim(LEADING 'x' 'xx')`,
	} {
		if err := runErr(t, g, query); err == nil {
			t.Errorf("invalid trim call succeeded: %s", query)
		}
	}
}

func TestStringTrimFunctionCatalogMetadata(t *testing.T) {
	want := map[string]map[string]string{
		"btrim": {
			"btrim(input :: STRING) :: STRING":                                "Returns the given `STRING` with leading and trailing whitespace removed.",
			"btrim(input :: STRING, trimCharacterString :: STRING) :: STRING": "Returns the given `STRING` with leading and trailing `trimCharacterString` characters removed.",
		},
		"ltrim": {
			"ltrim(input :: STRING) :: STRING":                                "Returns the given `STRING` with leading whitespace removed.",
			"ltrim(input :: STRING, trimCharacterString :: STRING) :: STRING": "Returns the given `STRING` with leading `trimCharacterString` characters removed.",
		},
		"rtrim": {
			"rtrim(input :: STRING) :: STRING":                                "Returns the given `STRING` with trailing whitespace removed.",
			"rtrim(input :: STRING, trimCharacterString :: STRING) :: STRING": "Returns the given `STRING` with trailing `trimCharacterString` characters removed.",
		},
		"trim": {
			"trim(input :: STRING) :: STRING": "Returns the given `STRING` with leading and trailing whitespace removed.",
			"trim([[LEADING | TRAILING | BOTH] [trimCharacterString :: STRING] FROM] input :: STRING) :: STRING": "Returns the given `STRING` with leading and/or trailing `trimCharacterString` removed.",
		},
	}
	for _, function := range RegisteredFunctions() {
		signatures, ok := want[function.Name]
		if !ok {
			continue
		}
		wantDescription, exists := signatures[function.Signature]
		delete(signatures, function.Signature)
		if function.ReturnDescription != "STRING" || !exists || function.Description != wantDescription {
			t.Errorf("%s metadata = %+v", function.Name, function)
		}
		if len(function.ArgumentDescription) == 0 {
			t.Errorf("%s has no argument metadata", function.Name)
		}
		if function.Name == "btrim" || function.Name == "ltrim" || function.Name == "rtrim" {
			inputIndex := 0
			wantInputDescription := "A value from which all leading and trailing whitespace will be removed."
			if function.Name == "ltrim" {
				wantInputDescription = "A value in which all leading whitespace will be removed."
			}
			if strings.Contains(function.Signature, "trimCharacterString") {
				inputIndex = 0
				wantInputDescription = "A value from which the leading and trailing trim character will be removed."
				if function.Name == "ltrim" {
					wantInputDescription = "A value from which the leading trim character will be removed."
				}
			}
			if got := argumentDescription(function.ArgumentDescription, inputIndex); got != wantInputDescription {
				t.Errorf("%s signature %q input description = %q, want %q", function.Name, function.Signature, got, wantInputDescription)
			}
		}
		if function.Name == "trim" {
			inputIndex := len(function.ArgumentDescription) - 1
			wantInputDescription := "A value from which all leading and trailing whitespace will be removed."
			if inputIndex == 2 {
				wantInputDescription = "A value from which all leading and/or trailing trim characters will be removed."
			}
			if got := argumentDescription(function.ArgumentDescription, inputIndex); got != wantInputDescription {
				t.Errorf("trim signature %q input description = %q, want %q", function.Signature, got, wantInputDescription)
			}
		}
	}
	for name, signatures := range want {
		if len(signatures) != 0 {
			t.Errorf("%s function overloads missing from catalog: %v", name, signatures)
		}
	}
}

func argumentDescription(arguments []any, index int) string {
	if index < 0 || index >= len(arguments) {
		return ""
	}
	metadata, _ := arguments[index].(map[string]any)
	description, _ := metadata["description"].(string)
	return description
}
