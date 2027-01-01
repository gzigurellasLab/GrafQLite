package db

import (
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// changeSelector says which changes db.cdc.query returns. Empty fields accept
// everything.
type changeSelector struct {
	elementSelector
	entity, operation, relationshipType string
	changesTo                           []string
	start, end                          elementSelector
	metadata                            map[string]any // users
	transactionMetadata                 map[string]any
}

// elementSelector selects an element as it was before or after its change.
type elementSelector struct {
	elementID string
	labels    []string
	key       map[string]any
}

func parseChangeSelectors(values []any) ([]changeSelector, error) {
	selectors := make([]changeSelector, len(values))
	for i, value := range values {
		fields, ok := value.(map[string]any)
		if !ok {
			return nil, selectorError("A selector must be a MAP.")
		}
		s := &selectors[i]
		for name, value := range fields {
			known, valid := s.set(name, value)
			switch name {
			case "select":
				s.entity, _ = value.(string)
				known, valid = true, slices.Contains([]string{"e", "n", "r"}, s.entity)
			case "operation":
				s.operation, _ = value.(string)
				known, valid = true, slices.Contains([]string{"c", "u", "d"}, s.operation)
			case "changesTo":
				s.changesTo, valid = textsIn(value)
				known = true
			case "type":
				s.relationshipType, valid = value.(string)
				known = true
			case "executingUser", "authenticatedUser":
				if s.metadata == nil {
					s.metadata = map[string]any{}
				}
				s.metadata[name], valid = value.(string)
				known = true
			case "txMetadata":
				s.transactionMetadata, valid = value.(map[string]any)
				known = true
			case "start", "end":
				selector, err := parseEndSelector(name, value)
				if err != nil {
					return nil, err
				}
				if name == "start" {
					s.start = selector
				} else {
					s.end = selector
				}
				continue
			}
			if err := checkField(name, known, valid); err != nil {
				return nil, err
			}
		}
	}
	return selectors, nil
}

// parseEndSelector reads the selector of the start or the end of a relationship.
func parseEndSelector(end string, value any) (elementSelector, error) {
	var s elementSelector
	fields, ok := value.(map[string]any)
	if !ok {
		return s, checkField(end, true, false)
	}
	for name, value := range fields {
		if name == "select" {
			if entity, _ := value.(string); entity != "n" {
				status := gqlstatus.New("51N67", entity, end, "n")
				return s, NewCommandError(procedureCallFailed, status.Message, status)
			}
			continue
		}
		known, valid := s.set(name, value)
		if err := checkField(end+"."+name, known, valid); err != nil {
			return s, err
		}
	}
	return s, nil
}

// set takes a field that selectors of nodes and of relationships have.
func (s *elementSelector) set(name string, value any) (known, valid bool) {
	switch name {
	case "elementId":
		s.elementID, valid = value.(string)
	case "labels":
		s.labels, valid = textsIn(value)
	case "key":
		s.key, valid = value.(map[string]any)
	default:
		return false, false
	}
	return true, valid
}

func checkField(name string, known, valid bool) error {
	switch {
	case !known:
		return selectorError("A selector has no field `%s`.", name)
	case !valid:
		return selectorError("The field `%s` of a selector has a wrong value.", name)
	}
	return nil
}

const procedureCallFailed = "Neo.ClientError.Procedure.ProcedureCallFailed"

func selectorError(format string, args ...any) error {
	return commandErrorf(procedureCallFailed, format, args...)
}

func textsIn(value any) ([]string, bool) {
	if texts, ok := value.([]string); ok {
		return texts, true
	}
	values, ok := value.([]any)
	texts := make([]string, len(values))
	for i := range values {
		text, isText := values[i].(string)
		texts[i], ok = text, ok && isText
	}
	return texts, ok
}

func (s changeSelector) matches(event changeEvent, metadata map[string]any) bool {
	ofTransaction, _ := metadata["txMetadata"].(map[string]any)
	if !containsValues(metadata, s.metadata) || !containsValues(ofTransaction, s.transactionMetadata) {
		return false
	}
	if s.entity != "" && s.entity != "e" && s.entity != event.value["eventType"] ||
		s.operation != "" && s.operation != event.value["operation"] ||
		s.relationshipType != "" && s.relationshipType != event.value["type"] {
		return false
	}
	return containsAll(event.changed, s.changesTo) &&
		s.elementSelector.matches(event.element) && s.start.matches(event.start) && s.end.matches(event.end)
}

func (s elementSelector) matches(versions []elementVersion) bool {
	if s.elementID == "" && len(s.labels) == 0 && s.key == nil {
		return true
	}
	withLabels := func(e elementVersion) bool { return containsAll(e.labels, s.labels) }
	withKey := func(e elementVersion) bool {
		return slices.ContainsFunc(e.keys, func(key any) bool { return sameKey(key.(map[string]any), s.key) })
	}
	return len(versions) != 0 && (s.elementID == "" || s.elementID == versions[0].elementID) &&
		(len(s.labels) == 0 || slices.ContainsFunc(versions, withLabels)) &&
		(s.key == nil || slices.ContainsFunc(versions, withKey))
}

func containsAll(texts, wanted []string) bool {
	return !slices.ContainsFunc(wanted, func(text string) bool { return !slices.Contains(texts, text) })
}

func sameKey(a, b map[string]any) bool { return len(a) == len(b) && containsValues(a, b) }

func containsValues(values, wanted map[string]any) bool {
	for name, value := range wanted {
		if found, exists := values[name]; !exists || !cypher.Equal(found, value) {
			return false
		}
	}
	return true
}
