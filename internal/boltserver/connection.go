package boltserver

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"time"

	bolt "graphdb/internal/bolt"
	"graphdb/internal/cypher"
)

// serveConn owns the protocol lifecycle for one client connection. Message-specific work is delegated to the existing
// query and streaming helpers so the network loop remains a small dispatcher.
func (s *Server) serveConn(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Minute))
	r := bufio.NewReaderSize(conn, 64*1024)
	w := bufio.NewWriterSize(conn, 256*1024)
	cs := &connState{}

	var hs [20]byte
	if _, err := io.ReadFull(r, hs[:]); err != nil {
		return
	}
	for i, b := range handshakeMagic {
		if hs[i] != b {
			return
		}
	}
	chosen := s.negotiate(hs[4:])
	resp := [4]byte{0x00, 0x00, chosen.minor, chosen.major}
	if _, err := w.Write(resp[:]); err != nil || w.Flush() != nil {
		return
	}

	for {
		msg, err := bolt.ReadMessage(r)
		if err != nil {
			return
		}
		u := bolt.NewUnpacker(msg)
		v, derr := u.ReadValue()
		if derr != nil {
			s.sendFailure(w, "Gdb.Q.SyntaxError", derr.Error())
			continue
		}
		ps, ok := v.(*bolt.PackStruct)
		if !ok || ps == nil {
			s.sendSuccessMap(w, map[string]any{})
			continue
		}
		if !s.dispatchMessage(w, cs, chosen, ps) {
			return
		}
	}
}

// dispatchMessage handles one decoded Bolt message. It returns false when the connection should close.
func (s *Server) dispatchMessage(w *bufio.Writer, cs *connState, chosen boltVersion, ps *bolt.PackStruct) bool {
	switch ps.Tag {
	case msgHello:
		if s.user != "" {
			auth, _ := fieldAt(ps, 1).(map[string]any)
			if auth["principal"] != s.user || auth["credentials"] != s.pass {
				s.sendFailure(w, "Gdb.Unauthorized", "invalid credentials")
				return false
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
			return true
		}
		cs.pend = &pendingResult{cols: res.Columns, rows: res.Rows}
		fields := make([]any, len(res.Columns))
		for i, c := range res.Columns {
			fields[i] = c
		}
		s.sendSuccessMap(w, map[string]any{"fields": fields})

	case msgPullAll:
		n := -1
		if len(ps.Fields) > 0 {
			if iv, ok := ps.Fields[0].(int64); ok {
				n = int(iv)
			}
		}
		s.stream(cs, w, n)

	case msgDiscardAll:
		cs.pend = nil
		s.sendSuccessMap(w, map[string]any{})

	case msgBegin:
		cs.txn = s.db.BeginWorking()
		cs.pend = nil
		s.sendSuccessMap(w, map[string]any{})

	case msgCommit:
		if cs.txn != nil {
			if err := s.db.CommitWorking(cs.txn); err != nil {
				cs.txn = nil
				s.sendFailure(w, "Gdb.TransientError", err.Error())
				return true
			}
			cs.txn = nil
		}
		s.sendSuccessMap(w, map[string]any{})

	case msgRollback:
		cs.txn = nil
		cs.pend = nil
		s.sendSuccessMap(w, map[string]any{})

	case msgReset:
		cs.txn = nil
		cs.pend = nil
		s.sendIgnored(w)

	case msgGoodbye:
		return false

	default:
		s.sendFailure(w, "Gdb.NotImplemented", fmt.Sprintf("unsupported Bolt message tag 0x%02X", ps.Tag))
	}
	return true
}
