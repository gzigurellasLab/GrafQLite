package consensus

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"go.etcd.io/raft/v3"
	"go.etcd.io/raft/v3/raftpb"
	"go.etcd.io/raft/v3/tracker"
	"google.golang.org/protobuf/proto"

	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// StateMachine is what the servers keep equal. Each of them applies the same
// commands in the same order. Only one goroutine calls its methods.
type StateMachine interface {
	// Applied returns the number of the last entry that changed the state on
	// disk here.
	Applied() uint64
	// Apply executes a command and returns what the proposer gets. A command
	// that is refused is refused on all servers, so this is a result. An error
	// means that this server cannot go on.
	Apply(index uint64, command []byte) (any, error)
	// Snapshot takes the current state. The function that it returns encodes
	// the state, while other commands are already applied.
	Snapshot() func() ([]byte, error)
	// Restore replaces the state by that of an entry.
	Restore(index uint64, state []byte) error
}

// Network sends messages to the other members, which give them to
// Group.Receive. Messages can be lost, and come twice or in another order.
type Network interface {
	Send(ctx context.Context, message *raftpb.Message) error
}

// Role is what a server does in a group.
type Role int

const (
	Removed   Role = iota
	Primary        // takes part in decisions
	Secondary      // only gets a copy
)

// Config describes one member of a group.
type Config struct {
	// ID is a number that no other server had before. A server that has lost
	// its disk needs a new one, as it has forgotten what it promised.
	ID uint64
	// Founders are the first members of a new group. Without them, the server
	// waits until it is added to a group.
	Founders  []uint64
	Directory string
	Machine   StateMachine
	Network   Network
	// Tick is the time between two signs of life of the leader. The others
	// choose a new leader after about ten to twenty of them.
	Tick time.Duration
	// KeptEntries is how many entries a server can be behind before it gets
	// the whole state.
	KeptEntries int
}

const (
	defaultTick        = 200 * time.Millisecond
	defaultKeptEntries = 10_000
	keptBytes          = 64 << 20
	electionTicks      = 10
	queuedMessages     = 1024
)

var (
	// ErrLost is the error of a command that no server has applied or will.
	ErrLost = errors.New("consensus: another leader has replaced the command")
	// ErrUnknown is the error of a command that can have been applied or not.
	ErrUnknown = errors.New("consensus: it is not known whether the command is confirmed")
	errClosed  = errors.New("consensus: the group is closed")
)

// NotLeaderError is the error of a command that was given to another server
// than the leader. It is not applied.
type NotLeaderError struct{ Leader uint64 } // 0 if there is none

func (e *NotLeaderError) Error() string {
	if e.Leader == 0 {
		return "consensus: the group has no leader"
	}
	return fmt.Sprintf("consensus: the leader is server %d", e.Leader)
}

// Group is one member of a Raft group.
type Group struct {
	config Config
	// Only the goroutine of run uses log, node, and peers.
	log      *raftLog
	node     *raft.RawNode
	peers    map[uint64]chan *raftpb.Message
	captured *raftpb.Snapshot // is ready to be sent
	capture  bool             // the applier is asked for a snapshot
	paused   bool             // see Pause

	// Only run uses lead and settled. The leader is known to others when it has
	// confirmed something itself, as it then knows all that came before.
	lead    uint64
	settled uint64 // the term of the last confirmed entry

	actions chan func()
	applier applier
	last    atomic.Pointer[Position]
	term    atomic.Uint64
	applied atomic.Uint64
	// committed is the number of the last confirmed entry.
	committed atomic.Uint64
	counters  counters
	speed     atomic.Uint64 // see CommandsPerSecond
	heard     atomic.Int64  // when the leader sent the last message, in Unix nanoseconds
	leader    atomic.Uint64
	members   atomic.Pointer[raftpb.ConfState]

	mu      sync.Mutex
	waiting map[commandID]*waiter
	indexes map[uint64]commandID // of the waiting commands that are in the log

	ctx     context.Context
	cancel  context.CancelCauseFunc
	running sync.WaitGroup
}

type commandID [16]byte

type waiter struct {
	index  uint64
	answer chan answer
}

type answer struct {
	result any
	err    error
}

// Open starts a member, with what it has on disk.
func Open(config Config) (*Group, error) {
	if config.Tick == 0 {
		config.Tick = defaultTick
	}
	if config.KeptEntries == 0 {
		config.KeptEntries = defaultKeptEntries
	}
	g := &Group{
		config: config, peers: map[uint64]chan *raftpb.Message{},
		actions: make(chan func(), 256), waiting: map[commandID]*waiter{}, indexes: map[uint64]commandID{},
	}
	var err error
	if g.log, err = openLog(filepath.Join(config.Directory, "log")); err != nil {
		return nil, err
	}
	if err := g.begin(); err != nil {
		_ = g.log.close()
		return nil, err
	}
	g.ctx, g.cancel = context.WithCancelCause(context.Background())
	g.running.Go(g.run)
	g.running.Go(g.apply)
	return g, nil
}

func (g *Group) begin() error {
	if g.log.isEmpty() && len(g.config.Founders) != 0 {
		if err := g.log.start(g.config.Founders); err != nil {
			return err
		}
	}
	_, members, err := g.log.InitialState()
	if err != nil {
		return err
	}
	g.members.Store(members)
	first, err := g.log.FirstIndex()
	if err != nil {
		return err
	}
	if err := g.finishRestore(first - 1); err != nil {
		return err
	}
	if applied := g.config.Machine.Applied(); applied < g.log.needed {
		return behind(applied, g.log.needed)
	}
	g.applier = applier{wake: make(chan struct{}, 1), applied: first - 1, members: members}
	g.applied.Store(first - 1)
	g.log.snapshot = g.snapshot
	if err := g.noteLast(); err != nil {
		return err
	}
	g.node, err = raft.NewRawNode(&raft.Config{
		ID: g.config.ID, Storage: g.log, ElectionTick: electionTicks, HeartbeatTick: 1,
		MaxSizePerMsg: 1 << 20, MaxInflightMsgs: 128, CheckQuorum: true, PreVote: true,
		DisableProposalForwarding: true, StepDownOnRemoval: true,
		Logger: &raft.DefaultLogger{Logger: log.New(io.Discard, "", 0)},
	})
	return err
}

// Close stops the member. The others go on without it.
func (g *Group) Close() error {
	g.cancel(errClosed)
	g.running.Wait()
	return g.log.close()
}

// Done is closed when the member stops, and Err tells why.
func (g *Group) Done() <-chan struct{} { return g.ctx.Done() }

func (g *Group) Err() error { return context.Cause(g.ctx) }

// Leader returns the number of the current leader, or 0.
func (g *Group) Leader() uint64 { return g.leader.Load() }

// Members returns the members that this server knows.
func (g *Group) Members() map[uint64]Role {
	members := map[uint64]Role{}
	state := g.members.Load()
	for _, id := range state.GetVoters() {
		members[id] = Primary
	}
	for _, id := range state.GetLearners() {
		members[id] = Secondary
	}
	return members
}

// Receive takes a message of another member.
func (g *Group) Receive(message *raftpb.Message) {
	_ = g.do(g.ctx, func() {
		if g.paused {
			return
		}
		if message.GetFrom() == g.lead {
			g.heard.Store(time.Now().UnixNano())
		}
		_ = g.node.Step(message)
	})
}

// Pause lets a secondary stay as it is until it goes on. It returns when the
// state machine has the last change before the pause. What the secondary misses
// does not need memory here: the leader sends it afterwards. Without the
// messages of a primary, the group could lose its majority.
func (g *Group) Pause(ctx context.Context, pause bool) error {
	still := make(chan struct{})
	if err := g.do(ctx, func() {
		g.paused = pause
		g.applier.add(task{reached: still})
	}); err != nil {
		return err
	}
	select {
	case <-still:
		return nil
	case <-g.ctx.Done():
		return g.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

// do runs an action in the goroutine of run. It does not wait for its end.
func (g *Group) do(ctx context.Context, action func()) error {
	select {
	case g.actions <- action:
		return nil
	case <-g.ctx.Done():
		return g.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Propose gives a command to the group and waits until this server has applied
// it. After an error that is not ErrLost or a *NotLeaderError, the command can
// still be applied.
func (g *Group) Propose(ctx context.Context, command []byte) (result any, err error) {
	g.counters.proposed.Add(1)
	defer func() { g.counters.answered(err) }()
	var id commandID
	_, _ = rand.Read(id[:]) // never fails
	w := &waiter{answer: make(chan answer, 1)}
	g.mu.Lock()
	g.waiting[id] = w
	g.mu.Unlock()
	defer g.forget(id)
	data := append(id[:len(id):len(id)], command...)
	err = g.do(ctx, func() {
		if g.node.BasicStatus().RaftState != raft.StateLeader || g.node.Propose(data) != nil {
			leader := g.Leader()
			if leader == g.config.ID {
				leader = 0 // it is about to change
			}
			g.answer(id, nil, &NotLeaderError{leader})
		}
	})
	if err != nil {
		return nil, err
	}
	select {
	case a := <-w.answer:
		return a.result, a.err
	case <-g.ctx.Done():
		return nil, fmt.Errorf("%w: %w", ErrUnknown, g.Err())
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Confirm proposes an entry that changes nothing. It returns its number, which
// tells that the group can confirm commands.
func (g *Group) Confirm(ctx context.Context) (uint64, error) {
	result, err := g.Propose(ctx, nil)
	index, _ := result.(uint64)
	return index, err
}

// Applied returns the number of the last entry that the state machine has got.
func (g *Group) Applied() uint64 { return g.applied.Load() }

// Term returns the number of the last election that this server knows.
func (g *Group) Term() uint64 { return g.term.Load() }

func (g *Group) forget(id commandID) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if w := g.waiting[id]; w != nil {
		delete(g.indexes, w.index)
		delete(g.waiting, id)
	}
}

func (g *Group) answer(id commandID, result any, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if w := g.waiting[id]; w != nil {
		select {
		case w.answer <- answer{result, err}:
		default: // it has one
		}
	}
}

// SetMember gives a server another role in the group, and waits until it has
// it. Only the leader can do that. A new primary first has to catch up, as it
// would otherwise hold up the confirmation of writes.
func (g *Group) SetMember(ctx context.Context, id uint64, role Role) error {
	wanted := uint64(0) // the entry that a new primary must have
	for {
		current := g.Members()[id]
		if current == role {
			return nil
		}
		failure := make(chan error, 1)
		err := g.do(ctx, func() {
			status := g.node.BasicStatus()
			if status.RaftState != raft.StateLeader {
				failure <- &NotLeaderError{g.Leader()}
				return
			}
			change := raftpb.ConfChangeRemoveNode
			switch {
			case role == Secondary, role == Primary && current == Removed:
				change = raftpb.ConfChangeAddLearnerNode
			case role == Primary:
				if wanted == 0 {
					wanted = status.GetCommit()
				}
				if g.matched(id) < wanted {
					failure <- nil
					return
				}
				change = raftpb.ConfChangeAddNode
			}
			_ = g.node.ProposeConfChange(&raftpb.ConfChange{Type: &change, NodeId: &id}) // is tried again
			failure <- nil
		})
		if err != nil {
			return err
		}
		select {
		case err := <-failure:
			if err != nil {
				return err
			}
		case <-g.ctx.Done():
			return g.Err()
		}
		if err := g.pause(ctx); err != nil {
			return err
		}
	}
}

func (g *Group) matched(id uint64) uint64 {
	var match uint64
	g.node.WithProgress(func(member uint64, _ raft.ProgressType, progress tracker.Progress) {
		if member == id {
			match = progress.Match
		}
	})
	return match
}

func (g *Group) pause(ctx context.Context) error {
	select {
	case <-time.After(g.config.Tick):
		return nil
	case <-g.ctx.Done():
		return g.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

// speedWindow is the time over which CommandsPerSecond is an average.
const speedWindow = 5 * time.Second

// CommandsPerSecond returns how many entries the state machine got in a second,
// on average, in the last complete window.
func (g *Group) CommandsPerSecond() float64 { return math.Float64frombits(g.speed.Load()) }

// SinceLeader returns how long ago the leader sent its last message. It is 0 if
// this member leads, and not known if there is no leader.
func (g *Group) SinceLeader() (since time.Duration, known bool) {
	switch leader, heard := g.Leader(), g.heard.Load(); {
	case leader == g.config.ID:
		return 0, true
	case leader == 0 || heard == 0:
		return 0, false
	default:
		return time.Since(time.Unix(0, heard)), true
	}
}

// TransferLeadership makes another primary the leader and waits for that.
func (g *Group) TransferLeadership(ctx context.Context, id uint64) error {
	for g.Leader() != id {
		if leader := g.Leader(); leader != g.config.ID && leader != 0 {
			return &NotLeaderError{leader}
		}
		if err := g.do(ctx, func() { g.node.TransferLeader(id) }); err != nil {
			return err
		}
		if err := g.pause(ctx); err != nil {
			return err
		}
	}
	return nil
}

// run is the only goroutine that uses the Raft node.
func (g *Group) run() {
	defer func() {
		if failure := recover(); failure != nil {
			// The library panics if the log contradicts the other members.
			g.cancel(fmt.Errorf("consensus: %v", failure))
		}
	}()
	ticker := time.NewTicker(g.config.Tick)
	defer ticker.Stop()
	window, before := time.Now(), g.Applied()
	for {
		select {
		case <-g.ctx.Done():
			return
		case now := <-ticker.C:
			g.node.Tick()
			if passed := now.Sub(window); passed >= speedWindow {
				applied := g.Applied()
				g.speed.Store(math.Float64bits(float64(applied-before) / passed.Seconds()))
				window, before = now, applied
			}
			if voters := g.members.Load().GetVoters(); g.lead == 0 && len(voters) == 1 && voters[0] == g.config.ID {
				_ = g.node.Campaign() // nobody else can be the leader
			}
		case action := <-g.actions:
			action()
			for range len(g.actions) { // one write to the disk for all
				(<-g.actions)()
			}
		}
		for g.node.HasReady() {
			ready := g.node.Ready()
			if err := g.handle(ready); err != nil {
				g.cancel(err)
				return
			}
			g.node.Advance(ready)
		}
	}
}

func (g *Group) handle(ready raft.Ready) error {
	if ready.SoftState != nil {
		g.counters.enters(ready.RaftState)
		g.lead = ready.Lead
		g.announceLeader()
	}
	restore := !raft.IsEmptySnap(ready.Snapshot)
	if restore {
		if err := g.prepareRestore(ready.Snapshot); err != nil {
			return err
		}
	}
	if err := g.log.save(ready); err != nil {
		return err
	}
	if err := g.noteLast(); err != nil {
		return err
	}
	g.findCommands(ready.Entries)
	for _, message := range ready.Messages {
		g.send(message)
	}
	if restore {
		g.members.Store(ready.Snapshot.GetMetadata().GetConfState())
		g.applier.add(task{restore: ready.Snapshot})
	}
	tasks := make([]task, 0, len(ready.CommittedEntries))
	for _, entry := range ready.CommittedEntries {
		next := task{index: entry.GetIndex(), data: entry.GetData()}
		if entry.GetType() != raftpb.EntryNormal {
			change := new(raftpb.ConfChange)
			if err := proto.Unmarshal(entry.GetData(), change); err != nil {
				return fmt.Errorf("consensus: read a change of the members: %w", err)
			}
			next.data, next.members = nil, g.node.ApplyConfChange(change)
			g.members.Store(next.members)
		}
		g.settled = entry.GetTerm()
		tasks = append(tasks, next)
	}
	g.applier.add(tasks...)
	g.announceLeader()
	return nil
}

func (g *Group) announceLeader() {
	leader := g.lead
	if leader == g.config.ID && g.settled != g.node.BasicStatus().GetTerm() {
		leader = 0
	}
	g.leader.Store(leader)
}

// findCommands notes which entries have the commands that wait. A command that
// has no entry was replaced before it was stored. It can have been sent.
func (g *Group) findCommands(entries []*raftpb.Entry) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, entry := range entries {
		if id, _, ok := splitCommand(entry.GetData()); ok && entry.GetType() == raftpb.EntryNormal {
			if w := g.waiting[id]; w != nil {
				w.index = entry.GetIndex()
				g.indexes[w.index] = id
			}
		}
	}
}

func splitCommand(data []byte) (id commandID, command []byte, ok bool) {
	if len(data) < len(id) {
		return id, nil, false
	}
	return commandID(data), data[len(id):], true
}

// send gives a message to the goroutine of its receiver. If that is too slow,
// the message is lost, and Raft sends it again.
func (g *Group) send(message *raftpb.Message) {
	to := message.GetTo()
	if message.GetType() == raftpb.MsgSnap {
		// It can take long, and must not hold up the signs of life.
		g.running.Go(func() {
			status := raft.SnapshotFinish
			if g.config.Network.Send(g.ctx, message) != nil {
				status = raft.SnapshotFailure
			}
			_ = g.do(g.ctx, func() { g.node.ReportSnapshot(to, status) })
		})
		return
	}
	queue := g.peers[to]
	if queue == nil {
		queue = make(chan *raftpb.Message, queuedMessages)
		g.peers[to] = queue
		g.running.Go(func() { g.sendAll(to, queue) })
	}
	select {
	case queue <- message:
	default:
		g.node.ReportUnreachable(to)
	}
}

func (g *Group) sendAll(to uint64, queue chan *raftpb.Message) {
	for {
		select {
		case <-g.ctx.Done():
			return
		case message := <-queue:
			if g.config.Network.Send(g.ctx, message) != nil {
				_ = g.do(g.ctx, func() { g.node.ReportUnreachable(to) })
			}
		}
	}
}

// snapshot is called by Raft for a member that needs entries that the log does
// not have any more. It asks for the state, and Raft asks again later.
func (g *Group) snapshot() (*raftpb.Snapshot, error) {
	if taken := g.captured; taken != nil {
		g.captured = nil
		if first, err := g.log.FirstIndex(); err != nil || taken.GetMetadata().GetIndex() >= first-1 {
			return taken, err
		}
	}
	if !g.capture {
		g.capture = true
		g.applier.add(task{capture: true})
	}
	return nil, raft.ErrSnapshotTemporarilyUnavailable
}

// captureState encodes the state for snapshot.
func (g *Group) captureState(index uint64, members *raftpb.ConfState) {
	encode := g.config.Machine.Snapshot()
	g.running.Go(func() {
		data, err := encode()
		if err != nil {
			g.cancel(fmt.Errorf("consensus: take the state: %w", err))
			return
		}
		_ = g.do(g.ctx, func() {
			g.capture = false
			// If the entry is forgotten by now, Raft asks for a new state.
			if term, err := g.log.Term(index); err == nil {
				g.captured = &raftpb.Snapshot{Data: data, Metadata: &raftpb.SnapshotMetadata{
					Index: &index, Term: &term, ConfState: members,
				}}
			}
		})
	})
}

// The state from another server is in a file until the database has it, as the
// log begins after it.
func (g *Group) stateFile() string { return filepath.Join(g.config.Directory, "state") }

func (g *Group) prepareRestore(snapshot *raftpb.Snapshot) error {
	data, err := proto.Marshal(snapshot)
	if err == nil {
		err = storage.ReplaceFile(g.stateFile(), data)
	}
	if err != nil {
		return fmt.Errorf("consensus: store the state: %w", err)
	}
	return nil
}

// finishRestore does what a crash has interrupted. The log begins after the
// entry base.
func (g *Group) finishRestore(base uint64) error {
	data, err := os.ReadFile(g.stateFile())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	snapshot := new(raftpb.Snapshot)
	if err := proto.Unmarshal(data, snapshot); err != nil {
		return fmt.Errorf("consensus: read the state: %w", err)
	}
	if index := snapshot.GetMetadata().GetIndex(); index > base || index <= g.config.Machine.Applied() {
		return storage.RemoveFile(g.stateFile()) // the log does not need it
	}
	return g.restore(snapshot)
}

func (g *Group) restore(snapshot *raftpb.Snapshot) error {
	if err := g.config.Machine.Restore(snapshot.GetMetadata().GetIndex(), snapshot.GetData()); err != nil {
		return fmt.Errorf("consensus: replace the state: %w", err)
	}
	return storage.RemoveFile(g.stateFile())
}

// applier gives the confirmed entries to the state machine, so that a slow
// command does not stop the signs of life.
type applier struct {
	mu    sync.Mutex
	tasks []task
	wake  chan struct{}

	// Only the goroutine of apply uses the rest.
	applied     uint64
	members     *raftpb.ConfState
	wanted      bool  // somebody waits for the state
	mark        *mark // the log can forget what is before it
	sinceMark   int
	bytesInMark int
}

type mark struct {
	index   uint64
	needed  uint64
	members *raftpb.ConfState
}

// task is an entry, a new state, or the wish for the current state.
type task struct {
	index   uint64
	data    []byte
	members *raftpb.ConfState // after the entry, if it changes them
	restore *raftpb.Snapshot
	capture bool
	reached chan struct{} // to close when it is the turn of the task
}

func (a *applier) add(tasks ...task) {
	if len(tasks) == 0 {
		return
	}
	a.mu.Lock()
	a.tasks = append(a.tasks, tasks...)
	a.mu.Unlock()
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

func (a *applier) take() []task {
	a.mu.Lock()
	defer a.mu.Unlock()
	tasks := a.tasks
	a.tasks = nil
	return tasks
}

func (g *Group) apply() {
	a := &g.applier
	for {
		select {
		case <-g.ctx.Done():
			return
		case <-a.wake:
		}
		for _, next := range a.take() {
			if g.ctx.Err() != nil {
				return
			}
			var err error
			switch {
			case next.reached != nil:
				close(next.reached)
			case next.capture:
				a.wanted = true
			case next.restore != nil:
				err = g.applyState(next.restore)
			default:
				err = g.applyEntry(next)
			}
			if err != nil {
				g.cancel(err)
				return
			}
			// After a start, the machine already has entries that come now.
			if a.wanted && a.applied >= g.config.Machine.Applied() {
				a.wanted = false
				g.captureState(a.applied, a.members)
			}
		}
	}
}

func (g *Group) applyState(snapshot *raftpb.Snapshot) error {
	a := &g.applier
	if err := g.restore(snapshot); err != nil {
		return err
	}
	a.applied, a.members = snapshot.GetMetadata().GetIndex(), snapshot.GetMetadata().GetConfState()
	g.applied.Store(a.applied)
	a.mark, a.sinceMark, a.bytesInMark = nil, 0, 0
	// The state can have commands that wait here, or others in their place.
	g.mu.Lock()
	var passed []commandID
	for index, id := range g.indexes {
		if index <= a.applied {
			passed = append(passed, id)
		}
	}
	g.mu.Unlock()
	for _, id := range passed {
		g.answer(id, nil, ErrUnknown)
	}
	return nil
}

func (g *Group) applyEntry(entry task) error {
	a := &g.applier
	id, command, ok := splitCommand(entry.data)
	var result any
	if ok && len(command) == 0 {
		result = entry.index // of Confirm
	} else if ok && entry.index > g.config.Machine.Applied() {
		var err error
		if result, err = g.config.Machine.Apply(entry.index, command); err != nil {
			return fmt.Errorf("consensus: apply entry %d: %w", entry.index, err)
		}
	}
	g.mu.Lock()
	waiting, expected := g.indexes[entry.index]
	g.mu.Unlock()
	if expected && waiting != id {
		g.answer(waiting, nil, ErrLost)
	}
	if ok {
		g.answer(id, result, nil)
	}
	a.applied = entry.index
	g.applied.Store(a.applied)
	if entry.members != nil {
		a.members = entry.members
	}
	a.sinceMark++
	a.bytesInMark += len(entry.data)
	if a.sinceMark < g.config.KeptEntries && a.bytesInMark < keptBytes {
		return nil
	}
	if old := a.mark; old != nil {
		err := g.do(g.ctx, func() {
			if err := g.log.compact(old.index, old.needed, old.members); err != nil {
				g.cancel(err)
			}
		})
		if err != nil {
			return err
		}
	}
	a.mark, a.sinceMark, a.bytesInMark = &mark{a.applied, g.config.Machine.Applied(), a.members}, 0, 0
	return nil
}
