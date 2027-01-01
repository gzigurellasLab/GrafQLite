package consensus

import (
	"context"
	"testing"
	"time"
)

func TestReplayOfALogWithoutItsGroup(t *testing.T) {
	c := newTestCluster(t, 1, 2, 3)
	c.write("a", "b", "c")
	c.wantText("a b c", 1, 2, 3)
	leader := c.leader()
	other := leader%3 + 1
	waitFor := c.group(leader).Last()
	c.eventually("the same end", func() bool { return c.group(other).Last() == waitFor })
	for id := range uint64(3) {
		c.stop(id + 1)
	}
	if last, err := LastOf(c.dirs[other]); err != nil || last != waitFor {
		t.Errorf("end %v, %v, want %v", last, err, waitFor)
	}
	// A server that has the entries, but has not heard that they are confirmed.
	late := &book{}
	must(t, Replay(c.dirs[other], late))
	if late.text() != "a b c" {
		t.Errorf("got %q", late.text())
	}
	index := late.Applied()
	must(t, Replay(c.dirs[other], late)) // does nothing
	if late.text() != "a b c" || late.Applied() != index {
		t.Errorf("got %q", late.text())
	}
}

func TestConfirmWithoutACommand(t *testing.T) {
	c := newTestCluster(t, 1, 2, 3)
	c.write("a")
	leader := c.leader()
	index, err := c.group(leader).Confirm(t.Context())
	if last := c.group(leader).Last(); err != nil || index == 0 || index > last.Index {
		t.Fatalf("confirmed %d, %v, and the log ends at %v", index, err, last)
	}
	for id := range uint64(3) {
		c.eventually("the entry", func() bool { return c.group(id+1).Applied() >= index })
	}
	c.write("b")
	c.wantText("a b", 1, 2, 3)
	if term := c.group(leader).Term(); term != c.group(leader).Last().Term {
		t.Errorf("term %d", term)
	}
	c.disconnect(true, leader)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := c.group(leader).Confirm(ctx); err == nil {
		t.Error("confirmed without the others")
	}
}

func TestPauseOfASecondary(t *testing.T) {
	c := newTestCluster(t, 1)
	c.limit = 3      // so that it needs a whole state afterwards
	c.write("start") // there is a leader
	c.start(2)
	must(t, c.group(1).SetMember(t.Context(), 2, Secondary))
	c.write("a")
	c.wantText("start a", 1, 2)
	must(t, c.group(2).Pause(t.Context(), true))
	c.write("b", "c", "d", "e", "f", "g", "h")
	c.wantText("start a b c d e f g h", 1)
	time.Sleep(100 * time.Millisecond)
	c.wantText("start a", 2)
	must(t, c.group(2).Pause(t.Context(), false))
	c.write("i")
	c.wantText("start a b c d e f g h i", 1, 2)
}
