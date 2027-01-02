package db

import (
	"crypto/sha256"
	"encoding/json"
	"sync"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/neo4j/neo4j-go-driver/v6/neo4j"
	"github.com/neo4j/neo4j-go-driver/v6/neo4j/config"
)

// remoteDriverLife is how long a driver without queries keeps its connections.
const remoteDriverLife = time.Minute

// remoteDrivers keeps the connections of remote aliases for later queries. Each
// address has a driver for each user and for each token.
type remoteDrivers struct {
	mu     sync.Mutex
	open   map[[sha256.Size]byte]*remoteDriver
	closed bool
}

type remoteDriver struct {
	neo4j.Driver
	users int // the transactions that have it now
	uses  int // all until now
	idle  *time.Timer
}

// take returns the driver for an alias, and a function that gives it back. The
// password of the alias is not needed any more.
func (d *remoteDrivers) take(alias remoteAlias, bearerToken string) (neo4j.Driver, func(), error) {
	key := remoteDriverKey(alias, bearerToken)
	auth := remoteAliasAuth(alias, bearerToken)
	clear(alias.Password)
	d.mu.Lock()
	defer d.mu.Unlock()
	one := d.open[key]
	if one == nil {
		driver, err := neo4j.NewDriver(alias.URI, auth, remoteDriverConfig(alias.Driver), alias.relay.configure)
		if err != nil {
			return nil, nil, err
		}
		one = &remoteDriver{Driver: driver}
		if d.open == nil {
			d.open = map[[sha256.Size]byte]*remoteDriver{}
		}
		d.open[key] = one
	}
	if one.idle != nil {
		one.idle.Stop()
	}
	one.users++
	one.uses++
	return one, sync.OnceFunc(func() { d.release(key, one) }), nil
}

func (d *remoteDrivers) release(key [sha256.Size]byte, one *remoteDriver) {
	d.mu.Lock()
	defer d.mu.Unlock()
	one.users--
	if one.users > 0 {
		return
	}
	if d.closed {
		delete(d.open, key)
		go closeRemote(one)
		return
	}
	uses := one.uses
	one.idle = time.AfterFunc(remoteDriverLife, func() {
		d.mu.Lock()
		unused := one.uses == uses && d.open[key] == one
		if unused {
			delete(d.open, key)
		}
		d.mu.Unlock()
		if unused {
			closeRemote(one)
		}
	})
}

// close closes the connections. Those of transactions end with them.
func (d *remoteDrivers) close() {
	d.mu.Lock()
	var idle []*remoteDriver
	d.closed = true
	for key, one := range d.open {
		if one.users == 0 {
			delete(d.open, key)
			idle = append(idle, one)
		}
	}
	d.mu.Unlock()
	for _, one := range idle {
		closeRemote(one)
	}
}

// remoteDriverKey is different for aliases that cannot share a connection.
func remoteDriverKey(alias remoteAlias, bearerToken string) [sha256.Size]byte {
	identity := []any{alias.URI, alias.Username, string(alias.Password), bearerToken, alias.Driver}
	if alias.relay != nil {
		identity = append(identity, alias.relay.Login.Tokens)
	}
	text, _ := json.Marshal(identity)
	defer clear(text)
	return sha256.Sum256(text)
}

// connect returns a driver for the alias, and a function for its end. Only the
// connections of aliases are kept.
func (alias remoteAlias) connect(bearerToken string) (neo4j.Driver, func(), error) {
	if err := alias.checkForwarding(bearerToken); err != nil {
		clear(alias.Password)
		return nil, nil, err
	}
	if alias.drivers != nil {
		return alias.drivers.take(alias, bearerToken)
	}
	auth := remoteAliasAuth(alias, bearerToken)
	clear(alias.Password)
	driver, err := neo4j.NewDriver(alias.URI, auth, remoteDriverConfig(alias.Driver), alias.relay.configure)
	if err != nil {
		return nil, nil, err
	}
	return driver, func() { closeRemote(driver) }, nil
}

// useSettings takes what the DRIVER options of an alias do not say from the
// settings of the server.
func useSettings(config *config.Config) {
	settings := cypher.RemoteConnectionSettings()
	config.SocketConnectTimeout = settings.ConnectTimeout
	config.MaxConnectionLifetime = settings.Lifetime
	config.ConnectionAcquisitionTimeout = settings.AcquisitionTimeout
	config.ConnectionLivenessCheckTimeout = settings.IdleTest
	config.MaxConnectionPoolSize = settings.Most
}
