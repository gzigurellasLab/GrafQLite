package boltserver

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	bolt "github.com/gzigurellasLab/GrafQLite/internal/bolt"
)

// stream sends, or with discard skips, the next n records of a result. It
// reports whether that was the last block, which carries the query summary.
func (s *Server) stream(w *bufio.Writer, p *pendingResult, n int64, discard bool) (finished bool) {
	end := len(p.rows)
	if n != allRecords && n < int64(end-p.off) {
		end = p.off + int(n)
	}
	if !discard {
		for _, row := range p.rows[p.off:end] {
			s.sendRecord(w, row, p.dialect)
		}
	}
	p.off = end
	if p.off < len(p.rows) {
		s.sendSuccessMap(w, map[string]any{"has_more": true})
		return false
	}
	p.summary["t_last"] = time.Since(p.available).Milliseconds()
	s.sendSuccessMap(w, p.summary)
	return true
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
	cs.failed = true
	message = boltFailureMessage(code, message)
	m := map[string]any{"message": message, "code": code}
	if !cs.version.before(boltVersion{5, 7}) { // which also renamed the code
		m = boltFailureGQLMetadata(code, message)
		m["message"] = message
	}
	p := bolt.NewPacker()
	p.PackStructStart(msgFailure, 1)
	s.packMap(p, m)
	s.flushMsg(w, p.Bytes())
}

func boltFailureMessage(code, message string) string {
	if code == "Neo.ClientError.Statement.ArithmeticError" && strings.EqualFold(strings.TrimSpace(message), "cypher: division by zero") {
		// Neo4j exposes Go/Cypher integer division-by-zero failures over Bolt as
		// the arithmetic detail "/ by zero" rather than the evaluator's internal
		// diagnostic. Restrict the rewrite to this bare message so transactional
		// wrappers retain their committed-batch context.
		return "/ by zero"
	}
	return message
}

// boltFailureGQLMetadata supplies the Bolt 5.7+ GQL failure envelope. Use
// specialized statuses where the equivalent Neo4j behavior is known; otherwise
// retain the original Neo4j error code and use the protocol's generic status.
func boltFailureGQLMetadata(code, message string) map[string]any {
	const marker = "can't move databases with only one primary:"
	status := "50N42"
	description := "error: general processing exception - unexpected error. Unexpected error has occurred. See debug log for details."
	classification := "CLIENT_ERROR"
	switch {
	case code == "Neo.ClientError.Security.Forbidden":
		status = "42NFF"
		description = "error: syntax error or access rule violation - permission/access denied. Access denied, see the security logs for details."
	case code == "Neo.ClientError.Procedure.ProcedureCallFailed" &&
		(strings.Contains(strings.ToLower(message), "dbms.recreatedatabase") ||
			strings.Contains(strings.ToLower(message), "could not recreate database") ||
			strings.Contains(strings.ToLower(message), "failed to recreate the specified database")):
		status = "52N02"
	case code == "Neo.ClientError.General.InvalidArguments" && strings.Contains(message, "unknown vector index configuration setting"):
		status = "42001"
		description = "error: syntax error or access rule violation - invalid syntax"
	case code == "Neo.ClientError.General.InvalidArguments" && strings.Contains(message, "vector.quantization.enabled must be a boolean"):
		status = "22G03"
		description = "error: data exception - invalid value type"
	case code == "Neo.ClientError.General.InvalidArguments" && strings.Contains(message, "must be an integer"):
		status = "22G03"
		description = "error: data exception - invalid value type"
	case code == "Neo.ClientError.Statement.ArgumentError" && strings.Contains(message, "conflicts with vector.quantization.enabled"):
		status = "22N05"
		description = "error: data exception - input failed validation. Invalid input '" + vectorQuantizationConflictValue(message) + "' for vector.quantization.enabled."
	case code == "Neo.ClientError.Statement.ArgumentError" && strings.Contains(strings.ToLower(message), "unsupported point index configuration key"):
		status = "22G03"
		description = "error: data exception - invalid value type"
	case code == "Neo.ClientError.Statement.ArgumentError" &&
		(strings.Contains(strings.ToLower(message), "point index configuration") || strings.Contains(strings.ToLower(message), "point index minimum exceeds maximum") || strings.Contains(strings.ToLower(message), "unsupported point index provider")):
		status = "22000"
		description = "error: data exception - invalid data"
	case code == "Neo.ClientError.General.InvalidArguments" && (strings.Contains(message, "must be an integer") || strings.Contains(message, "must be a number")):
		status = "22G03"
		description = "error: data exception - invalid value type"
	case code == "Neo.ClientError.General.InvalidArguments" && (strings.Contains(message, "unsupported vector similarity function") || strings.Contains(message, "unsupported vector quantization type")):
		status = "42001"
		description = "error: syntax error or access rule violation - invalid syntax"
	case code == "Neo.ClientError.General.InvalidArguments" && strings.Contains(message, "must be between") && strings.Contains(message, "numeric value"):
		status = "22003"
		value := vectorOptionOutOfRangeValue(message)
		description = "error: data exception - numeric value out of range. The numeric value " + value + " is outside the required range."
	case code == "Neo.ClientError.Statement.SyntaxError" &&
		strings.Contains(strings.ToLower(message), "type mismatch for parameter") &&
		(strings.Contains(strings.ToLower(message), "expected node or relationship") ||
			strings.Contains(strings.ToLower(message), "expected string or list")):
		status = "22G03"
		description = "error: data exception - invalid value type"
	case code == "Neo.ClientError.Statement.SyntaxError" &&
		strings.Contains(strings.ToLower(message), "type mismatch: expected boolean, float, integer") &&
		strings.Contains(strings.ToLower(message), "list<any>") &&
		strings.Contains(strings.ToLower(message), "but was list<"):
		status = "22G03"
		description = "error: data exception - invalid value type"
	case code == "Neo.ClientError.Statement.SyntaxError" && strings.Contains(strings.ToLower(message), `unsupported time() pattern field "b"`):
		status = "22007"
		description = "error: data exception - invalid date, time, or datetime format"
	case code == "Neo.ClientError.Statement.SyntaxError":
		messageLower := strings.ToLower(message)
		if strings.Contains(messageLower, "cannot parse date ") ||
			strings.Contains(messageLower, "cannot parse datetime ") ||
			strings.Contains(messageLower, "cannot parse localdatetime ") ||
			strings.Contains(messageLower, "cannot parse localtime ") ||
			strings.Contains(messageLower, "cannot parse time ") {
			status = "22007"
			description = "error: data exception - invalid date, time, or datetime format"
		} else {
			status = "42001"
			description = "error: syntax error or access rule violation - invalid syntax"
		}
	case code == "Neo.ClientError.Statement.ArithmeticError" &&
		(strings.Contains(strings.ToLower(message), "division by zero") || strings.Contains(strings.ToLower(message), "/ by zero")):
		status = "22012"
		description = "error: data exception - division by zero"
	case code == "Neo.ClientError.Statement.ArgumentError" && strings.Contains(strings.ToLower(message), "invalid value for duration, will cause overflow"):
		status = "22015"
		description = "error: data exception - interval field overflow"
	case code == "Neo.ClientError.Statement.ArgumentError" && strings.Contains(strings.ToLower(message), "format() period-of-day field supports"):
		status = "42001"
		description = "error: syntax error or access rule violation - invalid syntax"
	case code == "Neo.ClientError.Statement.ArgumentError" && strings.Contains(strings.ToLower(message), "format() pattern contains unsupported field"):
		status = "42001"
		description = "error: syntax error or access rule violation - invalid syntax"
	case code == "Neo.ClientError.Statement.ArgumentError" &&
		(strings.Contains(strings.ToLower(message), "unsupported format() day-of-week field") ||
			strings.Contains(strings.ToLower(message), "unsupported format() localized day-of-week field") ||
			(strings.Contains(strings.ToLower(message), "format() field ") &&
				strings.Contains(strings.ToLower(message), " exceeds pad width"))):
		status = "42001"
		description = "error: syntax error or access rule violation - invalid syntax"
	case code == "Neo.ClientError.Statement.ArgumentError" && strings.Contains(strings.ToLower(message), `format() pattern field "zzzzz"`):
		status = "42001"
		description = "error: syntax error or access rule violation - invalid syntax"
	case code == "Neo.ClientError.Statement.ArgumentError" && strings.Contains(strings.ToLower(message), "format()") && strings.Contains(strings.ToLower(message), "unquoted reserved character"):
		status = "42001"
		description = "error: syntax error or access rule violation - invalid syntax"
	case code == "Neo.DatabaseError.Schema.ConstraintCreationFailed":
		if constraintName, ok := constraintCreationFailureName(message); ok {
			status = "50N11"
			description = "error: general processing exception - constraint creation failed. Unable to create '" + constraintName + "'."
			classification = "DATABASE_ERROR"
		}
	case code == "Neo.ClientError.Statement.ArgumentError" && strings.Contains(strings.ToLower(message), marker):
		index := strings.Index(strings.ToLower(message), marker)
		reason := strings.TrimSpace(message[index:])
		status = "51N41"
		description = "error: system configuration or operation exception - admin operation failed. " +
			"Server or database admin operation not possible. Reason: " + reason
	case code == "Neo.ClientError.Schema.ConstraintValidationFailed" && isConstraintPropertyPresenceFailure(message):
		status = "22N77"
		description = "error: data exception - property presence verification failed. " + message
	case code == "Neo.ClientError.Schema.ConstraintValidationFailed" && isConstraintPropertyTypeFailure(message):
		status = "22N78"
		description = constraintPropertyTypeGQLDescription(message)
	case code == "Neo.ClientError.Schema.ConstraintValidationFailed" && isConstraintUniquenessFailure(message):
		status = "22N79"
		description = "error: data exception - property uniqueness constraint violated. " + message
	}
	return map[string]any{
		"neo4j_code":  code,
		"gql_status":  status,
		"description": description,
		"diagnostic_record": map[string]any{
			"_classification": classification,
			"OPERATION":       "",
			"OPERATION_CODE":  "0",
			"CURRENT_SCHEMA":  "/",
		},
	}
}

func vectorQuantizationConflictValue(message string) string {
	if strings.Contains(strings.ToLower(message), `"none"`) {
		return "Optional[true]"
	}
	return "Optional[false]"
}

func vectorOptionOutOfRangeValue(message string) string {
	const marker = "numeric value "
	index := strings.Index(message, marker)
	if index < 0 {
		return "?"
	}
	rest := message[index+len(marker):]
	if end := strings.IndexAny(rest, " \t\r\n"); end >= 0 {
		rest = rest[:end]
	}
	return strings.TrimRight(rest, ".,;:")
}

var graphTypePropertyTypeFailureRE = regexp.MustCompile(`(?i)^(Node|Relationship)\((\d+)\) with (label|type) ` + "`([^`]+)`" + ` required the property ` + "`([^`]+)`" + ` to be of type ` + "`([^`]+)`" + `, but was of type ` + "`([^`]+)`" + `\.$`)

func constraintPropertyTypeGQLDescription(message string) string {
	const prefix = "error: data exception - property type verification failed. "
	match := graphTypePropertyTypeFailureRE.FindStringSubmatch(message)
	if match == nil {
		return prefix + message
	}
	entity := strings.ToUpper(match[1])
	return fmt.Sprintf("%s%s (%s) with %s '%s' must have the property `%s` with value type %s.",
		prefix, entity, match[2], strings.ToLower(match[3]), match[4], match[5], match[6])
}

func constraintCreationFailureName(message string) (string, bool) {
	const prefix = "constraint validation during schema creation: Unable to create '"
	start := strings.Index(message, prefix)
	if start < 0 {
		return "", false
	}
	nameStart := start + len(prefix)
	for i := nameStart; i < len(message); i++ {
		if message[i] != '\'' {
			continue
		}
		if i+1 < len(message) && message[i+1] == '\'' {
			i++
			continue
		}
		if strings.HasPrefix(message[i:], "'. ") {
			name := strings.ReplaceAll(message[nameStart:i], "''", "'")
			return name, name != ""
		}
	}
	return "", false
}

func isConstraintPropertyPresenceFailure(message string) bool {
	lower := strings.ToLower(message)
	return strings.Contains(lower, "properties are required") ||
		strings.Contains(lower, "must have the following properties") ||
		(strings.Contains(lower, "property `") && strings.Contains(lower, " is required"))
}

func isConstraintPropertyTypeFailure(message string) bool {
	lower := strings.ToLower(message)
	return strings.Contains(lower, "property `") &&
		(strings.Contains(lower, " must be ") || strings.Contains(lower, " with value type ") ||
			strings.Contains(lower, "required the property") && strings.Contains(lower, "but was of type"))
}

func isConstraintUniquenessFailure(message string) bool {
	lower := strings.ToLower(message)
	return strings.Contains(lower, "unique constraint") || strings.Contains(lower, "property uniqueness constraint violated") ||
		strings.Contains(lower, "key constraint") && strings.Contains(lower, "violated for type")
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
