package consensus

import (
	"context"
	"fmt"
	"testing"
)

func TestCommandsAfterAnother(t *testing.T) {
	c := newTestCluster(t)
	c.limit = 5
	g := c.start(1, 1)
	ctx := context.Background()
	// after returns the texts of all commands after one, in several answers.
	after := func(index uint64, maxBytes int) (texts []string, kept bool) {
		t.Helper()
		for {
			commands, more, kept, err := g.After(ctx, index, maxBytes)
			must(t, err)
			for _, command := range commands {
				texts, index = append(texts, string(command.Data)), command.Index
			}
			if !kept || !more {
				return texts, kept
			}
		}
	}
	c.write("a", "b", "c")
	for _, maxBytes := range []int{1, 1000} {
		if texts, kept := after(0, maxBytes); fmt.Sprint(texts) != "[a b c]" || !kept {
			t.Errorf("from the beginning: %v, %t", texts, kept)
		}
	}
	index := c.books[1].Applied()
	c.write("d")
	if texts, kept := after(index, 1000); fmt.Sprint(texts) != "[d]" || !kept {
		t.Errorf("after c: %v, %t", texts, kept)
	}
	// The last change of the database counts, even if the log has forgotten
	// refused commands after it.
	index = c.books[1].Applied()
	c.books[1].setRefuse(true)
	for i := range 30 {
		c.write(fmt.Sprint("refused ", i))
	}
	if _, kept := after(0, 1000); kept {
		t.Error("the log has all commands from the beginning")
	}
	if _, kept := after(index, 1000); !kept {
		t.Error("the log has forgotten a change")
	}
	if texts, kept := after(g.Applied(), 1000); len(texts) != 0 || !kept {
		t.Errorf("after the last one: %v, %t", texts, kept)
	}
}
