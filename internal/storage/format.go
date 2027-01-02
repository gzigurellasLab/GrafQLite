// Package storage implements the single-file .db on-disk format and the
// transaction manager that coordinates reads/writes and commits them
// durably.
//
// File layout (all integers big-endian):
//
//	Offset  Size  Field
//	0       8     magic "GRAPHDB1"
//	8       4     format version (1)
//	12      8     next node ID counter
//	20      8     next relationship ID counter
//	28      8     node record count
//	36      8     relationship record count
//	44      -     node records
//	-       -     relationship records
//	-       8     CRC-64 (ECMA) over all preceding bytes
//
// Node record:
//
//	id uint64; labelCount uint32; labels (len uint16 + bytes) × labelCount;
//	propCount uint32; props (keyLen uint16 + key + value) × propCount
//
// Relationship record:
//
//	id uint64; typeLen uint16 + type; start uint64; end uint64;
//	propCount uint32; props as above
//
// Property values are encoded per internal/graph.AppendValue.
package storage

import (
	"encoding/binary"
	"fmt"
	"hash/crc64"
	"math"
	"sort"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

const (
	magic   = "GRAPHDB1"
	version = uint32(2) // v2 appends a vector-entity section after the relationship records; v1 files carry none

	headerSizeV1 = 44 // magic(8) + version(4) + nextNode(8) + nextRel(8) + nodeCnt(8) + relCnt(8)
	headerSize   = 52 // headerSizeV1 + vecCnt(8); the v2 layout written by Marshal today
	crcSize      = 8
)

var crcTable = crc64.MakeTable(crc64.ECMA)

// Marshal serializes g into the .db binary layout (excluding the trailing
func Marshal(g *graph.Graph) []byte {
	vecs := allVectorIDsSorted(g)
	buf := make([]byte, 0, headerSize+1024)
	buf = append(buf, magic...)
	var tmp [8]byte
	binary.BigEndian.PutUint32(tmp[:4], version)
	buf = append(buf, tmp[:4]...)
	binary.BigEndian.PutUint64(tmp[:], g.NextNodeID())
	buf = append(buf, tmp[:]...)
	binary.BigEndian.PutUint64(tmp[:], g.NextRelID())
	buf = append(buf, tmp[:]...)
	binary.BigEndian.PutUint64(tmp[:], uint64(g.NodeCount()))
	buf = append(buf, tmp[:]...)
	binary.BigEndian.PutUint64(tmp[:], uint64(g.RelCount()))
	buf = append(buf, tmp[:]...)
	binary.BigEndian.PutUint64(tmp[:], uint64(len(vecs))) // vecCnt (v2 header)
	buf = append(buf, tmp[:]...)

	nodes := g.Nodes()
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	for _, n := range nodes {
		buf = appendNode(buf, n)
	}
	rels := g.Rels()
	sort.Slice(rels, func(i, j int) bool { return rels[i].ID < rels[j].ID })
	for _, r := range rels {
		buf = appendRel(buf, r)
	}
	for _, id := range vecs { // deterministic: sorted node-ID order
		if v, ok := g.GetVector(id); ok {
			buf = appendVectorRecord(buf, id, v)
		}
	}
	return buf
}

// MarshalBytes returns the complete .db payload including the trailing
// CRC-64 checksum.
func MarshalBytes(g *graph.Graph) []byte {
	buf := Marshal(g)
	var tmp [8]byte
	binary.BigEndian.PutUint64(tmp[:], crc64.Checksum(buf, crcTable))
	buf = append(buf, tmp[:]...)
	return buf
}

// maxFieldLen is the largest byte length a node label, relationship type, or property key may have to be representable by
// this on-disk format's uint16 length prefixes; longer values would silently truncate and corrupt the file.
const maxFieldLen = math.MaxUint16

// ValidateSnapshot reports an error if any node label, relationship type, or property key in g exceeds the on-disk uint16
// limit. It is a backstop at persistence time so an oversized field can never silently truncate into a corrupt .db file;
// the graph layer normally rejects such values up front. The first offending field encountered is reported.
func ValidateSnapshot(g *graph.Graph) error {
	for _, n := range g.Nodes() {
		for _, l := range n.Labels {
			if len(l) > maxFieldLen {
				return fmt.Errorf("storage: node %d label too long (%d bytes); maximum is %d", n.ID, len(l), maxFieldLen)
			}
		}
		for k := range n.Props {
			if len(k) > maxFieldLen {
				return fmt.Errorf("storage: node %d property key too long (%d bytes); maximum is %d", n.ID, len(k), maxFieldLen)
			}
		}
	}
	for _, r := range g.Rels() {
		if len(r.Type) > maxFieldLen {
			return fmt.Errorf("storage: rel %d type too long (%d bytes); maximum is %d", r.ID, len(r.Type), maxFieldLen)
		}
		for k := range r.Props {
			if len(k) > maxFieldLen {
				return fmt.Errorf("storage: rel %d property key too long (%d bytes); maximum is %d", r.ID, len(k), maxFieldLen)
			}
		}
	}
	return nil
}

// Unmarshal decodes a .db payload (with or without trailing checksum) into
// a fresh graph. It validates structure and, when the checksum is present,
// verifies integrity.
func Unmarshal(buf []byte) (*graph.Graph, error) {
	// Strip trailing checksum if present (length is a multiple of nothing in
	// particular, so detect by magic: we require at least headerSize bytes).
	if len(buf) < headerSizeV1 {
		return nil, fmt.Errorf("storage: file too small (%d bytes)", len(buf))
	}
	hasCRC := len(buf) >= headerSizeV1+crcSize
	payloadEnd := len(buf)
	var wantCRC uint64
	if hasCRC {
		payloadEnd = len(buf) - crcSize
		got := crc64.Checksum(buf[:payloadEnd], crcTable)
		wantCRC = binary.BigEndian.Uint64(buf[payloadEnd:])
		if got != wantCRC {
			return nil, fmt.Errorf("storage: checksum mismatch (file corrupt or truncated)")
		}
	}

	if string(buf[:8]) != magic {
		return nil, fmt.Errorf("storage: bad magic %q (not a graphdb file)", buf[:8])
	}
	ver := binary.BigEndian.Uint32(buf[8:12])
	if ver != 1 && ver != version {
		return nil, fmt.Errorf("storage: unsupported format version %d", ver)
	}
	nodeCnt := binary.BigEndian.Uint64(buf[28:36])
	relCnt := binary.BigEndian.Uint64(buf[36:44])

	loader, known := graph.NewLoader(), names{}
	pos := headerSizeV1 // v1 layout; advanced to the v2 record offset below when a vector section is present
	var vecCnt uint64
	if ver == version {
		vecCnt = binary.BigEndian.Uint64(buf[44:52])
		pos = headerSize
	}

	// The loader raises the next-ID counters past any ID, so that they are
	// consistent with the data even if a stored counter was stale.
	for i := uint64(0); i < nodeCnt; i++ {
		id, labels, props, n, err := decodeNode(buf[pos:payloadEnd], known)
		if err != nil {
			return nil, fmt.Errorf("storage: node record %d: %w", i, err)
		}
		pos += n
		if err := loader.AddNode(id, labels, props); err != nil {
			return nil, fmt.Errorf("storage: node record %d: %w", i, err)
		}
	}
	for i := uint64(0); i < relCnt; i++ {
		id, typ, start, end, props, n, err := decodeRel(buf[pos:payloadEnd], known)
		if err != nil {
			return nil, fmt.Errorf("storage: relationship record %d: %w", i, err)
		}
		pos += n
		if err := loader.AddRel(id, typ, start, end, props); err != nil {
			return nil, fmt.Errorf("storage: relationship record %d: %w", i, err)
		}
	}
	g := loader.Graph()
	if ver == version { // v2: decode the vector-entity section appended after the relationship records
		for i := uint64(0); i < vecCnt; i++ {
			id, vec, n, err := decodeVector(buf[pos:payloadEnd])
			if err != nil {
				return nil, fmt.Errorf("storage: vector record %d: %w", i, err)
			}
			pos += n
			if err := g.SetVector(id, vec); err != nil {
				return nil, fmt.Errorf("storage: vector record %d: %w", i, err)
			}
		}
	}
	if pos != payloadEnd {
		return nil, fmt.Errorf("storage: %d trailing bytes after records", payloadEnd-pos)
	}
	return g, nil
}

func appendNode(buf []byte, n *graph.Node) []byte {
	var tmp [8]byte
	binary.BigEndian.PutUint64(tmp[:], n.ID)
	buf = append(buf, tmp[:]...)
	binary.BigEndian.PutUint32(tmp[:4], uint32(len(n.Labels)))
	buf = append(buf, tmp[:4]...)
	for _, l := range n.Labels {
		binary.BigEndian.PutUint16(tmp[:2], uint16(len(l)))
		buf = append(buf, tmp[:2]...)
		buf = append(buf, l...)
	}
	binary.BigEndian.PutUint32(tmp[:4], uint32(len(n.Props)))
	buf = append(buf, tmp[:4]...)
	for _, k := range sortedPropertyKeys(n.Props) {
		v := n.Props[k]
		binary.BigEndian.PutUint16(tmp[:2], uint16(len(k)))
		buf = append(buf, tmp[:2]...)
		buf = append(buf, k...)
		buf = graph.AppendValue(buf, v)
	}
	return buf
}

func appendRel(buf []byte, r *graph.Relationship) []byte {
	var tmp [8]byte
	binary.BigEndian.PutUint64(tmp[:], r.ID)
	buf = append(buf, tmp[:]...)
	binary.BigEndian.PutUint16(tmp[:2], uint16(len(r.Type)))
	buf = append(buf, tmp[:2]...)
	buf = append(buf, r.Type...)
	binary.BigEndian.PutUint64(tmp[:], r.Start)
	buf = append(buf, tmp[:]...)
	binary.BigEndian.PutUint64(tmp[:], r.End)
	buf = append(buf, tmp[:]...)
	binary.BigEndian.PutUint32(tmp[:4], uint32(len(r.Props)))
	buf = append(buf, tmp[:4]...)
	for _, k := range sortedPropertyKeys(r.Props) {
		v := r.Props[k]
		binary.BigEndian.PutUint16(tmp[:2], uint16(len(k)))
		buf = append(buf, tmp[:2]...)
		buf = append(buf, k...)
		buf = graph.AppendValue(buf, v)
	}
	return buf
}

func sortedPropertyKeys(props graph.Properties) []string {
	keys := make([]string, 0, len(props))
	for key := range props {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// names keeps one text for each label, type and property key, which many
// elements have.
type names map[string]string

func (n names) of(text []byte) string {
	name, known := n[string(text)]
	if !known {
		name = string(text)
		n[name] = name
	}
	return name
}

func decodeNode(buf []byte, known names) (id uint64, labels []string, props graph.Properties, n int, err error) {
	if len(buf) < 12 {
		return 0, nil, nil, 0, fmt.Errorf("truncated header")
	}
	id = binary.BigEndian.Uint64(buf[:8])
	labelCnt := binary.BigEndian.Uint32(buf[8:12])
	pos := 12
	labels = make([]string, 0, labelCnt)
	for i := uint32(0); i < labelCnt; i++ {
		if len(buf) < pos+2 {
			return 0, nil, nil, 0, fmt.Errorf("truncated label length")
		}
		ln := int(binary.BigEndian.Uint16(buf[pos : pos+2]))
		pos += 2
		if len(buf) < pos+ln {
			return 0, nil, nil, 0, fmt.Errorf("truncated label")
		}
		labels = append(labels, known.of(buf[pos:pos+ln]))
		pos += ln
	}
	props, pos, err = decodeProps(buf, pos, known)
	if err != nil {
		return 0, nil, nil, 0, err
	}
	return id, labels, props, pos, nil
}

func decodeRel(buf []byte, known names) (id uint64, typ string, start, end uint64, props graph.Properties, n int, err error) {
	if len(buf) < 20 {
		return 0, "", 0, 0, nil, 0, fmt.Errorf("truncated header")
	}
	id = binary.BigEndian.Uint64(buf[:8])
	tn := int(binary.BigEndian.Uint16(buf[8:10]))
	pos := 10
	if len(buf) < pos+tn {
		return 0, "", 0, 0, nil, 0, fmt.Errorf("truncated type")
	}
	typ = known.of(buf[pos : pos+tn])
	pos += tn
	if len(buf) < pos+16 {
		return 0, "", 0, 0, nil, 0, fmt.Errorf("truncated endpoints")
	}
	start = binary.BigEndian.Uint64(buf[pos : pos+8])
	end = binary.BigEndian.Uint64(buf[pos+8 : pos+16])
	pos += 16
	props, pos, err = decodeProps(buf, pos, known)
	if err != nil {
		return 0, "", 0, 0, nil, 0, err
	}
	return id, typ, start, end, props, pos, nil
}

func decodeProps(buf []byte, pos int, known names) (graph.Properties, int, error) {
	if len(buf) < pos+4 {
		return nil, 0, fmt.Errorf("truncated property count")
	}
	cnt := binary.BigEndian.Uint32(buf[pos : pos+4])
	pos += 4
	props := make(graph.Properties, cnt)
	for i := uint32(0); i < cnt; i++ {
		if len(buf) < pos+2 {
			return nil, 0, fmt.Errorf("truncated key length")
		}
		kn := int(binary.BigEndian.Uint16(buf[pos : pos+2]))
		pos += 2
		if len(buf) < pos+kn {
			return nil, 0, fmt.Errorf("truncated key")
		}
		key := known.of(buf[pos : pos+kn])
		pos += kn
		v, used, err := graph.DecodeValue(buf[pos:])
		if err != nil {
			return nil, 0, fmt.Errorf("property %q: %w", key, err)
		}
		pos += used
		props[key] = v
	}
	return props, pos, nil
}

// allVectorIDsSorted returns the IDs of every stored vector in ascending order for deterministic serialization.
func allVectorIDsSorted(g *graph.Graph) []uint64 {
	vecs := g.AllVectors()
	ids := make([]uint64, 0, len(vecs))
	for id := range vecs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// appendVectorRecord serializes one vector entity: id(8) + dim(4) + dim float32s (big-endian).
func appendVectorRecord(buf []byte, id uint64, v []float32) []byte {
	var tmp [8]byte
	binary.BigEndian.PutUint64(tmp[:], id)
	buf = append(buf, tmp[:]...)
	binary.BigEndian.PutUint32(tmp[:4], uint32(len(v)))
	buf = append(buf, tmp[:4]...)
	for _, f := range v {
		binary.BigEndian.PutUint32(tmp[:4], math.Float32bits(f))
		buf = append(buf, tmp[:4]...)
	}
	return buf
}

// decodeVector reads one vector-entity record and returns the bytes consumed.
func decodeVector(buf []byte) (uint64, []float32, int, error) {
	if len(buf) < 12 {
		return 0, nil, 0, fmt.Errorf("truncated vector record")
	}
	id := binary.BigEndian.Uint64(buf[0:8])
	dim := binary.BigEndian.Uint32(buf[8:12])
	n := 12 + int(dim)*4
	if len(buf) < n {
		return 0, nil, 0, fmt.Errorf("truncated vector payload")
	}
	vec := make([]float32, dim)
	for i := uint32(0); i < dim; i++ {
		vec[i] = math.Float32frombits(binary.BigEndian.Uint32(buf[12+int(i)*4 : 16+int(i)*4]))
	}
	return id, vec, n, nil
}
