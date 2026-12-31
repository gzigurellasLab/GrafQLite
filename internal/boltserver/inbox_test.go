package boltserver

import (
	"bufio"
	"net"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/bolt"
)

func (c *boltClient) send(tag byte, fields ...any) {
	c.t.Helper()
	packer := bolt.NewPacker()
	packer.PackStructStart(tag, len(fields))
	for _, field := range fields {
		bolt.EncodeValue(packer, field)
	}
	if err := bolt.WriteMessage(bufio.NewWriter(c.conn), packer.Bytes()); err != nil {
		c.t.Fatal(err)
	}
}

func (c *boltClient) wantAnswers(tags ...byte) {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	for i, want := range tags {
		message, err := bolt.ReadMessage(c.reader)
		if err != nil || message[1] != want {
			c.t.Fatalf("answer %d: %x, %v; want 0x%02X", i, message, err, want)
		}
	}
	_ = c.conn.SetReadDeadline(time.Time{})
}

func waitForQueries(t *testing.T, server *Server, want int) {
	t.Helper()
	running := 0
	for range 1000 {
		running = 0
		server.connectionsMu.RLock()
		for _, state := range server.connectionStates {
			if state.queryCancel.Load() != nil {
				running++
			}
		}
		server.connectionsMu.RUnlock()
		if running == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%d queries run, want %d", running, want)
}

func TestResetStopsTheQuery(t *testing.T) {
	server := newProtocolServer(t)
	client := dialBolt(t, server)
	none, all := map[string]any{}, map[string]any{"n": int64(-1)}
	client.send(msgRun, endlessQuery, none, none)
	client.send(msgPullAll, all)
	waitForQueries(t, server, 1)
	client.send(msgReset)
	client.wantAnswers(msgIgnored, msgIgnored, msgSuccess)

	client.expect(msgSuccess, msgBegin, none)
	client.run(msgSuccess, "CREATE (:Lost)")
	client.expect(msgSuccess, msgPullAll, all)
	client.send(msgRun, endlessQuery, none, none)
	waitForQueries(t, server, 1)
	client.send(msgReset)
	client.wantAnswers(msgIgnored, msgSuccess)

	client.run(msgSuccess, "MATCH (n:Lost) RETURN count(n)")
	if answer := client.expect(msgSuccess, msgPullAll, all); answer.records[0][0] != int64(0) {
		t.Errorf("the transaction was not rolled back: %v", answer.records)
	}
}

func TestQueryStopsWhenItsClientIsGone(t *testing.T) {
	server := newProtocolServer(t)
	for name, leave := range map[string]func(*boltClient){
		"closed":      func(client *boltClient) { client.conn.Close() },
		"half closed": func(client *boltClient) { _ = client.conn.(*net.TCPConn).CloseWrite() },
		"goodbye":     func(client *boltClient) { client.send(msgGoodbye) },
	} {
		client := dialBolt(t, server)
		client.send(msgRun, endlessQuery, map[string]any{}, map[string]any{})
		waitForQueries(t, server, 1)
		started := time.Now()
		leave(client)
		waitForQueries(t, server, 0)
		if took := time.Since(started); took > 5*time.Second {
			t.Errorf("%s: the query ran for %s", name, took)
		}
	}
}

func TestInboxHoldsSomeMessages(t *testing.T) {
	box := newInbox()
	added := make(chan int)
	go func() {
		count := 0
		for box.add(make([]byte, maxWaitingBytes/4)) {
			count++
		}
		added <- count
	}()
	for range 20 {
		if message := box.next(); len(message) != maxWaitingBytes/4 {
			t.Fatalf("a message of %d bytes", len(message))
		}
	}
	box.close()
	if count := <-added; count < 20 || count > 25 {
		t.Errorf("%d messages were read, want at most 5 ahead", count)
	}
	if box.next() != nil && box.next() != nil && box.next() != nil && box.next() != nil && box.next() != nil && box.next() != nil {
		t.Error("a closed inbox has more than its waiting messages")
	}
}
