package queryapi

import (
	"cmp"
	"mime"
	"slices"
	"strconv"
	"strings"
)

// form is a way to write an answer.
type form struct {
	contentType string
	value       appendValue
	read        readParameter // nil if no request has it
	layout      layout
}

// forms has the types of content, the preferred one first. The versions of JSON
// with types differ in the types that they know.
var forms = []form{
	{jsonType, plain, plainParameter, oneObject},
	typedForm(typedType, 0),
	typedForm(typedType+".v1.0", 0),
	typedForm(typedType+".v1.1", 1),
	typedForm(typedType+".v1.2", 2),
	{"application/jsonl", plain, nil, eventLines},
	typedLines(typedType+".v1.0", 0),
	typedLines(typedType+".v1.1", 1),
	typedLines(typedType+".v1.2", 2),
}

func typedForm(contentType string, version int) form {
	return form{contentType, typedValues(version).append, typedValues(version).read, oneObject}
}

func typedLines(contentType string, version int) form {
	return form{contentType + "+jsonl", typedValues(version).append, nil, eventLines}
}

// formOf returns the form of a request with a Content-Type header.
func formOf(header string) (sent form, ok bool) {
	name, _, err := mime.ParseMediaType(header)
	index := slices.IndexFunc(forms, func(form form) bool { return form.contentType == name })
	if err != nil || index < 0 || forms[index].read == nil {
		return form{}, false
	}
	return forms[index], true
}

// wantedForm returns the form that an Accept header prefers.
func wantedForm(headers []string) (wanted form, ok bool) {
	choices := choicesOf(headers)
	if strings.TrimSpace(strings.Join(headers, "")) == "" {
		return forms[0], true
	}
	for _, choice := range choices {
		if choice.name == "*/*" || choice.name == "application/*" {
			return forms[0], true
		}
		for _, form := range forms {
			if form.contentType == choice.name {
				return form, true
			}
		}
	}
	return form{}, false
}

// choice is a type of content in an Accept header.
type choice struct {
	name       string
	parameters map[string]string
	weight     float64
}

// choicesOf returns the types in Accept headers, the preferred ones first.
func choicesOf(headers []string) []choice {
	var choices []choice
	for _, part := range strings.Split(strings.Join(headers, ","), ",") {
		name, parameters, err := mime.ParseMediaType(part)
		if err != nil {
			continue
		}
		weight := 1.0
		if text, given := parameters["q"]; given {
			weight, _ = strconv.ParseFloat(text, 64)
		}
		choices = append(choices, choice{name, parameters, weight})
	}
	slices.SortStableFunc(choices, func(a, b choice) int { return cmp.Compare(b.weight, a.weight) })
	return choices
}
