package boltserver

import (
	"bufio"
	"cmp"
	"io"
	"time"

	bolt "github.com/gzigurellasLab/GrafQLite/internal/bolt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/errorcode"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// stream sends, or with discard skips, the next n records of a result. The last
// block carries the query summary. It calls finish before that: a client that
// has the summary can ask other connections about the query.
// ended gives the error that stops them.
func (s *Server) stream(w *bufio.Writer, p *pendingResult, n int64, discard bool, ended func() error, finish func()) error {
	if err := cmp.Or(ended(), p.failure); err != nil {
		return err
	}
	if p.live != nil && !discard {
		return s.streamLive(w, p, n, ended, finish)
	}
	if p.live != nil {
		p.close()
		p.off = len(p.rows)
	}
	end := len(p.rows)
	if n != allRecords && n < int64(end-p.off) {
		end = p.off + int(n)
	}
	if !discard {
		for _, row := range p.rows[p.off:end] {
			if err := ended(); err != nil {
				return err
			}
			s.sendRecord(w, row, p.dialect)
		}
	}
	p.off = end
	s.endBlock(w, p, finish)
	return nil
}

// streamLive sends rows as they come.
func (s *Server) streamLive(w *bufio.Writer, p *pendingResult, n int64, ended func() error, finish func()) error {
	for n != 0 && (p.live != nil || p.off < len(p.rows)) {
		if err := ended(); err != nil {
			return err
		}
		if p.off < len(p.rows) {
			s.sendRecord(w, p.rows[p.off], p.dialect)
			p.off++
			if n != allRecords {
				n--
			}
			continue
		}
		if err := w.Flush(); err != nil {
			return err
		}
		rows, more, err := p.live.Next(20 * time.Millisecond)
		if err != nil {
			return err
		}
		if p.rows, p.off = rows, 0; !more {
			p.close()
		}
	}
	s.endBlock(w, p, finish)
	return nil
}

// endBlock answers a request for rows after them.
func (s *Server) endBlock(w *bufio.Writer, p *pendingResult, finish func()) {
	if p.live != nil || p.off < len(p.rows) {
		s.sendSuccessMap(w, map[string]any{"has_more": true})
		return
	}
	finish()
	p.summary["t_last"] = time.Since(p.available).Milliseconds()
	s.sendSuccessMap(w, p.summary)
}

// negotiate picks a version from the four that a client offers in its order of
// preference. An offer is [0, range, minor, major] and covers the minor
// versions from minor-range to minor.
func negotiate(offers []byte) (version boltVersion, ok bool) {
	for ; len(offers) >= 4; offers = offers[4:] {
		span, minor, major := int(offers[1]), int(offers[2]), offers[3]
		if (boltVersion{major, offers[2]}) == manifestVersion {
			return manifestVersion, true
		}
		for ; minor >= 0 && span >= 0; minor, span = minor-1, span-1 {
			if version := (boltVersion{major, byte(minor)}); version.supported() {
				return version, true
			}
		}
	}
	return boltVersion{}, false
}

func (v boltVersion) supported() bool {
	for _, versions := range supportedVersions {
		if v.major == versions.major && v.minor >= versions.from && v.minor <= versions.to {
			return true
		}
	}
	return false
}

// handshake reads the versions that a client offers and answers with the one
// to use. The connection has to close if there is none.
func handshake(r io.Reader, w *bufio.Writer) (version boltVersion, ok bool) {
	var request [20]byte
	if _, err := io.ReadFull(r, request[:]); err != nil || [4]byte(request[:4]) != handshakeMagic {
		return boltVersion{}, false
	}
	version, ok = negotiate(request[4:])
	answer := []byte{0, 0, version.minor, version.major}
	if version == manifestVersion {
		answer = append(answer, byte(len(supportedVersions)))
		for _, versions := range supportedVersions {
			answer = append(answer, 0, versions.to-versions.from, versions.to, versions.major)
		}
		answer = append(answer, 0) // no capabilities
	}
	if _, err := w.Write(answer); err != nil || w.Flush() != nil || !ok {
		return boltVersion{}, false
	}
	if version != manifestVersion {
		return version, true
	}
	var choice [5]byte // the version and the capabilities
	if _, err := io.ReadFull(r, choice[:]); err != nil {
		return boltVersion{}, false
	}
	version = boltVersion{choice[3], choice[2]}
	return version, choice[0] == 0 && choice[1] == 0 && choice[4] == 0 && version.supported()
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
func (s *Server) sendRecord(w *bufio.Writer, row []any, dialect bolt.Dialect) {
	p := bolt.NewPacker()
	p.PackStructStart(msgRecord, 1)
	p.PackListStart(len(row))
	for _, v := range row {
		dialect.Encode(p, v)
	}
	s.flushMsg(w, p.Bytes())
}

// sendIgnored writes an empty IGNORED message, the answer to every message
// between a FAILURE and the next RESET.
func (s *Server) sendIgnored(w *bufio.Writer) {
	p := bolt.NewPacker()
	p.PackStructStart(msgIgnored, 0)
	s.flushMsg(w, p.Bytes())
}

// sendFailure writes a FAILURE message carrying a human-readable message and an
// error code. The connection then ignores messages until RESET.
func (s *Server) sendFailure(w *bufio.Writer, cs *connState, code, message string) {
	s.sendFailureWithStatus(w, cs, code, message, nil)
}

// sendError writes the FAILURE message of an error.
func (s *Server) sendError(w *bufio.Writer, cs *connState, err error) {
	place, position := cypher.ErrorPlace(err, cs.statement)
	status := gqlstatus.Of(err)
	for s := status; s != nil; s = s.Cause {
		if s.Position != nil {
			s.Position = position
		}
	}
	s.sendFailureWithStatus(w, cs, boltErrorCode(err), err.Error()+place, status)
}

func (s *Server) sendFailureWithStatus(w *bufio.Writer, cs *connState, code, message string, status *gqlstatus.Status) {
	cs.failed, cs.failure, cs.failureCode = true, errorcode.Message(message), code
	if code == forbiddenCode {
		s.securityLog.event("ERROR", cs.userText(), cs.failure)
	}
	if cs.inbox.interrupted() {
		s.sendIgnored(w)
		return
	}
	message = errorcode.Message(message)
	m := map[string]any{"message": message, "code": code}
	if !cs.version.before(boltVersion{5, 7}) { // which also renamed the code
		if status != nil {
			m = failureStatusMetadata(status)
			m["neo4j_code"] = code
		} else {
			m = boltFailureGQLMetadata(code, message)
		}
		m["message"] = message
	}
	p := bolt.NewPacker()
	p.PackStructStart(msgFailure, 1)
	s.packMap(p, m)
	s.flushMsg(w, p.Bytes())
}

func failureStatusMetadata(status *gqlstatus.Status) map[string]any {
	metadata := map[string]any{
		"gql_status":        status.Code,
		"message":           status.Code + ": " + status.Message,
		"description":       status.Description(),
		"diagnostic_record": diagnosticRecord(status.Classification()),
	}
	if status.Position != nil {
		metadata["diagnostic_record"].(map[string]any)["_position"] = status.Position
	}
	if status.Cause != nil {
		metadata["cause"] = failureStatusMetadata(status.Cause)
	}
	return metadata
}

func diagnosticRecord(classification string) map[string]any {
	record := map[string]any{"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/"}
	if classification != "" {
		record["_classification"] = classification
	}
	return record
}

// boltFailureGQLMetadata describes an error without a GQL status of its own.
func boltFailureGQLMetadata(code, message string) map[string]any {
	status, description := errorcode.Status(code, message)
	return map[string]any{
		"neo4j_code":        code,
		"gql_status":        status,
		"description":       description,
		"diagnostic_record": diagnosticRecord("CLIENT_ERROR"),
	}
}

// packMap packs a PackStream MAP with the given key/value pairs. Map ordering is not significant on the wire.
func (s *Server) packMap(p *bolt.Packer, m map[string]any) {
	p.PackMapStart(len(m))
	for k, v := range m {
		p.PackString(k)
		bolt.EncodeValue(p, v)
	}
}

// flushMsg writes payload as one message. If that fails, the connection is
// gone, and the next read reports it.
func (s *Server) flushMsg(w *bufio.Writer, payload []byte) {
	_ = bolt.WriteMessage(w, payload)
}
