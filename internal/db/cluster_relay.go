package db

import (
	"crypto/tls"
	"errors"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/neo4j/neo4j-go-driver/v6/neo4j"
	"github.com/neo4j/neo4j-go-driver/v6/neo4j/config"
)

// RelayParam holds the *Relay of a query, if the client lets the server pass
// transactions to others.
const RelayParam = "__gql.relay"

// Relay lets a part of a query run on another server of the cluster, for
// example if a composite database has a graph that this server has no copy of.
type Relay struct {
	// Login is how this server says for which user it asks.
	Login neo4j.AuthToken
	// Impersonated is the user whose privileges count, if it is another one.
	Impersonated string
	TLS          *tls.Config // nil without encryption
	// ConnectTimeout is how long to wait for a connection.
	ConnectTimeout time.Duration
	// Write is the access mode. Like all transactions in this mode, the parts
	// run on the leader, so they see what the client has written before.
	Write bool
	// Here is the database that always uses the copy on this server, because
	// another one has passed the transaction to it. Otherwise, servers that do not
	// agree on the leader could pass it on for ever.
	Here string
	// Bookmarks are those of the client.
	Bookmarks neo4j.Bookmarks
	// Seen receives the bookmarks of the finished parts on other servers.
	Seen func(neo4j.Bookmarks)
	// Use waits until the copy on this server has what the client has seen.
	Use func(name string, database *DB) error
}

func (r *Relay) scheme() string {
	if r.TLS != nil {
		return "bolt+s://"
	}
	return "bolt://"
}

func (r *Relay) configure(options *config.Config) {
	if r == nil {
		return
	}
	options.ConnectionLivenessCheckTimeout = time.Second // the other server can have started again
	options.SocketConnectTimeout = r.ConnectTimeout
	if r.TLS != nil {
		options.TlsConfig = r.TLS.Clone()
	}
}

func (r *Relay) session(options neo4j.SessionConfig) neo4j.SessionConfig {
	if r != nil {
		options.ImpersonatedUser, options.Bookmarks = r.Impersonated, r.Bookmarks
		if !r.Write {
			options.AccessMode = neo4j.AccessModeRead
		}
	}
	return options
}

func (r *Relay) finished(session neo4j.Session, err error) {
	if r != nil && err == nil {
		r.Seen(session.LastBookmarks())
	}
}

// relayError describes an error of another server of the cluster. Without an
// answer, a commit can have happened.
func relayError(err error, committing bool) error {
	var failure *neo4j.Neo4jError
	switch {
	case errors.As(err, &failure):
		return &RemoteError{cause: failure, sameCluster: true}
	case !errors.As(err, new(*neo4j.ConnectivityError)):
		return err
	case committing:
		return ErrNotConfirmed
	}
	return ErrLeaderChanged
}

// remoteGraph returns how to reach a database that is not on this server, or
// false if the query can use the copy here.
func (m *Manager) remoteGraph(name string, write bool, relay *Relay) (remoteAlias, bool, error) {
	if alias, remote, err := m.getRemoteAlias(name); remote || err != nil {
		return alias, remote, err
	}
	if relay == nil || !m.InCluster() {
		return remoteAlias{}, false, nil
	}
	canonical, address := m.CanonicalName(name), ""
	if !strings.EqualFold(canonical, relay.Here) {
		if address = m.RelayTarget(name, relay.Write); address == "" && !write {
			address = m.RelayTarget(name, false)
		}
	}
	if address == "" {
		if database, err := m.Session(name); err == nil {
			return remoteAlias{}, false, relay.Use(canonical, database)
		}
		return remoteAlias{}, false, nil // reported when the database is used
	}
	return remoteAlias{Database: canonical, URI: relay.scheme() + address, drivers: &m.remoteDrivers, relay: relay}, true, nil
}

// relayOf returns the *Relay of a query, or nil.
func relayOf(params cypher.Params) *Relay {
	relay, _ := params[RelayParam].(*Relay)
	return relay
}
