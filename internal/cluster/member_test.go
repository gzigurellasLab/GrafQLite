package cluster

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/consensus"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

const testTick = 10 * time.Millisecond

func waitUntil(t *testing.T, what string, condition func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !condition(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no %s", what)
		}
	}
}

// testCopy is a server that has one database.
type testCopy struct {
	*db.DB
	member    *member
	transport *consensus.Transport
}

func (c *testCopy) stop() {
	_ = c.member.close()
	c.transport.Close()
	_ = c.DB.Close()
}

// testCopies opens copies of one database. The first has founded the group, and
// the others are not members yet.
func testCopies(t *testing.T, count int) []*testCopy {
	t.Helper()
	listeners := make([]net.Listener, count)
	for i := range listeners {
		var err error
		if listeners[i], err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			t.Fatal(err)
		}
	}
	var copies []*testCopy
	for i, listener := range listeners {
		transport := consensus.NewTransport(consensus.TransportConfig{Resolve: func(_ string, id uint64) (string, error) {
			return listeners[id-1].Addr().String(), nil
		}})
		go func() { _ = transport.Serve(listener) }()
		root := t.TempDir()
		database, err := db.OpenSingleFile(filepath.Join(root, "copy.gqlite"))
		if err != nil {
			t.Fatal(err)
		}
		m, err := openMember(memberConfig{
			ctx: t.Context(), transport: transport, name: "movies", number: uint64(i + 1), founder: i == 0,
			directory: filepath.Join(root, "log"), tick: testTick, timeout: time.Second,
		}, database.Replicate)
		if err != nil {
			t.Fatal(err)
		}
		c := &testCopy{DB: database, member: m, transport: transport}
		t.Cleanup(c.stop)
		copies = append(copies, c)
	}
	return copies
}

func (c *testCopy) count(t *testing.T) string {
	t.Helper()
	result, err := c.Query(`MATCH (n) RETURN count(n) AS count`)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprint(result.Rows)
}

func codeOf(err error) string {
	var command *db.CommandError
	if errors.As(err, &command) {
		return command.Code
	}
	return fmt.Sprint(err)
}

func TestMembersHaveTheSameDatabase(t *testing.T) {
	c := testCopies(t, 3)
	waitUntil(t, "leader", c[0].member.leads)
	if _, err := c[0].Query(`CREATE (:Movie), (:Movie)`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	for id := uint64(2); id <= 3; id++ {
		if err := c[0].member.group.Load().SetMember(ctx, id, consensus.Primary); err != nil {
			t.Fatal(err)
		}
	}
	for _, other := range c[1:] {
		waitUntil(t, "copy of the nodes", func() bool { return other.count(t) == "[[2]]" })
		if _, err := other.Query(`CREATE (:Movie)`); codeOf(err) != "Neo.ClientError.Cluster.NotALeader" {
			t.Errorf("write to another server than the leader: %v", err)
		}
	}
	// The others go on without the leader.
	c[0].stop()
	next := c[1]
	waitUntil(t, "new leader", func() bool {
		if c[2].member.leads() {
			next = c[2]
		}
		return next.member.leads()
	})
	if _, err := next.Query(`CREATE (:Movie)`); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "write of the new leader", func() bool { return c[1].count(t) == "[[3]]" && c[2].count(t) == "[[3]]" })
}

func TestMemberWithoutMajorityReportsIt(t *testing.T) {
	c := testCopies(t, 2)
	waitUntil(t, "leader", c[0].member.leads)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := c[0].member.group.Load().SetMember(ctx, 2, consensus.Primary); err != nil {
		t.Fatal(err)
	}
	c[1].stop()
	// The first write can still find a leader, and waits for the confirmation.
	_, err := c[0].Query(`CREATE (:Movie)`)
	if code := codeOf(err); code != "Neo.TransientError.Cluster.ReplicationFailure" && code != "Neo.ClientError.Cluster.NotALeader" {
		t.Errorf("write without a majority: %v", err)
	}
	waitUntil(t, "end of the leadership", func() bool { return !c[0].member.leads() })
	if _, err := c[0].Query(`CREATE (:Movie)`); codeOf(err) != "Neo.ClientError.Cluster.NotALeader" {
		t.Errorf("write without a leader: %v", err)
	}
	if got := c[0].count(t); got != "[[0]]" {
		t.Errorf("a write that is not confirmed is visible: %s", got)
	}
}
