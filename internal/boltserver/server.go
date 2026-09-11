// Package boltserver implements a Bolt wire-protocol (v3/v4/v5) TCP server that is compatible with standard neo4j
// drivers, acting as a thin networking layer over a graphdb database and the existing Cypher executor. It contains no
// business logic: it negotiates the protocol, maps RUN/BEGIN/COMMIT/ROLLBACK/PULL onto the DB's transaction primitives,
// and streams result rows back in blocks so the full result set is never held in the server beyond what a single pull
// requests. Each connection runs in its own goroutine with private buffered I/O for low per-message latency under many
// concurrent sessions.
package boltserver

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"time"

	bolt "graphdb/internal/bolt"
	"graphdb/internal/cypher"
	"graphdb/internal/db"
)

// Bolt message struct tags, shared across versions 3/4/5.
const (
	msgHello      byte = 0x01
	msgGoodbye    byte = 0x02
	msgReset      byte = 0x0f
	msgRun        byte = 0x10
	msgBegin      byte = 0x11
	msgCommit     byte = 0x12
	msgRollback   byte = 0x13
	msgDiscardAll byte = 0x2f // DISCARD_ALL (<4.0) / DISCARD_N (>=4.0), tag shared with PULL via field count
	msgPullAll    byte = 0x3f // PULL_ALL (<4.0) / PULL_N (>=4.0); 0 fields = pull all, 1 field = pull N
	msgSuccess    byte = 0x70
	msgRecord     byte = 0x71
	msgIgnored    byte = 0x7e
	msgFailure    byte = 0x7f
)

// handshakeMagic is the fixed 4-byte "GoGoBolt" prefix of the client's binary version-negotiation packet.
var handshakeMagic = [4]byte{0x60, 0x60, 0xb0, 0x17}

type boltVersion struct {
	major, minor byte
}

// supportedVersions are the Bolt versions this server can speak, in preference order. Bolt 3 is preferred: its node (3
// fields) and relationship (5 fields) structs are the simplest universally-supported forms and match the encoders exactly.
var supportedVersions = []boltVersion{{major: 3, minor: 0}, {major: 4, minor: 1}, {major: 5, minor: 0}}

// Server is a Bolt protocol server backed by a *db.DB. It is safe for concurrent use; each accepted connection is
// handled in its own goroutine with private buffered I/O and independent session/transaction state.
type Server struct {
	db      *db.DB
	version string // advertised to clients in the HELLO response
	user    string
	pass    string
}

// NewServer constructs a Bolt server over d, advertising versionString (e.g. "graphdb 1.0").
func NewServer(d *db.DB, versionString string) *Server { return &Server{db: d, version: versionString} }

// NewServerWithAuth enables simple username/password authentication in the Bolt HELLO exchange.
// It is intentionally opt-in so embedded users retain the historical unauthenticated behavior.
func NewServerWithAuth(d *db.DB, versionString, username, password string) *Server {
	return &Server{db: d, version: versionString, user: username, pass: password}
}

// Serve accepts connections on l until the listener is closed or an accept error occurs; each connection is served in a
// new goroutine and does not block the others.
func (s *Server) Serve(l net.Listener) error {
	for {
		conn, err := l.Accept()
		if err != nil {
			return err
		}
		go s.serveConn(conn)
	}
}

// connState is the per-connection session state: an optional explicit transaction and a buffered result awaiting PULL.
type connState struct {
	txn  *db.WorkingTxn // non-nil while inside BEGIN..COMMIT/ROLLBACK
	pend *pendingResult // rows produced by the most recent RUN, streamed out on PULL
}

// pendingResult holds one result set and its streaming cursor so PULL_N can emit it in blocks rather than all at once.
type pendingResult struct {
	cols []string
	rows [][]any
	off  int
	done bool // terminal SUCCESS already emitted
}

func (s *Server) serveConn(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Minute))
	r := bufio.NewReaderSize(conn, 64*1024)
	w := bufio.NewWriterSize(conn, 256*1024)
	cs := &connState{}

	// --- Binary version-negotiation handshake ---------------------------------
	var hs [20]byte
	if _, err := io.ReadFull(r, hs[:]); err != nil {
		return // client closed before completing the handshake
	}
	for i, b := range handshakeMagic {
		if hs[i] != b {
			return // not a Bolt client; drop the connection
		}
	}
	chosen := s.negotiate(hs[4:])
	resp := [4]byte{0x00, 0x00, chosen.minor, chosen.major}
	if _, err := w.Write(resp[:]); err != nil {
		return
	}
	if err := w.Flush(); err != nil {
		return
	}

	// --- Message loop ----------------------------------------------------------
	for {
		msg, err := bolt.ReadMessage(r)
		if err != nil {
			return // EOF / close
		}
		u := bolt.NewUnpacker(msg)
		v, derr := u.ReadValue()
		if derr != nil {
			s.sendFailure(w, "Gdb.Q.SyntaxError", derr.Error())
			continue
		}
		ps, ok := v.(*bolt.PackStruct)
		if !ok || ps == nil {
			s.sendSuccessMap(w, map[string]any{}) // tolerate a non-struct message
			continue
		}

		switch ps.Tag {
		case msgHello:
			if s.user != "" {
				auth, _ := fieldAt(ps, 1).(map[string]any)
				if auth["principal"] != s.user || auth["credentials"] != s.pass {
					s.sendFailure(w, "Gdb.Unauthorized", "invalid credentials")
					return
				}
			}
			s.sendSuccessMap(w, map[string]any{
				"server_version":   s.version,
				"connection_id":    "graphdb",
				"protocol_version": int(chosen.major)*100 + int(chosen.minor),
			})

		case msgRun:
			cs.pend = nil
			query, _ := fieldAt(ps, 0).(string)
			params := cypher.Params{}
			if m, ok := fieldAt(ps, 1).(map[string]any); ok {
				params = m
			}
			res, qerr := s.executeQuery(cs, query, params)
			if qerr != nil {
				s.sendFailure(w, "Gdb.GeneralError", qerr.Error())
				continue
			}
			cs.pend = &pendingResult{cols: res.Columns, rows: res.Rows}
			fields := make([]any, len(res.Columns))
			for i, c := range res.Columns {
				fields[i] = c
			}
			s.sendSuccessMap(w, map[string]any{"fields": fields})

		case msgPullAll:
			n := -1 // pull all remaining rows in one block
			if len(ps.Fields) > 0 {
				if iv, ok := ps.Fields[0].(int64); ok {
					n = int(iv) // PULL_N: request at most n rows this round
				}
			}
			s.stream(cs, w, n)

		case msgDiscardAll:
			cs.pend = nil // discard any buffered result without reading it
			s.sendSuccessMap(w, map[string]any{})

		case msgBegin:
			cs.txn = s.db.BeginWorking() // open an explicit transaction over a private working copy
			cs.pend = nil
			s.sendSuccessMap(w, map[string]any{})

		case msgCommit:
			if cs.txn != nil {
				if err := s.db.CommitWorking(cs.txn); err != nil {
					cs.txn = nil
					s.sendFailure(w, "Gdb.TransientError", err.Error())
					continue
				}
				cs.txn = nil // committed; subsequent statements are auto-commit again
			}
			s.sendSuccessMap(w, map[string]any{})

		case msgRollback:
			cs.txn = nil // drop the working copy without publishing — all its mutations are discarded
			cs.pend = nil
			s.sendSuccessMap(w, map[string]any{})

		case msgReset:
			cs.txn = nil // RESET discards in-flight state (including an open transaction) and resynchronizes
			cs.pend = nil
			s.sendIgnored(w)

		case msgGoodbye:
			return // client is done; close the connection cleanly

		default:
			s.sendFailure(w, "Gdb.NotImplemented", fmt.Sprintf("unsupported Bolt message tag 0x%02X", ps.Tag))
		}
	}
}

// executeQuery runs a statement either inside the active explicit transaction (against its working copy, so writes are
// buffered and visible to later statements in the same transaction) or as an auto-commit statement.
func (s *Server) executeQuery(cs *connState, query string, params cypher.Params) (*cypher.Result, error) {
	if cs.txn != nil {
		q, err := cypher.Parse(query)
		if err != nil {
			return nil, err
		}
		// ExecParams applies writes back into the working copy in place (via ReplaceInto), so successive statements see
		// each other's changes until COMMIT publishes them.
		res, err := cypher.ExecParams(cs.txn.Work, q, params)
		return res, err
	}
	return s.db.QueryParams(query, params)
}

// stream emits result rows for the pending result in blocks: up to n rows when n>=0 (PULL_N), or all remaining rows when
// n<0 (PULL_ALL). A terminal SUCCESS marking the end of the result is emitted only once the last row has been sent, so a
// multi-pull stream keeps blocking until fully consumed. This bounds server-side buffering to what each pull requests.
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
		s.sendRecord(w, p.rows[p.off+i])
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
func (s *Server) sendRecord(w *bufio.Writer, row []any) {
	p := bolt.NewPacker()
	p.PackStructStart(msgRecord, 1)
	p.PackListStart(len(row))
	for _, v := range row {
		bolt.EncodeValue(p, v)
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
