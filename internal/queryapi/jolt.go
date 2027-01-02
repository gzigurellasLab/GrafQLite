package queryapi

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// jolt writes an event in each line. Its values can name their types.
type jolt struct {
	strict     bool // all values name their types
	sequence   bool // a character begins each event
	numericIDs bool // as before version 2
}

// joltOf returns the layout for a type of content.
func joltOf(choice choice) (jolt, bool) {
	name, sequence := strings.CutSuffix(choice.name, "+json-seq")
	layout := jolt{strict: strings.EqualFold(choice.parameters["strict"], "true"), sequence: sequence}
	switch name {
	case "application/vnd.neo4j.jolt-v2":
		return layout, true
	case "application/vnd.neo4j.jolt", "application/vnd.neo4j.jolt-v1":
		layout.numericIDs = true
		return layout, true
	}
	return layout, false
}

// begin adds the start of an event with one field, which is an object or a list.
func (j jolt) begin(text []byte, event string) []byte {
	if j.sequence {
		text = append(text, 0x1E)
	}
	return append(text, `{"`+event+`":`...)
}

func (j jolt) start(text []byte) []byte { return text }

func (j jolt) header(text []byte, _ bool, fields []any) []byte {
	text, _ = appendList(append(j.begin(text, "header"), `{"fields":`...), fields, plain)
	return append(text, "}}\n"...)
}

// row adds only the values: Jolt has no graphs.
func (j jolt) row(text []byte, _ bool, row []any, _ []string, _ map[string]node) ([]byte, error) {
	text, err := appendList(j.begin(text, "data"), row, j.value)
	return append(text, "}\n"...), err
}

func (j jolt) summary(text []byte, summary map[string]any, counted bool) ([]byte, error) {
	said, err := appendOlderSummary(nil, summary, counted, j.value)
	if err != nil {
		return text, err
	}
	text = append(append(j.begin(text, "summary"), '{'), bytes.TrimPrefix(said, []byte{','})...)
	return append(text, "}}\n"...), nil
}

func (j jolt) failed(text []byte) []byte { return text }

const deprecatedFormat = `{"code":"Neo.ClientNotification.Request.DeprecatedFormat","severity":"WARNING","title":"The client made a request for a format which has been deprecated.",` +
	`"description":"The requested format has been deprecated. ('application/vnd.neo4j.jolt' and 'application/vnd.neo4j.jolt-v1' have been deprecated and will be removed in a future version. Please use 'application/vnd.neo4j.jolt-v2'.)"},`

func (j jolt) finish(text, notifications []byte, err error, last []byte) []byte {
	if err != nil {
		text = appendErrors(append(j.begin(text, "error"), `{"errors":`...), err)
		text = append(text, "}}\n"...)
	}
	text = append(append(j.begin(text, "info"), `{"notifications":[`...), notifications...)
	if j.numericIDs {
		text = append(text, deprecatedFormat...)
	}
	text = append(append(text, deprecation+"]"...), last...)
	return append(text, "}}\n"...)
}

// value adds a value with the name of its type, unless JSON has the same type
// and the client does not want all names.
func (j jolt) value(text []byte, value any) ([]byte, error) {
	value, err := fromBolt(value)
	if err != nil {
		return text, err
	}
	switch value := value.(type) {
	case nil:
		return append(text, "null"...), nil
	case bool:
		if j.strict {
			return appendTyped(text, "?", strconv.FormatBool(value)), nil
		}
		return strconv.AppendBool(text, value), nil
	case int64:
		return j.integer(text, value), nil
	case float64:
		return appendTyped(text, "R", cypher.FormatFloat(value)), nil
	case string:
		if j.strict {
			return appendTyped(text, "U", value), nil
		}
		return appendText(text, value), nil
	case []byte:
		return appendTyped(text, "#", strings.ToUpper(hex.EncodeToString(value))), nil
	case graph.ByteArray:
		return j.value(text, []byte(value))
	case node:
		return j.node(text, value)
	case relationship:
		return j.relationship(text, value, "->")
	case path:
		return j.path(text, value)
	case []any:
		if j.strict {
			text, err = appendList(append(text, `{"[]":`...), value, j.value)
			return append(text, '}'), err
		}
		return appendList(text, value, j.value)
	case graph.Vector:
		return j.value(text, value.Coordinates())
	case float32:
		return appendTyped(text, "R", cypher.FormatFloat32(value)), nil
	case map[string]any:
		text, err = appendMap(append(text, `{"{}":`...), value, j.value)
		return append(text, '}'), err
	case cypher.PointValue:
		return appendTyped(text, "@", strings.Replace(pointText(value), "POINT (", "POINT(", 1)), nil
	case cypher.UUIDValue:
		return appendText(text, value.String()), nil
	}
	return appendTyped(text, "T", fmt.Sprint(value)), nil
}

func appendTyped(text []byte, kind, value string) []byte {
	return append(appendText(append(text, `{"`+kind+`":`...), value), '}')
}

// integer adds a number. Those with more than 32 bits are always a text, and in
// strict mode Neo4j gives them the name of a FLOAT.
func (j jolt) integer(text []byte, value int64) []byte {
	small := value >= math.MinInt32 && value <= math.MaxInt32
	switch {
	case small && !j.strict:
		return strconv.AppendInt(text, value, 10)
	case !small && j.strict:
		return appendTyped(text, "R", strconv.FormatInt(value, 10))
	}
	return appendTyped(text, "Z", strconv.FormatInt(value, 10))
}

func (j jolt) id(text []byte, number int64, id string) []byte {
	if j.numericIDs {
		return strconv.AppendInt(text, number, 10)
	}
	return appendText(text, id)
}

func (j jolt) node(text []byte, n node) ([]byte, error) {
	text = j.id(append(text, `{"()":[`...), n.number, n.id)
	text, _ = appendList(append(text, ','), n.labels, plain)
	text, err := appendMap(append(text, ','), n.properties, j.value)
	return append(text, "]}"...), err
}

// relationship adds a relationship in one of its directions, "->" or "<-", with
// the node that comes first before its type.
func (j jolt) relationship(text []byte, r relationship, direction string) ([]byte, error) {
	if direction == "<-" {
		r.start, r.end, r.startNumber, r.endNumber = r.end, r.start, r.endNumber, r.startNumber
	}
	text = j.id(append(text, `{"`+direction+`":[`...), r.number, r.id)
	text = j.id(append(text, ','), r.startNumber, r.start)
	text = appendText(append(text, ','), r.kind)
	text = j.id(append(text, ','), r.endNumber, r.end)
	text, err := appendMap(append(text, ','), r.properties, j.value)
	return append(text, "]}"...), err
}

func (j jolt) path(text []byte, elements path) ([]byte, error) {
	var current string
	text, err := appendList(append(text, `{"..":`...), elements, func(text []byte, element any) ([]byte, error) {
		switch element := element.(type) {
		case node:
			current = element.id
			return j.node(text, element)
		case relationship:
			if element.start != current {
				return j.relationship(text, element, "<-")
			}
			return j.relationship(text, element, "->")
		}
		return text, nil
	})
	return append(text, '}'), err
}
