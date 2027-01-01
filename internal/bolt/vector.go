package bolt

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// vectorFormats has the coordinate types of vectors with their marks, which are
// those of single numbers in PackStream, and their size in bytes.
var vectorFormats = []struct {
	coordinateType string
	mark           byte
	size           int
}{
	{"INTEGER8", int8Tag, 1}, {"INTEGER16", int16Tag, 2}, {"INTEGER32", int32Tag, 4}, {"INTEGER64", int64Tag, 8},
	{"FLOAT32", 0xC6, 4}, {"FLOAT64", float64Tag, 8},
}

func encodeVector(p *Packer, vector graph.Vector) {
	coordinates := vector.Coordinates()
	for _, format := range vectorFormats {
		if format.coordinateType != vector.CoordinateType() {
			continue
		}
		data := make([]byte, 0, len(coordinates)*format.size)
		for _, coordinate := range coordinates {
			var bits uint64
			switch coordinate := coordinate.(type) {
			case int64:
				bits = uint64(coordinate)
			case float32:
				bits = uint64(math.Float32bits(coordinate))
			case float64:
				bits = math.Float64bits(coordinate)
			}
			var number [8]byte
			binary.BigEndian.PutUint64(number[:], bits)
			data = append(data, number[8-format.size:]...)
		}
		p.PackStructStart(tagVector, 2)
		p.PackBytes([]byte{format.mark})
		p.PackBytes(data)
		return
	}
	encodeList(Dialect{}, p, coordinates)
}

func decodeVector(f *structFields) (any, error) {
	mark, data := f.bytes(), f.bytes()
	if f.err != nil {
		return nil, f.err
	}
	if len(mark) != 1 {
		return nil, fmt.Errorf("Value of size %d exceeded limit of 1", len(mark))
	}
	for _, format := range vectorFormats {
		if format.mark != mark[0] {
			continue
		}
		coordinates := make([]any, len(data)/format.size)
		for i := range coordinates {
			number := make([]byte, 8)
			copy(number[8-format.size:], data[i*format.size:])
			bits := binary.BigEndian.Uint64(number)
			switch format.coordinateType {
			case "FLOAT32":
				coordinates[i] = math.Float32frombits(uint32(bits))
			case "FLOAT64":
				coordinates[i] = math.Float64frombits(bits)
			default:
				unused := 64 - 8*format.size
				coordinates[i] = int64(bits<<unused) >> unused
			}
		}
		return cypher.NewVector(format.coordinateType, coordinates)
	}
	return nil, fmt.Errorf("Illegal value for field \"type\": Given type is not a valid vector value type")
}
