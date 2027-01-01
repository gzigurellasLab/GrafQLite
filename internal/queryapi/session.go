package queryapi

import (
	"context"
	"errors"

	"github.com/gzigurellasLab/GrafQLite/internal/bolt"
	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
)

// failure is an error that the server reports.
type failure struct{ code, message string }

func (f *failure) Error() string { return f.code + ": " + f.message }

func failureOf(answer *bolt.PackStruct) *failure {
	metadata := metadataOf(answer)
	code, _ := metadata["neo4j_code"].(string)
	message, _ := metadata["message"].(string)
	return &failure{code, message}
}

func metadataOf(answer *bolt.PackStruct) map[string]any {
	if len(answer.Fields) == 0 {
		return nil
	}
	metadata, _ := answer.Fields[0].(map[string]any)
	return metadata
}

// session is a connection of a client with the server.
type session struct {
	client *bolt.Client
	user   string
	// unfollow ends what follow began. It returns false if it is too late.
	unfollow func() bool
	kept     bool // for a transaction
}

// openSession logs in. The error is a *failure if the server refuses that.
func openSession(ctx context.Context, conn *boltserver.Connection, login map[string]any) (*session, error) {
	client, err := bolt.NewClient(conn, 6, 1)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	s := &session{client: client}
	s.follow(ctx)
	err = s.ask(bolt.MessageHello, map[string]any{"user_agent": "neo4j-query-api/v2"})
	if err == nil {
		err = s.ask(bolt.MessageLogon, login)
	}
	if err != nil {
		s.close()
		return nil, err
	}
	s.user = conn.User()
	return s, nil
}

// follow closes the session when a request ends, which also ends its query.
func (s *session) follow(ctx context.Context) { s.unfollow = context.AfterFunc(ctx, s.close) }

func (s *session) close() { _ = s.client.Close() }

// ask sends a message that has one answer.
func (s *session) ask(tag byte, fields ...any) error {
	if err := s.client.Send(tag, fields...); err != nil {
		return err
	}
	_, err := s.success()
	return err
}

// commit returns the bookmark of the transaction.
func (s *session) commit() (string, error) {
	if err := s.client.Send(bolt.MessageCommit); err != nil {
		return "", err
	}
	metadata, err := s.success()
	return textOf(metadata["bookmark"]), err
}

// success returns the metadata of the next answer, which must be SUCCESS.
func (s *session) success() (map[string]any, error) {
	answer, err := s.client.Receive()
	if err != nil {
		return nil, err
	}
	if answer.Tag != bolt.MessageSuccess {
		return nil, failureOf(answer)
	}
	return metadataOf(answer), nil
}

// run starts a statement and asks for all of its rows. It returns the names of
// the columns.
func (s *session) run(statement string, parameters, options map[string]any) ([]any, error) {
	if err := s.client.Send(bolt.MessageRun, statement, parameters, options); err != nil {
		return nil, err
	}
	if err := s.client.Send(bolt.MessagePull, map[string]any{"n": -1}); err != nil {
		return nil, err
	}
	metadata, err := s.success()
	if err != nil {
		return nil, err
	}
	fields, _ := metadata["fields"].([]any)
	return fields, nil
}

// next returns the next row, or the summary after all rows.
func (s *session) next() (row []any, summary map[string]any, err error) {
	answer, err := s.client.Receive()
	switch {
	case err != nil:
		return nil, nil, err
	case answer.Tag == bolt.MessageRecord && len(answer.Fields) == 1:
		if row, ok := answer.Fields[0].([]any); ok {
			return row, nil, nil
		}
		return nil, nil, errors.New("a row must be a list")
	case answer.Tag == bolt.MessageSuccess:
		return nil, metadataOf(answer), nil
	}
	return nil, nil, failureOf(answer)
}
