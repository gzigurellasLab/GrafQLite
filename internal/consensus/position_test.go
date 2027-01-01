package consensus

import "testing"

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
