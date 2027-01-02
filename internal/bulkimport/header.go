package bulkimport

import (
	"fmt"
	"slices"
	"strings"
)

// columnKind says what the fields of a column are.
type columnKind int

const (
	propertyColumn columnKind = iota
	idColumn
	labelColumn
	startColumn
	endColumn
	typeColumn
	ignoredColumn

	// These are only for changes.
	actionColumn
	removedLabelColumn
	removedPropertyColumn
)

// column is a field of a header, such as age:int or personId:ID(Person).
type column struct {
	text    string // as in the header
	kind    columnKind
	name    string // of the property, or ""
	group   string // of ids
	options map[string]string
	// value returns what a property gets. It is nil if the column has no property.
	value     func(text string) (any, error)
	list      func(texts []string) (any, error) // the same for a list or a vector, or nil
	isText    bool                              // an empty field is a value
	isInteger bool
	isDate    bool
	untyped   bool // the header has no type, and a value of Parquet keeps its own
}

// headerError is the error for a header that cannot be understood.
func headerError(file, format string, args ...any) error {
	return fmt.Errorf("the header in %s: %s", file, fmt.Sprintf(format, args...))
}

// parseHeader returns the columns of a header. The fields after the last colon
// of each text are not case-sensitive.
func (o *Options) parseHeader(file string, fields []any, nodes bool) ([]column, error) {
	columns := make([]column, len(fields))
	for i, field := range fields {
		text, _ := field.(string)
		if o.TrimStrings {
			text = strings.TrimSpace(text)
		}
		parsed, err := o.parseColumn(text)
		if err != nil {
			return nil, headerError(file, "%v", err)
		}
		if nodes && slices.Contains([]columnKind{startColumn, endColumn, typeColumn}, parsed.kind) || !nodes && slices.Contains([]columnKind{idColumn, labelColumn, removedLabelColumn}, parsed.kind) {
			return nil, headerError(file, "%q has no meaning for %s", text, map[bool]string{true: "nodes", false: "relationships"}[nodes])
		}
		for _, before := range columns[:i] {
			if parsed.name != "" && parsed.name == before.name {
				return nil, headerError(file, "both %q and %q are for the property %s", before.text, text, parsed.name)
			}
		}
		columns[i] = parsed
	}
	return columns, checkColumns(file, columns, nodes)
}

func checkColumns(file string, columns []column, nodes bool) error {
	count, groups := map[columnKind]int{}, map[columnKind]string{}
	for _, c := range columns {
		if count[c.kind]++; count[c.kind] > 1 && c.group != groups[c.kind] {
			return headerError(file, "%q has another group than the id before it", c.text)
		}
		groups[c.kind] = c.group
	}
	if nodes {
		return nil
	}
	for kind, name := range map[columnKind]string{startColumn: "START_ID", endColumn: "END_ID"} {
		if count[kind] == 0 {
			return headerError(file, "relationships need a column :%s", name)
		}
	}
	return nil
}

func (o *Options) parseColumn(text string) (column, error) {
	c := column{text: text}
	if strings.TrimSpace(text) == "" {
		c.kind = ignoredColumn
		return c, nil
	}
	rest := text
	if strings.HasSuffix(rest, "}") {
		if start := strings.LastIndexByte(rest, '{'); start >= 0 {
			options, err := parseMap(rest[start:])
			if err != nil {
				return c, fmt.Errorf("%q: %w", text, err)
			}
			c.options, rest = options, rest[:start]
		}
	}
	kind := "string"
	if colon := lastColon(rest); colon >= 0 {
		c.name, kind = rest[:colon], rest[colon+1:]
	} else {
		c.name, c.untyped = rest, true
	}
	if open := strings.IndexByte(kind, '('); open >= 0 && strings.HasSuffix(kind, ")") {
		c.group, kind = kind[open+1:len(kind)-1], kind[:open]
	}
	kind = strings.ToLower(kind)
	special := map[string]columnKind{"id": idColumn, "label": labelColumn, "start_id": startColumn, "end_id": endColumn, "type": typeColumn, "ignore": ignoredColumn,
		"action": actionColumn, "+label": labelColumn, "-label": removedLabelColumn, "-property": removedPropertyColumn}
	if known, found := special[kind]; found {
		c.kind = known
		if known >= actionColumn && !o.changes {
			return c, fmt.Errorf("%q is only for an incremental import", text)
		}
		if label, found := strings.CutPrefix(c.group, "label:"); found && o.changes && known == idColumn {
			if c.options == nil {
				c.options = map[string]string{}
			}
			c.group, c.options["label"] = "", label
		}
		if known != idColumn {
			c.name = ""
			return c, nil
		}
		if c.name == "" && o.changes && o.IDType != "actual" {
			return c, fmt.Errorf("%q needs the name of the property with the id", text)
		}
		if c.name == "" || o.IDType == "actual" {
			c.name = ""
			return c, nil
		}
		kind = o.IDType
		if given := c.options["id-type"]; given != "" {
			kind = strings.ToLower(given)
		} else {
			c.untyped = kind == "string" // which is also the default
		}
	} else if c.group != "" {
		return c, fmt.Errorf("%q: only an id has a group", text)
	} else if c.name == "" {
		return c, fmt.Errorf("%q has no name for a property, which :IGNORE would leave out", text)
	}
	value, err := o.converter(kind, c.options)
	if err != nil {
		return c, fmt.Errorf("%q: %w", text, err)
	}
	c.value, c.isText = value, kind == "string" || kind == "char"
	c.isDate, c.isInteger = kind == "date", slices.Contains([]string{"int", "integer", "long", "short", "byte"}, kind)
	c.list, err = o.textsConverter(kind, c.options)
	return c, err
}

// lastColon returns the place of the last colon that is not in a group.
func lastColon(text string) int {
	if open := strings.LastIndexByte(text, '('); open >= 0 && strings.HasSuffix(text, ")") {
		text = text[:open]
	}
	return strings.LastIndexByte(text, ':')
}

// parseMap reads a map such as {x: 1, crs: 'WGS-84'}. The names come back in
// lower case, and values can do without quotes.
func parseMap(text string) (map[string]string, error) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "{") || !strings.HasSuffix(text, "}") {
		return nil, fmt.Errorf("%q is not a map", text)
	}
	out, rest := map[string]string{}, strings.TrimSpace(text[1:len(text)-1])
	for rest != "" {
		name, after, found := strings.Cut(rest, ":")
		if !found {
			return nil, fmt.Errorf("%q is not a map", text)
		}
		after = strings.TrimSpace(after)
		var value string
		if after != "" && strings.ContainsRune(`'"`, rune(after[0])) {
			if value, after, found = strings.Cut(after[1:], after[:1]); !found {
				return nil, fmt.Errorf("%q has no end quote", text)
			}
			if after = strings.TrimSpace(after); after != "" && after[0] != ',' {
				return nil, fmt.Errorf("%q is not a map", text)
			}
			after = strings.TrimPrefix(after, ",")
		} else {
			value, after, _ = strings.Cut(after, ",")
		}
		out[strings.ToLower(strings.Trim(strings.TrimSpace(name), "'\"`"))] = strings.TrimSpace(value)
		rest = strings.TrimSpace(after)
	}
	return out, nil
}
