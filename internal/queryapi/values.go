package queryapi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/bolt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The structures of Bolt for the elements of a graph.
const (
	tagNode                = 0x4E
	tagRelationship        = 0x52
	tagUnboundRelationship = 0x72
	tagPath                = 0x50
)

// node and relationship are elements as JSON shows them.
type node struct {
	number     int64
	deleted    bool
	id         string
	labels     []any
	properties map[string]any
}

type relationship struct {
	number                 int64
	startNumber, endNumber int64
	deleted                bool
	id, start, end, kind   string
	properties             map[string]any
}

// fromBolt returns a value of the server as a Cypher value, a node, a
// relationship, or a list of the elements of a path.
func fromBolt(value any) (any, error) {
	structure, ok := value.(*bolt.PackStruct)
	if !ok {
		return value, nil
	}
	fields := structure.Fields
	switch {
	case structure.Tag == tagNode && len(fields) == 4:
		return nodeOf(fields), nil
	case structure.Tag == tagRelationship && len(fields) == 8:
		r := relationship{number: numberOf(fields[0]), startNumber: numberOf(fields[1]), endNumber: numberOf(fields[2]), deleted: fields[4] == nil, kind: textOf(fields[3]), id: textOf(fields[5]), start: textOf(fields[6]), end: textOf(fields[7])}
		r.properties, _ = fields[4].(map[string]any)
		return r, nil
	case structure.Tag == tagPath && len(fields) == 3:
		return pathOf(fields)
	}
	return bolt.DialectFor(6, 1).Decode(value)
}

func textOf(value any) string {
	text, _ := value.(string)
	return text
}

func numberOf(value any) int64 {
	number, _ := value.(int64)
	return number
}

func nodeOf(fields []any) node {
	n := node{number: numberOf(fields[0]), id: textOf(fields[3]), deleted: fields[2] == nil}
	n.labels, _ = fields[1].([]any)
	n.properties, _ = fields[2].(map[string]any)
	return n
}

// path has the nodes and the relationships of a path in their order.
type path []any

// pathOf reads the steps of a path: the number of a relationship, negative
// against its direction, and the index of the next node.
func pathOf(fields []any) (path, error) {
	wrong := fmt.Errorf("a path has wrong steps")
	nodes, _ := fields[0].([]any)
	relationships, _ := fields[1].([]any)
	steps, _ := fields[2].([]any)
	at := func(list []any, index int64, size int) []any {
		if index < 0 || index >= int64(len(list)) {
			return nil
		}
		if structure, ok := list[index].(*bolt.PackStruct); ok && len(structure.Fields) == size {
			return structure.Fields
		}
		return nil
	}
	first := at(nodes, 0, 4)
	if first == nil || len(steps)%2 != 0 {
		return nil, wrong
	}
	current := nodeOf(first)
	elements := path{current}
	for step := range slices.Chunk(steps, 2) {
		number, _ := step[0].(int64)
		index, _ := step[1].(int64)
		r, n := at(relationships, max(number, -number)-1, 4), at(nodes, index, 4)
		if r == nil || n == nil {
			return nil, wrong
		}
		next := nodeOf(n)
		between := relationship{number: numberOf(r[0]), startNumber: current.number, endNumber: next.number, deleted: r[2] == nil, kind: textOf(r[1]), id: textOf(r[3]), start: current.id, end: next.id}
		if number < 0 {
			between.start, between.end = next.id, current.id
			between.startNumber, between.endNumber = next.number, current.number
		}
		between.properties, _ = r[2].(map[string]any)
		elements = append(elements, between, next)
		current = next
	}
	return elements, nil
}

// plain adds a value as JSON without types.
func plain(out []byte, value any) ([]byte, error) {
	value, err := fromBolt(value)
	if err != nil {
		return out, err
	}
	switch value := value.(type) {
	case nil:
		return append(out, "null"...), nil
	case bool:
		return strconv.AppendBool(out, value), nil
	case int64:
		return strconv.AppendInt(out, value, 10), nil
	case float64:
		return appendFloat(out, value), nil
	case string:
		return appendText(out, value), nil
	case []byte:
		return appendText(out, base64.StdEncoding.EncodeToString(value)), nil
	case graph.ByteArray:
		return appendText(out, base64.StdEncoding.EncodeToString(value)), nil
	case []any:
		return appendList(out, value, plain)
	case path:
		return appendList(out, value, plainElement)
	case node, relationship:
		return plainElement(out, value)
	case map[string]any:
		return appendMap(out, value, plain)
	case graph.Vector:
		return appendList(out, value.Coordinates(), func(out []byte, coordinate any) ([]byte, error) {
			if coordinate, ok := coordinate.(float32); ok {
				return append(out, cypher.FormatFloat32(coordinate)...), nil
			}
			return plain(out, coordinate)
		})
	case cypher.PointValue:
		return appendText(out, pointText(value)), nil
	case cypher.DateTimeValue:
		return appendText(out, offsetText(value)), nil
	}
	return appendText(out, fmt.Sprint(value)), nil
}

func plainElement(out []byte, element any) ([]byte, error) {
	out = append(out, `{"elementId":`...)
	var properties map[string]any
	switch element := element.(type) {
	case node:
		out = appendText(out, element.id)
		out = append(out, `,"labels":`...)
		out, _ = appendList(out, element.labels, plain)
		properties = element.properties
	case relationship:
		out = appendText(out, element.id)
		out = append(out, `,"startNodeElementId":`...)
		out = appendText(out, element.start)
		out = append(out, `,"endNodeElementId":`...)
		out = appendText(out, element.end)
		out = append(out, `,"type":`...)
		out = appendText(out, element.kind)
		properties = element.properties
	}
	out = append(out, `,"properties":`...)
	out, err := appendMap(out, properties, plain)
	return append(out, '}'), err
}

// offsetText writes a point in time without the name of its time zone, as
// Neo4j does in JSON without types.
func offsetText(value cypher.DateTimeValue) string {
	text, _, _ := strings.Cut(value.String(), "[")
	return text
}

// pointText writes a point in the format EWKT.
func pointText(point cypher.PointValue) string {
	kind, last := "POINT", ""
	if point.HasZ {
		kind, last = "POINT Z", " "+cypher.FormatFloat(point.Z)
	}
	return fmt.Sprintf("SRID=%d;%s (%s %s%s)", point.SRID, kind, cypher.FormatFloat(point.X), cypher.FormatFloat(point.Y), last)
}

func appendFloat(out []byte, value float64) []byte {
	if text := cypher.FormatFloat(value); math.IsNaN(value) || math.IsInf(value, 0) {
		return append(append(append(out, '"'), text...), '"')
	} else {
		return append(out, text...)
	}
}

type appendValue func([]byte, any) ([]byte, error)

func appendList(out []byte, items []any, add appendValue) ([]byte, error) {
	var err error
	out = append(out, '[')
	for i, item := range items {
		if i > 0 {
			out = append(out, ',')
		}
		if out, err = add(out, item); err != nil {
			return out, err
		}
	}
	return append(out, ']'), nil
}

func appendMap(out []byte, entries map[string]any, add appendValue) ([]byte, error) {
	var err error
	out = append(out, '{')
	for i, key := range slices.Sorted(maps.Keys(entries)) {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(appendText(out, key), ':')
		if out, err = add(out, entries[key]); err != nil {
			return out, err
		}
	}
	return append(out, '}'), nil
}

// appendText adds a string of JSON.
func appendText(out []byte, text string) []byte {
	simple := true
	for i := range len(text) {
		if c := text[i]; c < ' ' || c > '~' || c == '"' || c == '\\' {
			simple = false
			break
		}
	}
	if simple {
		return append(append(append(out, '"'), text...), '"')
	}
	var quoted bytes.Buffer
	encoder := json.NewEncoder(&quoted)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(text) // strings have no errors
	return append(out, bytes.TrimSuffix(quoted.Bytes(), []byte("\n"))...)
}
