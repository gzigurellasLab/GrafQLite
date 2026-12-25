package storage

import (
	"encoding/binary"
	"fmt"
	"math"
	"sort"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// A Mutation is one atomic graph change, small enough to be the unit of a write-ahead log record.
// Batching mutations into a single WAL frame and applying them in order reproduces the effect of a
// committed transaction on replay, which is what gives us crash-consistent durability without
// re-marshaling the whole graph after every write.

type mutOp byte

const (
	opCreateNode mutOp = iota
	opDeleteNode
	opSetProp
	opRemoveProp
	opAddLabel
	opRemoveLabel
	opCreateRel
	opDeleteRel
	// Vector operations: first-class vector entities keyed by node ID. They ride the same WAL frame as
	// graph mutations so a commit is atomic across both (shared transaction manager). The payload floats
	// live in VecData; ID names the owning entity.
	opSetVector
	opDeleteVector
)

type entityKind byte

const (
	entityNode entityKind = iota
	entityRel
)

// Mutation describes a single graph change. Only the fields relevant to Op are meaningful.
type Mutation struct {
	Op       mutOp
	Entity   entityKind // for prop/label/delete ops: which side of the property map or which entity kind
	ID       uint64     // target node or relationship id
	Labels   []string   // opCreateNode
	Type     string     // opCreateRel
	Start    uint64     // opCreateRel
	End      uint64     // opCreateRel
	Key      string     // prop/label key
	Value    any        // opSetProp (encoded with the graph value codec)
	Additive bool       // opSetProp: apply Delta to the latest numeric value when rebasing
	Delta    any        // opSetProp additive amount (not persisted; WAL stores the final value)
	Props    map[string]any
	VecData  []float32 // opSetVector: the vector payload for the entity named by ID (a node id)
}

// MarshalMutations serializes a batch of mutations into the byte form stored in a WAL frame.
func MarshalMutations(ms []Mutation) []byte {
	buf := make([]byte, 0, 64*len(ms))
	var tmp [8]byte
	binary.BigEndian.PutUint32(tmp[:4], uint32(len(ms)))
	buf = append(buf, tmp[:4]...)
	for i := range ms {
		buf = appendMutation(buf, &ms[i])
	}
	return buf
}

func appendU64(buf []byte, v uint64) []byte {
	var t [8]byte
	binary.BigEndian.PutUint64(t[:], v)
	return append(buf, t[:]...)
}

func appendString(buf []byte, s string) []byte {
	var t [4]byte
	binary.BigEndian.PutUint32(t[:4], uint32(len(s)))
	buf = append(buf, t[:4]...)
	return append(buf, s...)
}

// appendStringSlice writes a length-prefixed slice of strings.
func appendStringSlice(buf []byte, ss []string) []byte {
	var t [4]byte
	binary.BigEndian.PutUint32(t[:4], uint32(len(ss)))
	buf = append(buf, t[:4]...)
	for _, s := range ss {
		buf = appendString(buf, s)
	}
	return buf
}

func appendProps(buf []byte, props map[string]any) []byte {
	var t [4]byte
	binary.BigEndian.PutUint32(t[:4], uint32(len(props)))
	buf = append(buf, t[:4]...)
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := props[k]
		buf = appendString(buf, k)
		buf = graph.AppendValue(buf, v)
	}
	return buf
}

func appendMutation(buf []byte, m *Mutation) []byte {
	buf = append(buf, byte(m.Op))
	switch m.Op {
	case opCreateNode:
		buf = appendU64(buf, m.ID)
		buf = appendStringSlice(buf, m.Labels)
		buf = appendProps(buf, m.Props)
	case opCreateRel:
		buf = appendU64(buf, m.ID)
		buf = appendString(buf, m.Type)
		buf = appendU64(buf, m.Start)
		buf = appendU64(buf, m.End)
		buf = appendProps(buf, m.Props)
	case opSetProp:
		buf = append(buf, byte(m.Entity))
		buf = appendU64(buf, m.ID)
		buf = appendString(buf, m.Key)
		buf = graph.AppendValue(buf, m.Value)
	case opRemoveProp, opAddLabel, opRemoveLabel:
		buf = append(buf, byte(m.Entity))
		buf = appendU64(buf, m.ID)
		buf = appendString(buf, m.Key)
	case opDeleteNode, opDeleteRel, opDeleteVector:
		buf = appendU64(buf, m.ID)
	case opSetVector:
		buf = appendU64(buf, m.ID)
		var tmp [4]byte
		binary.BigEndian.PutUint32(tmp[:], uint32(len(m.VecData)))
		buf = append(buf, tmp[:]...)
		for i := range m.VecData {
			binary.BigEndian.PutUint32(tmp[:], math.Float32bits(m.VecData[i]))
			buf = append(buf, tmp[:]...)
		}

	default:
		panic("storage: unknown mutation op") //nolint:govet // unreachable for valid ops
	}
	return buf
}

// UnmarshalMutations decodes a WAL frame payload back into its mutation batch. It returns an error
// (rather than panicking) on any truncation or bad length so recovery can stop cleanly at a corrupt
// record.
func UnmarshalMutations(buf []byte) ([]Mutation, error) {
	r := &mutReader{buf: buf}
	count, err := r.u32()
	if err != nil {
		return nil, err
	}
	ms := make([]Mutation, 0, count)
	for i := uint32(0); i < count; i++ {
		m, err := readMutation(r)
		if err != nil {
			return nil, err
		}
		ms = append(ms, m)
	}
	return ms, nil
}

type mutReader struct {
	buf []byte
	pos int
}

func (r *mutReader) need(n int) error {
	if r.pos+n > len(r.buf) {
		return fmt.Errorf("storage: truncated mutation record")
	}
	return nil
}

func (r *mutReader) u8() (byte, error) {
	if err := r.need(1); err != nil {
		return 0, err
	}
	b := r.buf[r.pos]
	r.pos++
	return b, nil
}

func (r *mutReader) u32() (uint32, error) {
	if err := r.need(4); err != nil {
		return 0, err
	}
	v := binary.BigEndian.Uint32(r.buf[r.pos : r.pos+4])
	r.pos += 4
	return v, nil
}

func (r *mutReader) u64() (uint64, error) {
	if err := r.need(8); err != nil {
		return 0, err
	}
	v := binary.BigEndian.Uint64(r.buf[r.pos : r.pos+8])
	r.pos += 8
	return v, nil
}

func (r *mutReader) str() (string, error) {
	n, err := r.u32()
	if err != nil {
		return "", err
	}
	if err := r.need(int(n)); err != nil {
		return "", err
	}
	s := string(r.buf[r.pos : r.pos+int(n)])
	r.pos += int(n)
	return s, nil
}

func (r *mutReader) strSlice() ([]string, error) {
	n, err := r.u32()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, n)
	for i := uint32(0); i < n; i++ {
		s, err := r.str()
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

func (r *mutReader) props() (map[string]any, error) {
	n, err := r.u32()
	if err != nil {
		return nil, err
	}
	m := make(map[string]any, n)
	for i := uint32(0); i < n; i++ {
		k, err := r.str()
		if err != nil {
			return nil, err
		}
		v, used, err := graph.DecodeValue(r.buf[r.pos:])
		if err != nil {
			return nil, fmt.Errorf("storage: decoding property %q: %w", k, err)
		}
		r.pos += used
		m[k] = v
	}
	return m, nil
}

func readMutation(r *mutReader) (Mutation, error) {
	opByte, err := r.u8()
	if err != nil {
		return Mutation{}, err
	}
	var m Mutation
	m.Op = mutOp(opByte)
	switch m.Op {
	case opCreateNode:
		if m.ID, err = r.u64(); err != nil {
			return m, err
		}
		if m.Labels, err = r.strSlice(); err != nil {
			return m, err
		}
		m.Props, err = r.props()
	case opCreateRel:
		if m.ID, err = r.u64(); err != nil {
			return m, err
		}
		if m.Type, err = r.str(); err != nil {
			return m, err
		}
		if m.Start, err = r.u64(); err != nil {
			return m, err
		}
		if m.End, err = r.u64(); err != nil {
			return m, err
		}
		m.Props, err = r.props()
	case opSetProp:
		var ek byte
		if ek, err = r.u8(); err != nil {
			return m, err
		}
		m.Entity = entityKind(ek)
		if m.ID, err = r.u64(); err != nil {
			return m, err
		}
		if m.Key, err = r.str(); err != nil {
			return m, err
		}
		var v any
		v, used, derr := graph.DecodeValue(r.buf[r.pos:])
		if derr != nil {
			return m, derr
		}
		r.pos += used
		m.Value = v
	case opRemoveProp, opAddLabel, opRemoveLabel:
		var ek byte
		if ek, err = r.u8(); err != nil {
			return m, err
		}
		m.Entity = entityKind(ek)
		if m.ID, err = r.u64(); err != nil {
			return m, err
		}
		m.Key, err = r.str()
	case opDeleteNode, opDeleteRel, opDeleteVector:
		m.ID, err = r.u64()
	case opSetVector:
		if m.ID, err = r.u64(); err != nil {
			return m, err
		}
		dim, dErr := r.u32()
		if dErr != nil {
			return m, dErr
		}
		m.VecData = make([]float32, dim)
		for i := uint32(0); i < dim; i++ {
			bits, bErr := r.u32()
			if bErr != nil {
				return m, bErr
			}
			m.VecData[i] = math.Float32frombits(bits)
		}

	default:
		return m, fmt.Errorf("storage: unknown mutation op %d", opByte)
	}
	return m, err
}

// ApplyMutation applies a single mutation to g. It uses explicit-id adoption for creates so that
// replaying a log in order reconstructs the exact graph state (ids and all).
func ApplyMutation(g *graph.Graph, m Mutation) error {
	switch m.Op {
	case opCreateNode:
		return g.AdoptNode(m.ID, m.Labels, m.Props)
	case opCreateRel:
		return g.AdoptRel(m.ID, m.Type, m.Start, m.End, m.Props)
	case opSetProp:
		value := m.Value
		if m.Additive {
			var current any
			if m.Entity == entityNode {
				if n := g.Node(m.ID); n != nil {
					current = n.Props[m.Key]
				}
			} else if r := g.Rel(m.ID); r != nil {
				current = r.Props[m.Key]
			}
			var err error
			value, err = addNumeric(current, m.Delta)
			if err != nil {
				return err
			}
		}
		if m.Entity == entityNode {
			return g.SetNodeProp(m.ID, m.Key, value)
		}
		return g.SetRelProp(m.ID, m.Key, value)
	case opRemoveProp:
		if m.Entity == entityNode {
			g.RemoveNodeProp(m.ID, m.Key)
			return nil
		}
		g.RemoveRelProp(m.ID, m.Key)
		return nil
	case opAddLabel:
		g.AddNodeLabel(m.ID, m.Key)
		return nil
	case opRemoveLabel:
		g.RemoveNodeLabel(m.ID, m.Key)
		return nil
	case opDeleteNode:
		return g.DeleteNode(m.ID, true) // detach: also remove incident relationships
	case opDeleteRel:
		g.DeleteRel(m.ID)
		return nil
	case opSetVector:
		return g.SetVector(m.ID, m.VecData)
	case opDeleteVector:
		g.DeleteVector(m.ID)
		return nil
	default:
		return fmt.Errorf("storage: cannot apply unknown mutation op %d", m.Op)
	}
}

func addNumeric(a, b any) (any, error) {
	switch x := a.(type) {
	case int64:
		switch y := b.(type) {
		case int64:
			return x + y, nil
		case int:
			return x + int64(y), nil
		case float64:
			return float64(x) + y, nil
		}
	case int:
		switch y := b.(type) {
		case int64:
			return int64(x) + y, nil
		case int:
			return x + y, nil
		case float64:
			return float64(x) + y, nil
		}
	case float64:
		switch y := b.(type) {
		case int64:
			return x + float64(y), nil
		case int:
			return x + float64(y), nil
		case float64:
			return x + y, nil
		}
	}
	return nil, fmt.Errorf("storage: additive property update requires numeric value")
}

// ApplyMutations applies a batch in order, stopping at the first error.
func ApplyMutations(g *graph.Graph, ms []Mutation) error {
	for i := range ms {
		if err := ApplyMutation(g, ms[i]); err != nil {
			return fmt.Errorf("storage: applying mutation %d: %w", i, err)
		}
	}
	return nil
}

// ApplyMutationsRebased applies a transaction's graph delta to a newer graph
// image. Newly created entity IDs are remapped when another transaction has
// already allocated them, including relationship endpoints and references in
// the same mutation batch.
func ApplyMutationsRebased(g *graph.Graph, ms []Mutation) error {
	return ApplyMutations(g, rebaseCreatedIDs(g, ms))
}
