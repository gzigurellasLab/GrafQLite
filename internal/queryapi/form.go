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
}

var forms = []form{{jsonType, plain}}

// wantedForm returns the form that an Accept header prefers.
func wantedForm(headers []string) (wanted form, ok bool) {
	type choice struct {
		name   string
		weight float64
	}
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
		choices = append(choices, choice{name, weight})
	}
	if strings.TrimSpace(strings.Join(headers, "")) == "" {
		return forms[0], true
	}
	slices.SortStableFunc(choices, func(a, b choice) int { return cmp.Compare(b.weight, a.weight) })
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
