package boltserver

import (
	"bufio"
	bolt "github.com/gzigurella/GrafQLite/internal/bolt"
)

func (s *Server) stream(cs *connState, w *bufio.Writer, n int) {
	p := cs.pend
	if p == nil || p.done {
		s.sendSuccessMap(w, map[string]any{}) // nothing left: complete the pull with an empty terminal success
		return
	}
	count := len(p.rows) - p.off
	if n >= 0 && n < count {
		count = n
	}
	for i := 0; i < count; i++ {
		s.sendRecord(w, p.rows[p.off+i], p.major)
	}
	p.off += count
	if p.off >= len(p.rows) {
		p.done = true
		s.sendSuccessMap(w, map[string]any{}) // terminal success: end of result stream
	}
}

// negotiate picks the highest mutually-supported Bolt version from the client's offered slots. Each slot is 4 bytes
// [0x00, back, minor, major]; a non-zero "back" means the client also accepts every minor from (minor-back) up to minor.
func (s *Server) negotiate(offered []byte) boltVersion {
	accepted := map[boltVersion]bool{}
	for i := 0; i+3 < len(offered); i += 4 {
		back, minor, major := offered[i+1], offered[i+2], offered[i+3]
		if major == 0 || int(minor) < int(back) {
			continue // malformed / reserved slot
		}
		// Drivers commonly offer a newer minor of a supported major (for
		// example Bolt 5.8). The wire features used here are compatible with
		// the supported major baseline, so negotiate that baseline rather than
		// incorrectly falling back to Bolt 3.
		if major == 5 || major == 4 || major == 3 {
			accepted[boltVersion{major: major, minor: 0}] = true
		}
		for m := int(minor) - int(back); m <= int(minor); m++ {
			accepted[boltVersion{major: major, minor: byte(m)}] = true
		}
	}
	for _, v := range supportedVersions {
		if accepted[v] {
			return v
		}
	}
	return boltVersion{major: 3, minor: 0} // no overlap: fall back to the lowest version we support
}

func fieldAt(ps *bolt.PackStruct, i int) any {
	if ps != nil && i >= 0 && i < len(ps.Fields) {
		return ps.Fields[i]
	}
	return nil
}

// sendSuccessMap writes a SUCCESS message whose single field is the given map.
func (s *Server) sendSuccessMap(w *bufio.Writer, m map[string]any) {
	p := bolt.NewPacker()
	p.PackStructStart(msgSuccess, 1)
	s.packMap(p, m)
	s.flushMsg(w, p.Bytes())
}

// sendRecord writes a RECORD message whose single field is the row's value list.
func (s *Server) sendRecord(w *bufio.Writer, row []any, major byte) {
	p := bolt.NewPacker()
	p.PackStructStart(msgRecord, 1)
	p.PackListStart(len(row))
	for _, v := range row {
		bolt.EncodeValueForVersion(p, v, major)
	}
	s.flushMsg(w, p.Bytes())
}

// sendIgnored writes an empty IGNORE message (used to acknowledge RESET).
func (s *Server) sendIgnored(w *bufio.Writer) {
	p := bolt.NewPacker()
	p.PackStructStart(msgIgnored, 0)
	s.flushMsg(w, p.Bytes())
}

// sendFailure writes a FAILURE message carrying a human-readable message and an error code.
func (s *Server) sendFailure(w *bufio.Writer, code, message string) {
	m := map[string]any{"message": message, "code": code}
	p := bolt.NewPacker()
	p.PackStructStart(msgFailure, 1)
	s.packMap(p, m)
	s.flushMsg(w, p.Bytes())
}

// packMap packs a PackStream MAP with the given key/value pairs. Map ordering is not significant on the wire.
func (s *Server) packMap(p *bolt.Packer, m map[string]any) {
	p.PackMapStart(len(m))
	for k, v := range m {
		p.PackString(k)
		bolt.EncodeValue(p, v)
	}
}

// flushMsg writes payload as a single-message chunk sequence (payload + terminating empty chunk) and flushes so the client
// observes it immediately.
func (s *Server) flushMsg(w *bufio.Writer, payload []byte) {
	if err := bolt.WriteChunk(w, payload); err != nil {
		return
	}
	if err := bolt.WriteEmptyChunk(w); err != nil {
		return
	}
}
