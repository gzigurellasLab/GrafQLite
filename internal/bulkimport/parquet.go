package bulkimport

import (
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/parquet-go/parquet-go"
	"github.com/parquet-go/parquet-go/deprecated"
	"github.com/parquet-go/parquet-go/format"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

const parquetMagic = "PAR1"

// parquetReader reads the rows of a file as values, and not as texts.
type parquetReader struct {
	file    *parquet.File
	columns []*parquet.Column // the top ones
	leaves  [][]int           // of these columns, by their index
	groups  []parquet.RowGroup
	rows    parquet.Rows // of the group that is being read, or nil
	buffer  []parquet.Row
	next    []parquet.Row // in the buffer
	row     int64
}

// entries are the values of a column that gives one property for each of them: a
// map or a structure. The name of the column is before theirs, and not the one in
// a header, as in Neo4j.
type entries []entry

type entry struct {
	name  string
	value any
}

// in returns the entries with a name before theirs, and those inside them too.
func (e entries) in(name string) entries {
	var all entries
	for _, entry := range e {
		entry.name = name + "." + entry.name
		if inner, isMap := entry.value.(entries); isMap {
			all = append(all, inner.in(entry.name)...)
		} else {
			all = append(all, entry)
		}
	}
	return all
}

// openParquet opens a file. One that is not a local file is copied to one, as
// its description is at the end.
func openParquet(name string) (_ *parquetReader, _ io.Closer, err error) {
	source, err := openRaw(name)
	if err != nil {
		return nil, nil, err
	}
	local, isLocal := source.(*os.File)
	if !isLocal {
		if local, err = os.CreateTemp("", "gql-import-*.parquet"); err != nil {
			return nil, nil, errors.Join(err, source.Close())
		}
		_ = os.Remove(filepath.Clean(local.Name())) // it exists until it is closed
		_, err = io.Copy(local, source)
		if err = errors.Join(err, source.Close()); err != nil {
			return nil, nil, errors.Join(err, local.Close())
		}
	}
	reader, err := newParquetReader(local)
	if err != nil {
		return nil, nil, errors.Join(fmt.Errorf("%s: %w", name, err), local.Close())
	}
	return reader, local, nil
}

func newParquetReader(source *os.File) (_ *parquetReader, err error) {
	defer recoverParquet(&err)
	information, err := source.Stat()
	if err != nil {
		return nil, err
	}
	file, err := parquet.OpenFile(source, information.Size(), parquet.SkipPageIndex(true), parquet.SkipBloomFilters(true))
	if err != nil {
		return nil, err
	}
	r := &parquetReader{file: file, columns: file.Root().Columns(), groups: file.RowGroups(), buffer: make([]parquet.Row, 256)}
	for _, column := range r.columns {
		r.leaves = append(r.leaves, leavesOf(column))
	}
	return r, nil
}

// recoverParquet makes an error of a panic, which a damaged file can cause in the
// library.
func recoverParquet(err *error) {
	if problem := recover(); problem != nil {
		*err = fmt.Errorf("the file is damaged: %v", problem)
	}
}

func leavesOf(column *parquet.Column) []int {
	if column.Leaf() {
		return []int{column.Index()}
	}
	var all []int
	for _, child := range column.Columns() {
		all = append(all, leavesOf(child)...)
	}
	return all
}

// names returns the names of the columns.
func (r *parquetReader) names() []any {
	names := make([]any, len(r.columns))
	for i, column := range r.columns {
		names[i] = column.Name()
	}
	return names
}

// Line returns the number of the last row.
func (r *parquetReader) Line() int64 { return r.row }

// Read returns the values of the next row.
func (r *parquetReader) Read() (values []any, err error) {
	defer recoverParquet(&err)
	for len(r.next) == 0 {
		if r.rows == nil {
			if len(r.groups) == 0 {
				return nil, io.EOF
			}
			r.rows, r.groups = r.groups[0].Rows(), r.groups[1:]
		}
		count, err := r.rows.ReadRows(r.buffer)
		r.next = r.buffer[:count]
		if errors.Is(err, io.EOF) {
			// The rows before the end stay valid until the next group.
			if count == 0 {
				err = r.rows.Close()
				r.rows = nil
			} else {
				err = nil
			}
		}
		if err != nil {
			return nil, err
		}
	}
	row := r.next[0]
	r.next = r.next[1:]
	r.row++
	byLeaf := map[int][]parquet.Value{}
	row.Range(func(index int, values []parquet.Value) bool {
		byLeaf[index] = values
		return true
	})
	values = make([]any, len(r.columns))
	for i, column := range r.columns {
		leaves := make([][]parquet.Value, len(r.leaves[i]))
		for n, leaf := range r.leaves[i] {
			leaves[n] = byLeaf[leaf]
		}
		if values[i], err = valueOf(column, leaves); err != nil {
			return nil, fmt.Errorf("%s: %w", column.Name(), err)
		}
		switch value := values[i].(type) {
		case string:
			if value == "" {
				values[i] = nil // as Neo4j, which gives no property and no label
			}
		case entries:
			values[i] = value.in(column.Name())
		}
	}
	return values, nil
}

// valueOf puts a value together from the values of the leaves below a column. The
// levels of these say what is null and where a repetition begins.
func valueOf(column *parquet.Column, leaves [][]parquet.Value) (any, error) {
	if len(leaves) == 0 || len(leaves[0]) == 0 || leaves[0][0].DefinitionLevel() < column.MaxDefinitionLevel() {
		if column.Repeated() {
			return []any{}, nil
		}
		return nil, nil
	}
	if !column.Repeated() {
		return contentOf(column, leaves)
	}
	parts := make([][][]parquet.Value, len(leaves))
	for i, values := range leaves {
		parts[i] = repetitions(values, column.MaxRepetitionLevel())
		if len(parts[i]) != len(parts[0]) {
			return nil, errors.New("the lengths of a repetition differ")
		}
	}
	list := make([]any, len(parts[0]))
	part := make([][]parquet.Value, len(leaves))
	for n := range list {
		for i := range leaves {
			part[i] = parts[i][n]
		}
		var err error
		if list[n], err = contentOf(column, part); err != nil {
			return nil, err
		}
	}
	return list, nil
}

func repetitions(values []parquet.Value, level int) [][]parquet.Value {
	var parts [][]parquet.Value
	start := 0
	for i := 1; i <= len(values); i++ {
		if i == len(values) || values[i].RepetitionLevel() <= level {
			parts, start = append(parts, values[start:i]), i
		}
	}
	return parts
}

// contentOf returns a value that is there.
func contentOf(column *parquet.Column, leaves [][]parquet.Value) (any, error) {
	if column.Leaf() {
		return leafValue(column.Type(), leaves[0][0])
	}
	children := column.Columns()
	kind := column.Type().LogicalType()
	converted := column.Type().ConvertedType()
	is := func(logical bool, older ...deprecated.ConvertedType) bool {
		return logical || converted != nil && slices.Contains(older, *converted)
	}
	_, isList := logicalValue(kind).(*format.ListType)
	_, isMap := logicalValue(kind).(*format.MapType)
	if len(children) == 1 && children[0].Repeated() {
		switch repeated := children[0]; {
		case is(isMap, deprecated.Map, deprecated.MapKeyValue) && len(repeated.Columns()) == 2:
			return mapOf(repeated, leaves)
		case is(isList, deprecated.List):
			return listOf(column, repeated, leaves)
		}
	}
	return structureOf(children, leaves)
}

func logicalValue(kind *format.LogicalType) format.LogicalTypeValue {
	if kind == nil {
		return nil
	}
	return kind.Value
}

func structureOf(children []*parquet.Column, leaves [][]parquet.Value) (any, error) {
	all := make(entries, len(children))
	for i, child := range children {
		count := len(leavesOf(child))
		value, err := valueOf(child, leaves[:count])
		if err != nil {
			return nil, err
		}
		all[i], leaves = entry{child.Name(), value}, leaves[count:]
	}
	return all, nil
}

// mapOf returns the entries of a map. Each part of the repeated column has a key
// and a value.
func mapOf(repeated *parquet.Column, leaves [][]parquet.Value) (any, error) {
	parts, err := valueOf(repeated, leaves)
	if err != nil {
		return nil, err
	}
	var all entries
	for _, part := range parts.([]any) {
		pair := part.(entries)
		if pair[0].value != nil {
			all = append(all, entry{textOf(pair[0].value), pair[1].value})
		}
	}
	return all, nil
}

// listOf returns the elements of a list. Most lists have a group of one column
// around each element, and some old ones have not.
func listOf(list, repeated *parquet.Column, leaves [][]parquet.Value) (any, error) {
	parts, err := valueOf(repeated, leaves)
	if err != nil {
		return nil, err
	}
	values := parts.([]any)
	inGroup := !repeated.Leaf() && len(repeated.Columns()) == 1 && repeated.Name() != "array" && repeated.Name() != list.Name()+"_tuple"
	for i, value := range values {
		if group, ok := value.(entries); ok && inGroup {
			values[i] = group[0].value
		}
	}
	return slices.DeleteFunc(values, func(value any) bool { return value == nil }), nil
}

// leafValue returns the value of Cypher for one of Parquet.
func leafValue(kind parquet.Type, value parquet.Value) (any, error) {
	switch logical := logicalValue(kind.LogicalType()).(type) {
	case *format.DateType:
		return dateOfDays(int64(value.Int32())), nil
	case *format.TimeType:
		at := time.Unix(0, clockOf(value)*int64(unitOf(logical.Unit))).UTC()
		if logical.IsAdjustedToUTC {
			return cypher.NewTimeValue(at), nil
		}
		return cypher.NewLocalTimeValue(at), nil
	case *format.TimestampType:
		unit := int64(unitOf(logical.Unit))
		perSecond := int64(time.Second) / unit
		at := time.Unix(value.Int64()/perSecond, value.Int64()%perSecond*unit).UTC()
		if logical.IsAdjustedToUTC {
			return cypher.NewDateTimeValue(at), nil
		}
		return cypher.NewLocalDateTimeValue(at), nil
	case *format.DecimalType:
		return decimalText(value, int(logical.Scale)), nil
	case *format.IntType:
		if !logical.IsSigned && logical.BitWidth == 64 && value.Int64() < 0 {
			return nil, fmt.Errorf("%d is too large for an INTEGER", value.Uint64())
		}
		if !logical.IsSigned && value.Kind() == parquet.Int32 {
			return int64(value.Uint32()), nil
		}
	case *format.StringType, *format.EnumType, *format.JsonType:
		return string(value.ByteArray()), nil
	case *format.Float16Type:
		return cypher.Text(float16(value.ByteArray())), nil // as Neo4j, which has a text for it
	case *format.UUIDType:
		b := value.ByteArray()
		return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
	}
	if converted := kind.ConvertedType(); converted != nil && *converted == deprecated.Interval {
		return interval(value.ByteArray()), nil
	}
	switch value.Kind() {
	case parquet.Boolean:
		return value.Boolean(), nil
	case parquet.Int32:
		return int64(value.Int32()), nil
	case parquet.Int64:
		return value.Int64(), nil
	case parquet.Float:
		return strconv.ParseFloat(strconv.FormatFloat(float64(value.Float()), 'g', -1, 32), 64) // 1.1, and not 1.100000023841858
	case parquet.Double:
		return value.Double(), nil
	}
	return fmt.Sprintf("0x%X", value.Bytes()), nil
}

// dateOfDays returns the date that is some days after 1970-01-01.
func dateOfDays(days int64) any { return cypher.NewDateValue(time.Unix(days*86400, 0).UTC()) }

// float16 reads a number with a sign, 5 bits for the exponent, and 10 for the
// fraction.
func float16(data []byte) float64 {
	bits := int(data[0]) | int(data[1])<<8
	exponent, number := bits>>10&31, float64(bits&1023)
	switch exponent {
	case 0:
		number = math.Ldexp(number, -24)
	case 31:
		if number = math.Inf(1); bits&1023 != 0 {
			number = math.NaN()
		}
	default:
		number = math.Ldexp(number+1024, exponent-25)
	}
	if bits>>15 != 0 {
		number = -number
	}
	return number
}

func clockOf(value parquet.Value) int64 {
	if value.Kind() == parquet.Int32 {
		return int64(value.Int32())
	}
	return value.Int64()
}

func unitOf(unit format.TimeUnit) time.Duration {
	switch unit.Value.(type) {
	case *format.MilliSeconds:
		return time.Millisecond
	case *format.MicroSeconds:
		return time.Microsecond
	}
	return time.Nanosecond
}

func decimalText(value parquet.Value, scale int) string {
	number := new(big.Int)
	switch value.Kind() {
	case parquet.Int32:
		number.SetInt64(int64(value.Int32()))
	case parquet.Int64:
		number.SetInt64(value.Int64())
	default:
		digits := value.ByteArray()
		number.SetBytes(digits)
		if len(digits) > 0 && digits[0] >= 0x80 { // it is negative
			number.Sub(number, new(big.Int).Lsh(big.NewInt(1), uint(8*len(digits))))
		}
	}
	if scale <= 0 {
		return number.String()
	}
	text, sign := new(big.Int).Abs(number).String(), ""
	if number.Sign() < 0 {
		sign = "-"
	}
	if missing := scale + 1 - len(text); missing > 0 {
		text = strings.Repeat("0", missing) + text
	}
	return sign + text[:len(text)-scale] + "." + text[len(text)-scale:]
}

// interval reads months, days, and milliseconds, which have four bytes each.
func interval(data []byte) any {
	var parts [3]int64
	for i := range parts {
		for n := 3; n >= 0; n-- {
			parts[i] = parts[i]<<8 | int64(data[4*i+n])
		}
	}
	return cypher.NewDurationValue(parts[0], parts[1], parts[2]/1000, parts[2]%1000*1_000_000)
}

// textOf returns the text that a CSV file would have for a value.
func textOf(value any) string {
	if text, isText := value.(string); isText {
		return text
	}
	return cypher.Text(value)
}

func textsOf(values []any) []string {
	texts := make([]string, len(values))
	for i, value := range values {
		texts[i] = textOf(value)
	}
	return texts
}

func isParquet(name string) (bool, error) {
	source, err := openRaw(name)
	if err != nil {
		return false, err
	}
	begin := make([]byte, len(parquetMagic))
	_, err = io.ReadFull(source, begin)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		err = nil
	}
	return string(begin) == parquetMagic, errors.Join(err, source.Close())
}

// readParquet reads the files of a source. The names of the columns are the
// header if the first file is not one with a header in CSV.
func (i *importer) readParquet(source Source, files []string, nodes bool, add func(record) error) error {
	var columns []column
	var names []any // of the columns in the files, or nil if they are in order
	for n, path := range files {
		known, err := isParquet(path)
		if err != nil {
			return err
		}
		if n == 0 && !known {
			var header []any
			if header, names, err = i.headerOfParquet(path); err == nil {
				columns, err = i.begin(path, header, nodes)
			}
			if err != nil || i.onlyHeaders {
				return err
			}
			continue
		}
		if !known {
			return fmt.Errorf("%s is not a Parquet file", path)
		}
		reader, file, err := openParquet(path)
		if err != nil {
			return err
		}
		if columns == nil {
			names = reader.names()
			columns, err = i.begin(path, names, nodes)
		}
		if err == nil && !i.onlyHeaders {
			err = i.readRows(path, reader, record{source: source, columns: columns}, names, add)
		}
		if err = errors.Join(err, file.Close()); err != nil || i.onlyHeaders {
			return err
		}
	}
	return nil
}

// headerOfParquet reads a file with one line or two. The second one has the names
// that the columns have in the files with data.
func (i *importer) headerOfParquet(path string) (header, names []any, err error) {
	file, err := open(path)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	reader := cypher.NewCSVReader(i.decoded(file), path, i.form(path, nil))
	var lines [][]any
	for {
		fields, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%s, line %d: %w", path, reader.Line(), err)
		}
		lines = append(lines, slices.Clone(fields))
	}
	switch {
	case len(lines) == 1:
		return lines[0], nil, nil
	case len(lines) != 2:
		return nil, nil, headerError(path, "a header for Parquet files has one line or two")
	case len(lines[0]) != len(lines[1]):
		return nil, nil, headerError(path, "the first line has %d names, and the second %d", len(lines[0]), len(lines[1]))
	}
	return lines[0], lines[1], nil
}

func (i *importer) readRows(path string, reader *parquetReader, r record, names []any, add func(record) error) error {
	places := make([]int, len(r.columns))
	for n := range places {
		if places[n] = n; names == nil {
			continue
		}
		places[n] = slices.Index(reader.names(), names[n])
		if places[n] < 0 && r.columns[n].kind != ignoredColumn {
			return fmt.Errorf("%s: there is no column %q", path, names[n])
		}
	}
	for {
		values, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err == nil {
			r.fields = make([]any, len(places))
			for n, place := range places {
				if place >= 0 && place < len(values) {
					r.fields[n] = values[place]
				}
			}
			r.fields = i.clean(r.fields)
			if err = add(r); err != nil {
				err = i.skip(path, reader.Line(), err)
			}
		}
		if err != nil {
			if !errors.As(err, new(*tooManyError)) {
				err = fmt.Errorf("%s, row %d: %w", path, reader.Line(), err)
			}
			return err
		}
	}
}
