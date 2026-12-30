// Package gqlstatus describes errors with the status objects of GQL, as Neo4j
// sends them next to its own error codes.
package gqlstatus

import (
	"errors"
	"fmt"
)

// Status is the status of an error. Cause tells more about it.
type Status struct {
	Code    string
	Message string
	Cause   *Status
}

type condition struct{ name, detail, message string }

const (
	data       = "data exception"
	syntax     = "syntax error or access rule violation"
	processing = "general processing exception"
)

var conditions = map[string]condition{
	"22000": {data, "", ""},
	"22003": {data, "numeric value out of range", "The numeric value %v is outside the required range."},
	"22G03": {data, "invalid value type", ""},
	"22N01": {data, "invalid type", "Expected the value %v to be of type %s, but was of type %s."},
	"22N03": {data, "specified numeric value out of range", "Expected '%s' to be of type %s and in the range %v to %v but found %v."},
	"22N04": {data, "invalid input value", "Invalid input '%s' for %s. Expected %s."},
	"22N05": {data, "input failed validation", "Invalid input '%v' for %s."},
	"22N27": {data, "invalid entity type", "Invalid input '%s' for %s. Expected to be %s."},
	"22N64": {data, "constraint does not exist", "The constraint '%s' does not exist."},
	"22N65": {data, "equivalent constraint already exists", "An equivalent constraint already exists: '%s'"},
	"22N66": {data, "conflicting constraint already exists", "A conflicting constraint already exists: '%s'"},
	"22N67": {data, "duplicated constraint name", "A constraint with the same name already exists: `%s`"},
	"22N69": {data, "index does not exist", "The index '%s' does not exist."},
	"22N70": {data, "equivalent index already exists", "An equivalent index already exists: '%s'"},
	"22N71": {data, "duplicated index name", "An index with the same name already exists: `%s`"},
	"22N73": {data, "constraint conflicts with existing index", "Constraint conflicts with already existing index '%s'."},
	"22N74": {data, "index conflicts with existing constraint", "Index conflicts with already existing index owned by constraint `%s`."},
	"22N75": {data, "constraint contains duplicated tokens", "The constraint specified by '%s' includes a label, relationship type, or property key with name '%s' more than once."},
	"22N76": {data, "index contains duplicated tokens", "The index specified by '%s' includes a label, relationship type, or property key with name '%s' more than once."},
	"22N77": {data, "property presence verification failed", "%s"},
	"22N78": {data, "property type verification failed", "%s"},
	"22N79": {data, "property uniqueness constraint violated", "Property uniqueness constraint violated: %s."},
	"22N80": {data, "index entry conflict", "Index entry conflict: %s."},
	"22N81": {data, "expression type unsupported here", "Invalid input: %s is not supported in %s."},
	"22NBC": {data, "index belongs to constraint", "Index belongs to constraint '%s'."},
	"22NCG": {data, "wrong index type", "Expected the index `%s` to be a %s index but was a %s index."},
	"42001": {syntax, "invalid syntax", ""},
	"50N10": {processing, "index drop failed", "Unable to drop '%s'."},
	"50N11": {processing, "constraint creation failed", "Unable to create '%s'."},
	"50N12": {processing, "constraint drop failed", "Unable to drop '%s'."},
}

// New returns the status with this code. The arguments complete its message.
func New(code string, args ...any) *Status {
	return &Status{Code: code, Message: fmt.Sprintf(conditions[code].message, args...)}
}

// Because adds the cause of the status.
func (s *Status) Because(code string, args ...any) *Status {
	s.Cause = New(code, args...)
	return s
}

func (s *Status) Description() string {
	known := conditions[s.Code]
	text := "error: " + known.name
	if known.detail != "" {
		text += " - " + known.detail
	}
	if s.Message != "" {
		text += ". " + s.Message
	}
	return text
}

func (s *Status) Classification() string {
	if s.Code == "50N10" || s.Code == "50N11" {
		return "DATABASE_ERROR"
	}
	return "CLIENT_ERROR"
}

// Of returns the status of an error that has one, or nil.
func Of(err error) *Status {
	var described interface{ GQLStatus() *Status }
	if errors.As(err, &described) {
		return described.GQLStatus()
	}
	return nil
}
