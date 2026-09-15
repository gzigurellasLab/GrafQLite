package boltserver

import (
	"bufio"
	"time"

	bolt "github.com/gzigurella/GrafQLite/internal/bolt"
	"github.com/gzigurella/GrafQLite/internal/cypher"
)

func (s *Server) dispatchHello(w *bufio.Writer, cs *connState, chosen boltVersion, ps *bolt.PackStruct) bool {
	auth := helloAuth(ps)
	if s.authEnabled() {
		principal, _ := auth["principal"].(string)
		credentials, _ := auth["credentials"].(string)
		user, ok := s.lookupUser(principal)
		if !ok || user.Suspended || !verifyPassword(user, credentials) {
			s.sendFailure(w, "Neo.ClientError.Security.Unauthorized", "invalid credentials")
			return false
		}
		cs.principal = principal
		cs.roles = append([]string(nil), user.Roles...)
		s.updateConnection(cs)
	}
	if userAgent, ok := auth["user_agent"].(string); ok {
		cs.userAgent = userAgent
		s.updateConnection(cs)
	}
	s.sendSuccessMap(w, map[string]any{
		"server":           neo4jServerAgent(s.version),
		"server_version":   s.version,
		"connection_id":    "graphdb",
		"protocol_version": int(chosen.major)*100 + int(chosen.minor),
	})
	return true
}

func (s *Server) dispatchRun(w *bufio.Writer, cs *connState, chosen boltVersion, ps *bolt.PackStruct) bool {
	cs.pend = nil
	if cs.terminated.Load() {
		s.sendFailure(w, "Neo.ClientError.Transaction.Terminated", "The transaction has been terminated.")
		return true
	}
	if err := s.selectDatabase(cs, fieldAt(ps, 2)); err != nil {
		s.sendFailure(w, boltErrorCode(err), err.Error())
		return true
	}
	query, _ := fieldAt(ps, 0).(string)
	cs.currentQuery = query
	cs.queryStarted = time.Now().UTC()
	s.updateConnection(cs)
	params := cypher.Params{}
	if m, ok := fieldAt(ps, 1).(map[string]any); ok {
		params = bolt.NormalizeValue(m).(map[string]any)
	}
	if err := s.authorizeQueryWithParams(cs, query, params); err != nil {
		s.sendFailure(w, boltErrorCode(err), err.Error())
		return true
	}
	// Reserved server-owned context consumed by introspection procedures.
	params["__gql.principal"] = cs.principal
	if cs.principal != "" {
		params["__gql.roles"] = append([]string(nil), cs.roles...)
	}
	if database, err := s.selectedDB(cs); err == nil {
		info := database.Info()
		params["__gql.databaseInfo"] = map[string]any{
			"id":           info.ID,
			"name":         cs.database,
			"creationDate": info.CreationDate,
		}
	}
	params["__gql.connection"] = map[string]any{
		"connectionId":  cs.connectionID,
		"connectTime":   cs.connectTime,
		"connector":     cs.connector,
		"username":      cs.principal,
		"userAgent":     cs.userAgent,
		"serverAddress": cs.serverAddress,
		"clientAddress": cs.clientAddress,
	}
	params["__gql.currentQuery"] = query
	params["__gql.connections"] = s.connectionSnapshot()
	cancel := &queryCancellation{}
	cs.queryCancel.Store(cancel)
	params["__gql.cancel"] = cancel
	res, qerr := s.executeQuery(cs, query, params)
	cs.queryCancel.Store(nil)
	if qerr != nil {
		s.sendFailure(w, boltErrorCode(qerr), qerr.Error())
		return true
	}
	cs.pend = &pendingResult{cols: res.Columns, rows: res.WireRows(), major: chosen.major}
	fields := make([]any, len(res.Columns))
	for i, c := range res.Columns {
		fields[i] = c
	}
	meta := map[string]any{"fields": fields}
	if notifications := s.queryNotifications(cs, query); len(notifications) != 0 {
		meta["statuses"] = notifications
	}
	s.sendSuccessMap(w, meta)
	return true
}

func (s *Server) dispatchStreaming(w *bufio.Writer, cs *connState, ps *bolt.PackStruct) {
	switch ps.Tag {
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
	}
}

func (s *Server) dispatchTransaction(w *bufio.Writer, cs *connState, ps *bolt.PackStruct) bool {
	switch ps.Tag {
	case msgBegin:
		if err := s.selectDatabase(cs, fieldAt(ps, 0)); err != nil {
			s.sendFailure(w, boltErrorCode(err), err.Error())
			return true
		}
		d, err := s.selectedDB(cs)
		if err != nil {
			s.sendFailure(w, boltErrorCode(err), err.Error())
			return true
		}
		cs.txn = d.BeginWorking()
		cs.txOpen.Store(true)
		cs.terminated.Store(false)
		cs.pend = nil
		s.sendSuccessMap(w, map[string]any{})

	case msgCommit:
		if cs.terminated.Load() {
			cs.txn = nil
			cs.txOpen.Store(false)
			cs.terminated.Store(false)
			s.sendFailure(w, "Neo.ClientError.Transaction.Terminated", "The transaction has been terminated.")
			return true
		}
		if cs.txn != nil {
			d, err := s.selectedDB(cs)
			if err != nil {
				s.sendFailure(w, boltErrorCode(err), err.Error())
				return true
			}
			if err := d.CommitWorking(cs.txn); err != nil {
				cs.txn = nil
				cs.txOpen.Store(false)
				s.sendFailure(w, boltErrorCode(err), err.Error())
				return true
			}
			cs.txn = nil
			cs.txOpen.Store(false)
		}
		s.sendSuccessMap(w, map[string]any{})

	case msgRollback:
		cs.txn = nil
		cs.txOpen.Store(false)
		cs.terminated.Store(false)
		cs.pend = nil
		s.sendSuccessMap(w, map[string]any{})

	case msgReset:
		cs.txn = nil
		cs.txOpen.Store(false)
		cs.terminated.Store(false)
		cs.pend = nil
		// RESET is the driver's recovery boundary after a FAILURE. Neo4j
		// acknowledges it with SUCCESS, allowing the session to issue the
		// next RUN; IGNORE is only valid for messages discarded while a
		// stream is already failed.
		s.sendSuccessMap(w, map[string]any{})
	}
	return true
}
