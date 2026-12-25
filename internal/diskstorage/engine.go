package diskstorage

import (
	"encoding/binary"
	"fmt"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// --- Fixed record access -------------------------------------------------

func readU64s(buf []byte, n int) [9]uint64 {
	var r [9]uint64
	for i := 0; i < n && i*8+8 <= len(buf); i++ {
		r[i] = binary.LittleEndian.Uint64(buf[i*8 : i*8+8])
	}
	return r
}

func (e *DiskStorageEngine) readNodeRaw(id uint64) ([9]uint64, error) {
	buf, err := e.nodesPM.ReadBytes(int(id)*nodeRecSize, nodeRecSize)
	if err != nil {
		return [9]uint64{}, err
	}
	return readU64s(buf, nodeRecSize/8), nil
}

func (e *DiskStorageEngine) writeNodeRaw(id uint64, rec [9]uint64) error {
	var buf [nodeRecSize]byte
	putU64s(buf[:], rec, nodeRecSize/8)
	return e.nodesPM.WriteBytes(int(id)*nodeRecSize, buf[:])
}

func (e *DiskStorageEngine) readRelRaw(id uint64) ([9]uint64, error) {
	buf, err := e.relsPM.ReadBytes(int(id)*relRecSize, relRecSize)
	if err != nil {
		return [9]uint64{}, err
	}
	return readU64s(buf, relRecSize/8), nil
}

func (e *DiskStorageEngine) writeRelRaw(id uint64, rec [9]uint64) error {
	var buf [relRecSize]byte
	putU64s(buf[:], rec, relRecSize/8)
	return e.relsPM.WriteBytes(int(id)*relRecSize, buf[:])
}

// --- Overflow payload codec ---------------------------------------------
// Node payload : [u32 numLabels][ (u32 len)(bytes) x numLabels ][props]
// Rel  payload : [u32 typeLen](typeBytes)[props]
// props        : [u32 count][ (u32 keyLen)(keyBytes)(encoded value) x count ]   (keys sorted for determinism)

func appendU32(b []byte, v uint32) []byte {
	var t [4]byte
	binary.LittleEndian.PutUint32(t[:], v)
	return append(b, t[:]...)
}
func readU32(b []byte) (uint32, int) {
	if len(b) < 4 {
		return 0, 0
	}
	return binary.LittleEndian.Uint32(b[:4]), 4
}

func appendStringS(b []byte, s string) []byte {
	b = appendU32(b, uint32(len(s)))
	return append(b, s...)
}
func readStringS(b []byte) (string, int, error) {
	n, c := readU32(b)
	if c == 0 || len(b) < c+int(n) {
		return "", 0, fmt.Errorf("diskstorage: short string in payload")
	}
	return string(b[c : c+int(n)]), c + int(n), nil
}

// encNodePayload serializes a node's labels and properties into the overflow blob format.
func encNodePayload(labels []string, props graph.Properties) ([]byte, error) {
	b := appendU32(nil, uint32(len(labels)))
	for _, l := range labels {
		b = appendStringS(b, l)
	}
	var err error
	b, err = appendProps(b, props)
	if err != nil {
		return nil, err
	}
	return b, nil
}

// encRelPayload serializes a relationship's type and properties into the overflow blob format.
func encRelPayload(typ string, props graph.Properties) ([]byte, error) {
	b := appendStringS(nil, typ)
	var err error
	b, err = appendProps(b, props)
	if err != nil {
		return nil, err
	}
	return b, nil
}

// appendProps encodes a property map deterministically (keys sorted). Values round-trip through the graph value codec so
// Temporal and list values are preserved exactly.
func appendProps(b []byte, p graph.Properties) ([]byte, error) {
	if len(p) == 0 {
		return appendU32(b, 0), nil
	}
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sortStrings(keys)
	b = appendU32(b, uint32(len(keys)))
	for _, k := range keys {
		b = appendStringS(b, k)
		if err := graph.ValidateValue(p[k]); err != nil {
			return nil, fmt.Errorf("diskstorage: invalid property %q: %w", k, err)
		}
		b = graph.AppendValue(b, p[k])
	}
	return b, nil
}

// readProps decodes a property map previously written by appendProps.
func readProps(b []byte) (graph.Properties, int, error) {
	count, c := readU32(b)
	if c == 0 {
		return graph.Properties{}, 0, fmt.Errorf("diskstorage: short prop count")
	}
	out := make(graph.Properties, count)
	pos := c
	for i := uint32(0); i < count; i++ {
		key, kc, err := readStringS(b[pos:])
		if err != nil {
			return nil, 0, err
		}
		pos += kc
		v, vc, err := graph.DecodeValue(b[pos:])
		if err != nil {
			return nil, 0, fmt.Errorf("diskstorage: decode prop %q: %w", key, err)
		}
		out[key] = v
		pos += vc
	}
	return out, pos, nil
}

// decNodePayload splits a node payload back into labels and properties.
func (e *DiskStorageEngine) decNodePayload(blob []byte) ([]string, graph.Properties, error) {
	numLabels, c := readU32(blob)
	if c == 0 {
		return nil, nil, fmt.Errorf("diskstorage: short node payload")
	}
	labels := make([]string, 0, numLabels)
	pos := c
	for i := uint32(0); i < numLabels; i++ {
		l, lc, err := readStringS(blob[pos:])
		if err != nil {
			return nil, nil, err
		}
		labels = append(labels, l)
		pos += lc
	}
	props, _, err := readProps(blob[pos:])
	if err != nil {
		return nil, nil, err
	}
	return labels, props, nil
}

// decRelPayload splits a relationship payload back into its type and properties.
func (e *DiskStorageEngine) decRelPayload(blob []byte) (string, graph.Properties, error) {
	typ, c, err := readStringS(blob)
	if err != nil {
		return "", nil, err
	}
	props, _, err := readProps(blob[c:])
	if err != nil {
		return "", nil, err
	}
	return typ, props, nil
}

// allocPayload writes an overflow blob and returns its offset/length, advancing the persisted allocation cursor. The old
// blob (if any) is simply abandoned; the file grows monotonically with churn but that is disk space, not RAM.
func (e *DiskStorageEngine) allocPayload(blob []byte) (off, length uint64, err error) {
	off = e.m.propsNext
	if int(off)+len(blob) > 0 && len(blob) > 0 {
		if werr := e.propsPM.WriteBytes(int(off), blob); werr != nil {
			return 0, 0, fmt.Errorf("diskstorage: write overflow: %w", werr)
		}
	}
	e.m.propsNext = off + uint64(len(blob)) // advance cursor; persisted on Flush via meta.bin
	return off, uint64(len(blob)), nil
}

func sortStrings(s []string) {
	n := len(s)
	for i := 1; i < n; i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// nodePayloadAt fetches a node's overflow blob from props.bin and decodes it into labels + properties.
func (e *DiskStorageEngine) nodePayloadAt(off, length uint64) ([]string, graph.Properties, error) {
	if length == 0 {
		return nil, graph.Properties{}, nil
	}
	blob, err := e.propsPM.ReadBytes(int(off), int(length))
	if err != nil {
		return nil, nil, err
	}
	return e.decNodePayload(blob)
}

// relPayloadAt fetches a relationship's overflow blob from props.bin and decodes it into type + properties.
func (e *DiskStorageEngine) relPayloadAt(off, length uint64) (string, graph.Properties, error) {
	if length == 0 {
		return "", graph.Properties{}, nil
	}
	blob, err := e.propsPM.ReadBytes(int(off), int(length))
	if err != nil {
		return "", nil, err
	}
	return e.decRelPayload(blob)
}

// putU64s encodes the first n uint64 fields of rec into dst (little-endian), guarding against a short destination.
func putU64s(dst []byte, rec [9]uint64, n int) {
	for i := 0; i < n && i*8+8 <= len(dst); i++ {
		binary.LittleEndian.PutUint64(dst[i*8:i*8+8], rec[i])
	}
}
