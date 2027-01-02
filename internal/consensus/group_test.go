package consensus

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"
)

// book is a state machine that writes commands down. It stays when its server
// stops, like a file.
type book struct {
	mu          sync.Mutex
	index       uint64
	lines       []string
	restored    int
	refuse      bool
	failRestore error
	failApply   error
}

func (b *book) Applied() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.index
}

func (b *book) Apply(index uint64, command []byte) (any, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failApply != nil {
		return nil, b.failApply
	}
	if index <= b.index {
		return nil, fmt.Errorf("entry %d comes after %d", index, b.index)
	}
	if b.refuse {
		return "refused", nil
	}
	b.index = index
	b.lines = append(b.lines, string(command))
	return len(b.lines), nil
}

func (b *book) setRefuse(refuse bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refuse = refuse
}

func (b *book) Snapshot() func() ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	lines := strings.Join(b.lines, "\n")
	return func() ([]byte, error) { return []byte(lines), nil }
}

func (b *book) Restore(index uint64, state []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failRestore != nil {
		return b.failRestore
	}
	b.index, b.lines = index, nil
	if len(state) != 0 {
		b.lines = strings.Split(string(state), "\n")
	}
	b.restored++
	return nil
}

func (b *book) text() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Join(b.lines, " ")
}

// testCluster has several servers in one process and a network that can fail.
type testCluster struct {
	t      *testing.T
	mu     sync.Mutex
	groups map[uint64]*Group
	books  map[uint64]*book
	dirs   map[uint64]string
	cut    map[uint64]bool // servers without network
	limit  int
	tcp    *tcpNetwork // instead of calls within the process
}

type testNetwork struct {
	c    *testCluster
	from uint64
}

func (n testNetwork) Send(_ context.Context, message *raftpb.Message) error {
	n.c.mu.Lock()
	target := n.c.groups[message.GetTo()]
	lost := n.c.cut[n.from] || n.c.cut[message.GetTo()]
	n.c.mu.Unlock()
	if target == nil || lost {
		return errors.New("no connection")
	}
	target.Receive(proto.Clone(message).(*raftpb.Message))
	return nil
}

func newTestCluster(t *testing.T, founders ...uint64) *testCluster {
	c := &testCluster{
		t: t, groups: map[uint64]*Group{}, books: map[uint64]*book{},
		dirs: map[uint64]string{}, cut: map[uint64]bool{}, limit: 1000,
	}
	t.Cleanup(func() {
		for id := range c.dirs {
			c.stop(id)
		}
	})
	for _, id := range founders {
		c.start(id, founders...)
	}
	return c
}

func (c *testCluster) open(id uint64, founders ...uint64) (*Group, error) {
	c.mu.Lock()
	if c.books[id] == nil {
		c.books[id], c.dirs[id] = &book{}, c.t.TempDir()
	}
	config := Config{
		ID: id, Founders: founders, Directory: c.dirs[id], Machine: c.books[id],
		Network: testNetwork{c, id}, Tick: 20 * time.Millisecond, KeptEntries: c.limit,
	}
	tcp := c.tcp
	c.mu.Unlock()
	if tcp != nil {
		return tcp.open(c, config)
	}
	return Open(config)
}

func (c *testCluster) start(id uint64, founders ...uint64) *Group {
	c.t.Helper()
	g, err := c.open(id, founders...)
	must(c.t, err)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.groups[id] = g
	return g
}

func (c *testCluster) stop(id uint64) {
	c.mu.Lock()
	g := c.groups[id]
	delete(c.groups, id)
	c.mu.Unlock()
	if g != nil {
		if c.tcp != nil {
			c.tcp.stop(id)
		}
		_ = g.Close()
	}
}

func (c *testCluster) disconnect(cut bool, ids ...uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, id := range ids {
		c.cut[id] = cut
		if c.tcp != nil {
			c.tcp.cut(id, cut)
		}
	}
}

func (c *testCluster) group(id uint64) *Group {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.groups[id]
}

func (c *testCluster) eventually(what string, done func() bool) {
	c.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			for id, b := range c.books {
				c.t.Logf("server %d: %s", id, b.text())
			}
			c.t.Fatalf("no %s", what)
		}
	}
}

// leader waits until the connected servers agree on a leader.
func (c *testCluster) leader() uint64 {
	c.t.Helper()
	var leader uint64
	c.eventually("leader", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		leader = 0
		for id, g := range c.groups {
			if c.cut[id] {
				continue
			}
			if leader == 0 {
				leader = g.Leader()
			}
			if g.Leader() != leader || c.cut[leader] || c.groups[leader] == nil {
				return false
			}
		}
		return leader != 0
	})
	return leader
}

// write proposes commands until they are confirmed.
func (c *testCluster) write(commands ...string) {
	c.t.Helper()
	for _, command := range commands {
		c.eventually("confirmation of "+command, func() bool {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, err := c.group(c.leader()).Propose(ctx, []byte(command))
			if err != nil && !errors.As(err, new(*NotLeaderError)) {
				c.t.Fatalf("propose %s: %v", command, err)
			}
			return err == nil
		})
	}
}

func (c *testCluster) wantText(want string, ids ...uint64) {
	c.t.Helper()
	for _, id := range ids {
		c.eventually(fmt.Sprintf("%q on server %d", want, id), func() bool { return c.books[id].text() == want })
	}
}

func TestServersApplyTheSameCommands(t *testing.T) {
	c := newTestCluster(t, 1, 2, 3)
	c.write("a", "b")
	c.wantText("a b", 1, 2, 3)
	leader := c.leader()
	result, err := c.group(leader).Propose(t.Context(), []byte("c"))
	if err != nil || result != 3 {
		t.Errorf("the result of the third command is %v, %v", result, err)
	}
	follower := leader%3 + 1
	_, err = c.group(follower).Propose(t.Context(), []byte("d"))
	var refused *NotLeaderError
	if !errors.As(err, &refused) || refused.Leader != leader {
		t.Errorf("a follower answers with %v, the leader is %d", err, leader)
	}
	c.wantText("a b c", 1, 2, 3)
}

func TestAnotherServerBecomesLeader(t *testing.T) {
	c := newTestCluster(t, 1, 2, 3)
	c.write("a")
	old := c.leader()
	c.stop(old)
	c.write("b")
	if leader := c.leader(); leader == old {
		t.Fatalf("the stopped server %d is still the leader", old)
	}
	c.start(old)
	c.write("c")
	c.wantText("a b c", 1, 2, 3)
}

func TestNoConfirmationWithoutMostServers(t *testing.T) {
	c := newTestCluster(t, 1, 2, 3)
	c.write("a")
	old := c.leader()
	c.disconnect(true, old)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := c.group(old).Propose(ctx, []byte("lost")); err == nil {
		t.Fatal("a server without network confirmed a command")
	}
	// A command whose caller waits gets its answer when the server is back.
	answer := make(chan error, 1)
	go func() {
		_, err := c.group(old).Propose(t.Context(), []byte("lost too"))
		answer <- err
	}()
	c.write("b")
	c.disconnect(false, old)
	c.wantText("a b", 1, 2, 3)
	select {
	case err := <-answer:
		if !errors.Is(err, ErrLost) && !errors.As(err, new(*NotLeaderError)) {
			t.Errorf("the error of a lost command is %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Error("no answer for a lost command")
	}
}

func TestServerThatIsFarBehindGetsTheWholeState(t *testing.T) {
	c := newTestCluster(t)
	c.limit = 5
	for id := range uint64(3) {
		c.start(id+1, 1, 2, 3)
	}
	c.write("0")
	behind := c.leader()%3 + 1
	c.stop(behind)
	var want []string
	for i := range 40 {
		want = append(want, fmt.Sprint(i))
	}
	c.write(want[1:]...)
	// The server stops while it replaces its state.
	c.books[behind].failRestore = errors.New("no space left")
	broken := c.start(behind)
	select {
	case <-broken.Done():
	case <-time.After(20 * time.Second):
		t.Fatal("the server runs on without the state")
	}
	if err := broken.Err(); err == nil || !strings.Contains(err.Error(), "no space left") {
		t.Errorf("the server stopped with %v", err)
	}
	c.stop(behind)
	c.books[behind].failRestore = nil
	c.disconnect(true, behind) // it has all that it needs on its disk
	c.start(behind)
	c.eventually("state after the restart", func() bool { return c.books[behind].restored == 1 })
	c.disconnect(false, behind)
	c.write("last")
	c.wantText(strings.Join(append(want, "last"), " "), 1, 2, 3)
}

// A command can change nothing, and the log forgets it all the same. But the
// database must not be older than the log.
func TestServerNoticesAnOldDatabase(t *testing.T) {
	c := newTestCluster(t)
	c.limit = 3
	c.start(1, 1)
	c.write("a", "b", "c")
	old := &book{index: c.books[1].index, lines: slices.Clone(c.books[1].lines)}
	c.books[1].setRefuse(true)
	c.write("d", "e", "f", "g", "h", "i", "j")
	c.stop(1)
	c.start(1)
	c.leader()
	c.books[1].setRefuse(false)
	c.write("k", "l", "m", "n", "o", "p", "q")
	c.stop(1)
	c.books[1] = old
	if g, err := c.open(1); err == nil {
		_ = g.Close()
		t.Error("the server starts with a database that lacks changes")
	}
}

func TestMembersChangeWhileTheGroupRuns(t *testing.T) {
	c := newTestCluster(t, 1)
	c.write("a")
	c.start(2)
	c.start(3)
	must(t, c.group(1).SetMember(t.Context(), 2, Primary))
	must(t, c.group(1).SetMember(t.Context(), 3, Secondary))
	c.wantText("a", 1, 2, 3)
	if members := c.group(1).Members(); len(members) != 3 || members[1] != Primary || members[2] != Primary || members[3] != Secondary {
		t.Errorf("members = %v", members)
	}
	// A secondary does not take part in decisions.
	c.disconnect(true, 3)
	c.write("b")
	c.disconnect(false, 3)
	c.wantText("a b", 1, 2, 3)
	must(t, c.group(c.leader()).SetMember(t.Context(), 3, Primary))
	c.stop(c.leader())
	c.write("c")
	rest := c.leader()
	for id := range uint64(3) {
		if c.group(id+1) == nil {
			must(t, c.group(rest).SetMember(t.Context(), id+1, Removed))
		}
	}
	if members := c.group(rest).Members(); len(members) != 2 {
		t.Errorf("members after a removal = %v", members)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := c.group(rest).SetMember(ctx, 9, Primary); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a server that does not answer becomes a primary: %v", err)
	}
	c.write("d") // it does not count
}

func TestLeaderHandsOver(t *testing.T) {
	c := newTestCluster(t, 1, 2, 3)
	c.write("a")
	old := c.leader()
	next := old%3 + 1
	must(t, c.group(old).TransferLeadership(t.Context(), next))
	if leader := c.leader(); leader != next {
		t.Errorf("the leader is %d, want %d", leader, next)
	}
}

// A server must not say that it leads before it knows the members again, as
// others then believe that they do not belong to the group anymore.
func TestNewLeaderKnowsTheMembers(t *testing.T) {
	c := newTestCluster(t, 1)
	c.write("a")
	c.start(2)
	must(t, c.group(1).SetMember(t.Context(), 2, Primary))
	for range 10 {
		c.stop(1)
		c.stop(2)
		groups := []*Group{c.start(1), c.start(2)}
		for led := false; !led; {
			for i, group := range groups {
				if group.Leader() == uint64(i+1) {
					led = true
					if members := group.Members(); len(members) != 2 {
						t.Fatalf("the new leader %d knows only the members %v", i+1, members)
					}
				}
			}
		}
	}
}

// After a start, the state has more entries than the server has read again from
// its log. Another server that gets this state must not apply them once more.
func TestStateOfAServerThatHasJustStarted(t *testing.T) {
	c := newTestCluster(t, 1)
	for _, text := range []string{"a", "b", "c"} {
		c.write(text)
	}
	c.stop(1)
	g := c.start(1)
	must(t, g.do(t.Context(), func() { _, _ = g.snapshot() }))
	taken := make(chan *raftpb.Snapshot, 1)
	c.eventually("the state", func() bool {
		must(t, g.do(t.Context(), func() {
			if g.captured != nil && len(taken) == 0 {
				taken <- g.captured
			}
		}))
		return len(taken) != 0
	})
	snapshot := <-taken
	if index, text := snapshot.GetMetadata().GetIndex(), string(snapshot.GetData()); index < c.books[1].Applied() || text != "a\nb\nc" {
		t.Errorf("the state %q has the index %d, and %d is the last one", text, index, c.books[1].Applied())
	}
}

func TestServerStopsWhenItCannotWrite(t *testing.T) {
	c := newTestCluster(t, 1)
	c.write("a")
	c.books[1].failApply = errors.New("disk is broken")
	if _, err := c.group(1).Propose(t.Context(), []byte("b")); err == nil || !strings.Contains(err.Error(), "disk is broken") {
		t.Errorf("the error is %v", err)
	}
	<-c.group(1).Done()
	if _, err := c.group(1).Propose(t.Context(), []byte("c")); err == nil {
		t.Error("a broken server accepts commands")
	}
}

// Whatever fails, a confirmed command is there once on all servers, a lost one
// is nowhere, and all servers have the same order.
func TestCommandsSurviveRandomFailures(t *testing.T) {
	for seed := range uint64(5) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			random := rand.New(rand.NewPCG(seed, 1))
			c := newTestCluster(t)
			c.limit = 20
			if seed >= 3 {
				c.tcp = newTCPNetwork(t, nil)
			}
			ids := []uint64{1, 2, 3, 4, 5}
			for _, id := range ids {
				c.start(id, ids...)
			}
			outcomes := map[string]error{}
			var mu sync.Mutex
			var writers sync.WaitGroup
			ctx, stop := context.WithCancel(t.Context())
			for w := range 6 {
				writers.Go(func() {
					for i := 0; ctx.Err() == nil; i++ {
						command := fmt.Sprintf("%d:%d", w, i)
						g := c.group(ids[(w+i)%len(ids)])
						if g == nil {
							continue
						}
						if leader := c.group(g.Leader()); leader != nil {
							g = leader
						}
						limited, cancel := context.WithTimeout(ctx, time.Second)
						_, err := g.Propose(limited, []byte(command))
						cancel()
						mu.Lock()
						outcomes[command] = err
						mu.Unlock()
						time.Sleep(time.Millisecond)
					}
				})
			}
			for range 25 {
				victims := []uint64{ids[random.IntN(5)], ids[random.IntN(5)]}
				if random.IntN(2) == 0 {
					c.disconnect(true, victims...)
				} else {
					c.stop(victims[0])
					c.stop(victims[1])
				}
				time.Sleep(time.Duration(random.IntN(400)) * time.Millisecond)
				c.disconnect(false, victims...)
				for _, id := range ids {
					if c.group(id) == nil {
						c.start(id)
					}
				}
				time.Sleep(time.Duration(random.IntN(200)) * time.Millisecond)
			}
			stop()
			writers.Wait()
			c.write("end")
			text := c.books[c.leader()].text()
			c.wantText(text, ids...)
			lines := strings.Fields(text)
			confirmed := 0
			for command, err := range outcomes {
				count := 0
				for _, line := range lines {
					if line == command {
						count++
					}
				}
				switch {
				case err == nil:
					confirmed++
					if count != 1 {
						t.Errorf("the confirmed command %s is there %d times", command, count)
					}
				case errors.Is(err, ErrLost), errors.As(err, new(*NotLeaderError)):
					if count != 0 {
						t.Errorf("the lost command %s is there", command)
					}
				case count > 1:
					t.Errorf("the command %s is there %d times", command, count)
				}
			}
			if confirmed < 50 {
				t.Errorf("only %d commands were confirmed", confirmed)
			}
			if !slices.ContainsFunc(ids, func(id uint64) bool { return c.books[id].restored != 0 }) {
				t.Log("no server got a whole state")
			}
		})
	}
}
