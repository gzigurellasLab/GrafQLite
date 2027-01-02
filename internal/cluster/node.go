package cluster

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/consensus"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// systemGroup is the group of the servers that have the catalogs.
const systemGroup = db.CatalogCopy

const (
	defaultPoll = time.Second
	missedPolls = 5  // until a server counts as not available
	quickPolls  = 10 // how much faster the polls are after a change, and how long
)

// Config describes one server of a cluster.
type Config struct {
	Root string
	// The addresses at which clients and other servers reach this one.
	BoltAddress, ClusterAddress, RaftAddress string
	RoutingAddress                           string // "" without server-side routing
	HTTPAddress, HTTPSAddress                string // "" if it does not answer there
	ClusterListener, RaftListener            net.Listener
	// Endpoints returns the cluster addresses of servers to begin with.
	Endpoints func(ctx context.Context) ([]string, error)
	// MinimumPrimaries is how many servers it takes to found a cluster.
	MinimumPrimaries int
	// Primary tells whether the server decides about the catalogs with others,
	// and does not only have a copy.
	Primary bool
	// DefaultPrimaries and DefaultSecondaries are the copies of a database whose
	// creation does not say it, in a new cluster.
	DefaultPrimaries, DefaultSecondaries int
	// EnableServers lets servers that join later get databases at once.
	EnableServers bool
	// BalanceLeaders lets this server pass the writes of databases on, as the
	// settings say. Otherwise, it only does when it has to leave.
	BalanceLeaders bool
	// ServerOptions are those of ENABLE SERVER, for this server when it joins.
	ServerOptions map[string]any
	Version       string
	// TLS has to ask for the certificates of the other servers, as they can do
	// everything. It is nil for connections without encryption.
	TLS *tls.Config

	Poll time.Duration // between two messages about the status, 1 s by default
	Tick time.Duration // see consensus.Config
}

// Node is this server as a part of the cluster.
type Node struct {
	config    Config
	manager   *db.Manager
	transport *consensus.Transport
	self      db.ManagedServer
	client    *http.Client
	server    *http.Server
	// catalogs is a copy, as the manager can be locked by a change that waits
	// for other servers, and these wait for an address.
	catalogs atomic.Pointer[catalogs]

	mu        sync.Mutex
	state     state
	endpoints []string
	peers     map[string]peer // by server ID
	asking    map[string]bool // addresses that have not answered yet
	system    *member
	copies    map[string]*databaseCopy       // by ID
	seeds     map[string]*seeding            // by the IDs of the databases
	ends      map[string]*consensus.Position // of the logs of the copies that are not open
	lastError string

	stepping sync.Mutex
	hurry    hurry
	wake     chan struct{} // for step
	// statesRead counts the whole databases that came from another cluster.
	statesRead atomic.Int64
	changed    chan struct{} // for readCatalogs
	ctx        context.Context
	cancel     context.CancelFunc
	running    sync.WaitGroup
}

type catalogs struct {
	system    *db.ClusterDatabase // nil if this server does not have the catalogs yet
	servers   []db.ManagedServer
	databases map[string]*db.ClusterDatabase
	dumps     map[string]string // see db.Manager.ClusterDumps
	begun     bool              // the cluster has had enough servers
}

// database finds a database by its ID.
func (c *catalogs) database(id string) (name string, database *db.ClusterDatabase) {
	for name, database := range c.databases {
		if database.ID == id {
			return name, database
		}
	}
	return "", nil
}

// inPlaceOf finds the database that replaces a copy and can still need it.
func (c *catalogs) inPlaceOf(id string) *db.ClusterDatabase {
	for _, database := range c.databases {
		if database.Replaces == id {
			return database
		}
	}
	return nil
}

type peer struct {
	status
	seen time.Time
}

// Open opens the catalogs of this server. Start connects it with the others.
func Open(config Config) (*Node, error) {
	if config.Poll == 0 {
		config.Poll = defaultPoll
	}
	current, err := readState(config.Root)
	if err != nil {
		return nil, err
	}
	if err := finishUnbind(config.Root, current); err != nil {
		return nil, err
	}
	self, err := db.NewClusterServer(current.Server, config.ServerOptions)
	if err != nil {
		return nil, err
	}
	self.Address, self.ClusterAddress, self.RaftAddress = config.BoltAddress, config.ClusterAddress, config.RaftAddress
	self.RoutingAddress, self.Version = config.RoutingAddress, config.Version
	self.HTTPAddress, self.HTTPSAddress = config.HTTPAddress, config.HTTPSAddress
	if err := importStandalone(config.Root, current, self); err != nil {
		return nil, err
	}
	manager, err := db.OpenClusterManager(config.Root, current.Server)
	if err != nil {
		return nil, err
	}
	n := &Node{
		config: config, manager: manager, self: self, state: *current,
		peers: map[string]peer{}, copies: map[string]*databaseCopy{}, seeds: map[string]*seeding{}, ends: map[string]*consensus.Position{}, asking: map[string]bool{}, wake: make(chan struct{}, 1), changed: make(chan struct{}, 1),
		// Each has its own configuration, as an http.Server changes the one it gets.
		client: &http.Client{Transport: &http.Transport{TLSClientConfig: config.TLS.Clone(), MaxIdleConnsPerHost: 2, IdleConnTimeout: time.Minute}},
	}
	n.ctx, n.cancel = context.WithCancel(context.Background())
	n.hurry.begun = make(chan struct{})
	n.readCatalogs()
	manager.SetClusterView(n)
	n.transport = consensus.NewTransport(consensus.TransportConfig{TLS: config.TLS, Resolve: func(group string, number uint64) (string, error) {
		found, err := n.addressOf(group, number)
		return found.Raft, err
	}})
	n.server = &http.Server{Handler: n.handler(), TLSConfig: config.TLS.Clone(), ReadHeaderTimeout: 10 * time.Second}
	return n, nil
}

// Start lets this server found or join a cluster.
func (n *Node) Start() {
	config := n.config
	n.running.Go(func() { _ = n.transport.Serve(config.RaftListener) })
	n.running.Go(func() {
		if config.TLS != nil {
			_ = n.server.ServeTLS(config.ClusterListener, "", "")
		} else {
			_ = n.server.Serve(config.ClusterListener)
		}
	})
	n.running.Go(n.findEndpoints)
	n.running.Go(func() { n.every(1, nil, n.askPeers) })
	n.running.Go(func() { n.every(1, n.changed, n.readCatalogs) })
	if config.BalanceLeaders {
		n.running.Go(func() { n.every(balancePolls, nil, n.balanceLeaders) })
	}
	n.running.Go(func() { n.every(1, n.wake, func() { n.report(n.step()) }) })
}

// Manager has the databases of this server.
func (n *Node) Manager() *db.Manager { return n.manager }

// Close stops this server. The others go on without it.
func (n *Node) Close() error {
	n.cancel()
	err := n.server.Close()
	n.stepping.Lock() // no step opens something anymore
	for _, one := range n.openCopies() {
		err = errors.Join(err, n.closeCopy(one))
	}
	n.mu.Lock()
	seeds := slices.Collect(maps.Keys(n.seeds))
	n.mu.Unlock()
	for _, id := range seeds {
		err = errors.Join(err, n.endSeed(id))
	}
	if system := n.systemMember(); system != nil {
		err = errors.Join(err, system.close())
	}
	n.stepping.Unlock()
	n.transport.Close()
	n.running.Wait()
	n.client.CloseIdleConnections()
	return errors.Join(err, n.manager.Close())
}

// poke lets every call its function now.
func poke(wake chan struct{}) {
	select {
	case wake <- struct{}{}:
	default: // it is awake
	}
}

func (n *Node) readCatalogs() {
	if version, _ := n.manager.CatalogVersion(); version != n.hurry.version.Swap(version) {
		n.beQuick()
	}
	n.catalogs.Store(&catalogs{
		system: n.manager.ClusterCatalogs(), servers: n.manager.ClusterServers(), databases: n.manager.ClusterDatabases(),
		dumps: n.manager.ClusterDumps(), begun: n.manager.HasBegun(),
	})
	poke(n.wake)
}

// A hurry is the time after a change of the cluster. The servers need several
// steps then, and each step can need news from another server.
type hurry struct {
	version atomic.Uint64 // of the catalogs
	mu      sync.Mutex
	begun   chan struct{} // closed at the next change
	until   time.Time
}

// beQuick shortens the time between two polls for a while.
func (n *Node) beQuick() {
	n.hurry.mu.Lock()
	defer n.hurry.mu.Unlock()
	now := time.Now()
	if now.After(n.hurry.until) {
		close(n.hurry.begun)
		n.hurry.begun = make(chan struct{})
	}
	n.hurry.until = now.Add(quickPolls * n.config.Poll)
}

// nextPoll returns when the next poll is due, unless a change comes first.
func (n *Node) nextPoll() (after time.Duration, change <-chan struct{}) {
	n.hurry.mu.Lock()
	defer n.hurry.mu.Unlock()
	if time.Now().Before(n.hurry.until) {
		return max(n.config.Poll/quickPolls, min(n.config.Poll, 20*time.Millisecond)), nil
	}
	return n.config.Poll, n.hurry.begun
}

// every calls a function after each number of polls, and also when wake says
// so.
func (n *Node) every(polls time.Duration, wake <-chan struct{}, do func()) {
	for {
		do()
		after, change := n.nextPoll()
		timer := time.NewTimer(polls * after)
		select {
		case <-n.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		case <-change:
		case <-wake:
		}
		timer.Stop()
	}
}

func (n *Node) findEndpoints() {
	n.every(missedPolls, nil, func() {
		found, err := n.config.Endpoints(n.ctx)
		if err != nil {
			n.report(fmt.Errorf("find other servers: %w", err))
			return
		}
		n.mu.Lock()
		n.endpoints = found
		n.mu.Unlock()
	})
}

// report writes an error to the log, but not again and again.
func (n *Node) report(err error) {
	if err == nil || n.ctx.Err() != nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if text := err.Error(); text != n.lastError {
		n.lastError = text
		log.Printf("cluster: %v", err)
	}
}

// step brings this server nearer to what the catalogs say.
func (n *Node) step() error {
	n.stepping.Lock()
	defer n.stepping.Unlock()
	if n.ctx.Err() != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(n.ctx, missedPolls*n.config.Poll)
	defer cancel()
	if n.currentState().Cluster == "" {
		if err := n.form(ctx); err != nil || n.currentState().Cluster == "" {
			return err
		}
	}
	if err := n.openSystem(); err != nil {
		return err
	}
	return errors.Join(n.updateServers(), n.updateCopies(ctx), n.updateDatabases())
}

// openSystem connects the catalogs with those of the other servers.
func (n *Node) openSystem() error {
	if n.systemMember() != nil {
		return nil
	}
	current := n.currentState()
	system, err := openMember(memberConfig{
		ctx: n.ctx, transport: n.transport, name: systemGroup, number: current.Number, founder: current.Founder,
		directory: n.logDirectory(systemGroup), tick: n.config.Tick,
	}, func(propose func([]byte) (any, error), mayWrite func() error) (*db.Replica, error) {
		return n.manager.ReplicateCatalogs(propose, mayWrite, func() { poke(n.changed) })
	})
	if err != nil {
		return fmt.Errorf("open the catalogs of the cluster: %w", err)
	}
	n.mu.Lock()
	n.system = system
	n.mu.Unlock()
	n.manage(system, func() *db.ClusterDatabase { return n.catalogs.Load().system })
	return nil
}

// manage keeps the members of a group as the catalogs want them, as long as the
// group is open.
func (n *Node) manage(m *member, wanted func() *db.ClusterDatabase) {
	n.running.Go(func() {
		for {
			after, change := n.nextPoll()
			timer := time.NewTimer(after)
			select {
			case <-m.group.Load().Done():
				timer.Stop()
				return
			case <-timer.C:
			case <-change:
			}
			timer.Stop()
			n.report(m.changeMembers(n.ctx, wanted(), missedPolls*n.config.Poll))
		}
	})
}

func (n *Node) logDirectory(group string) string {
	return filepath.Join(n.config.Root, "cluster", "log", group)
}

// updateServers keeps the list of the servers up to date.
func (n *Node) updateServers() error {
	catalogs := n.catalogs.Load()
	if current := n.currentState(); catalogs.system != nil && current.Founder {
		return n.changeState(func(s *state) bool { s.Founder, s.Origin = false, origin{}; return true })
	} else if !n.systemMember().leads() {
		return nil
	} else if catalogs.system == nil {
		defer n.readCatalogs()
		return n.manager.FoundCluster(db.ClusterBeginning{
			ID: current.Cluster, First: n.self, Origin: current.Origin.Cluster, Servers: n.config.MinimumPrimaries,
			Primaries: n.config.DefaultPrimaries, Secondaries: n.config.DefaultSecondaries, EnableServers: n.config.EnableServers,
		})
	}
	peers := n.livePeers()
	for _, server := range catalogs.servers {
		now, version := addressesOf(n.self), n.self.Version
		if server.ID != n.currentState().Server {
			peer, live := peers[server.ID]
			if !live && server.State == "Dropped" {
				if err := n.manager.ForgetServer(server.ID); err != nil {
					return err
				}
				poke(n.changed)
			}
			if !live {
				continue
			}
			now, version = peer.Addresses, peer.Version
		}
		if now != addressesOf(server) || version != server.Version {
			server.Address, server.ClusterAddress, server.RaftAddress = now.Bolt, now.Cluster, now.Raft
			server.RoutingAddress, server.Version = now.Routing, version
			server.HTTPAddress, server.HTTPSAddress = now.HTTP, now.HTTPS
			if err := n.manager.MoveServer(server); err != nil {
				return err
			}
			poke(n.changed)
		}
	}
	return nil
}

func (n *Node) systemMember() *member {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.system
}

func (n *Node) currentState() state {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.state
}

// changeState changes what is on disk, if the function returns true.
func (n *Node) changeState(change func(*state) bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	next := n.state
	if !change(&next) {
		return nil
	}
	if err := next.save(n.config.Root); err != nil {
		return err
	}
	n.state = next
	return nil
}

func addressesOf(server db.ManagedServer) addresses {
	return addresses{Bolt: server.Address, Cluster: server.ClusterAddress, Raft: server.RaftAddress, Routing: server.RoutingAddress, HTTP: server.HTTPAddress, HTTPS: server.HTTPSAddress}
}

// askPeers sends the status of this server to all that it knows. They answer
// with theirs.
func (n *Node) askPeers() {
	own := n.status()
	n.mu.Lock()
	defer n.mu.Unlock()
	targets := map[string]bool{}
	for _, address := range n.endpoints {
		targets[address] = true
	}
	for _, known := range n.state.Servers {
		targets[known.Cluster] = true
	}
	for _, server := range n.catalogs.Load().servers {
		targets[server.ClusterAddress] = true
	}
	for _, known := range n.peers {
		targets[known.Addresses.Cluster] = true
	}
	delete(targets, "")
	delete(targets, n.config.ClusterAddress)
	for address := range targets {
		if n.asking[address] {
			continue
		}
		n.asking[address] = true
		n.running.Go(func() {
			ctx, cancel := context.WithTimeout(n.ctx, missedPolls*n.config.Poll)
			defer cancel()
			if other, err := ask[status](ctx, n, address, "status", own); err == nil {
				n.notePeer(other)
			}
			n.mu.Lock()
			delete(n.asking, address)
			n.mu.Unlock()
		})
	}
}

func (n *Node) exchangeStatus(other status) (status, error) {
	n.notePeer(other)
	return n.status(), nil
}

func (n *Node) status() status {
	current := n.currentState()
	own := status{
		Server: current.Server, Cluster: current.Cluster, Primary: n.config.Primary, Promise: current.Promise, Origin: current.Origin,
		Version: n.self.Version, Addresses: addressesOf(n.self), Copies: map[string]copyStatus{},
		Files: map[string]*consensus.Position{},
	}
	for id := range n.openCopies() {
		own.Copies[id], _ = n.ownCopy(id)
	}
	if system, open := n.ownCopy(systemGroup); open {
		own.Copies[systemGroup] = system
	}
	n.mu.Lock()
	for id := range current.Copies {
		own.Files[id] = n.ends[id]
		if one := n.copies[id]; one != nil {
			last := one.member.group.Load().Last()
			own.Files[id] = &last
		}
	}
	n.mu.Unlock()
	maps.Copy(own.Copies, n.failedSeeds())
	return own
}

// ownCopy describes a copy on this server, if it is open or could not get its
// seed.
func (n *Node) ownCopy(id string) (copyStatus, bool) {
	if id == systemGroup {
		system := n.systemMember()
		if system == nil {
			return copyStatus{}, false
		}
		return system.status(n.manager.CatalogState()), true
	}
	if failed, found := n.failedSeeds()[id]; found {
		return failed, true
	}
	one := n.openCopies()[id]
	if one == nil {
		return copyStatus{}, false
	}
	state := one.database.CopyState()
	state.Online = one.visible.Load()
	status := one.member.status(state)
	status.ReadOnly = cypher.ReadOnlyBySettings(one.name)
	status.Outdated = one.outdated.Load()
	return status, true
}

func (n *Node) notePeer(other status) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if other.Server == n.state.Server {
		return // an endpoint can be this server
	}
	old, known := n.peers[other.Server]
	n.peers[other.Server] = peer{other, time.Now()}
	if !known || old.Cluster != other.Cluster || (old.Promise == nil) != (other.Promise == nil) {
		n.beQuick()
		poke(n.wake)
	}
}

// livePeers returns the other servers that have answered lately. Servers of
// another cluster do not count.
func (n *Node) livePeers() map[string]status {
	n.mu.Lock()
	defer n.mu.Unlock()
	live := map[string]status{}
	for id, peer := range n.peers {
		foreign := n.state.Cluster != "" && peer.Cluster != "" && peer.Cluster != n.state.Cluster
		if !foreign && time.Since(peer.seen) < missedPolls*n.config.Poll {
			live[id] = peer.status
		}
	}
	return live
}

// addressOf returns where the member of a group is.
func (n *Node) addressOf(group string, number uint64) (addresses, error) {
	catalogs := n.catalogs.Load()
	n.mu.Lock()
	defer n.mu.Unlock()
	database := cmp.Or(catalogs.system, n.state.Catalogs)
	if group != systemGroup {
		_, database = catalogs.database(group)
	}
	if database != nil {
		for _, member := range database.Members {
			if member.Number == number {
				return n.addressOfServer(catalogs, member.Server)
			}
		}
	}
	for id, peer := range n.peers { // the catalogs do not know a member that leaves
		if peer.Copies[group].Number == number {
			return n.addressOfServer(catalogs, id)
		}
	}
	return addresses{}, fmt.Errorf("the server of member %d of %s is not known", number, group)
}

func (n *Node) addressOfServer(catalogs *catalogs, id string) (addresses, error) {
	if peer, known := n.peers[id]; known {
		return peer.Addresses, nil
	}
	for _, server := range catalogs.servers {
		if server.ID == id {
			return addressesOf(server), nil
		}
	}
	if found, known := n.state.Servers[id]; known {
		return found, nil
	}
	return addresses{}, fmt.Errorf("the address of server %s is not known", id)
}
