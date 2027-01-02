package boltserver

import (
	"bufio"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/bolt"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestLargeMessages(t *testing.T) {
	uri, stop := startServer(t)
	defer stop()
	session := newDriver(t, uri).NewSession(neo4j.SessionConfig{})
	defer session.Close()
	const size = 20 << 20
	record, err := neo4j.Single(session.Run("RETURN size($text) AS size, $text AS text", map[string]any{"text": strings.Repeat("x", size)}))
	if err != nil {
		t.Fatal(err)
	}
	if text, _ := record.Values[1].(string); record.Values[0] != int64(size) || len(text) != size {
		t.Errorf("size %v, %d characters came back", record.Values[0], len(text))
	}
}

// Somebody who is not logged in cannot make the server keep much data.
func TestLargeMessagesNeedALogin(t *testing.T) {
	for _, size := range []int{1 << 20, 20 << 20} {
		client := connectBolt(t, newProtocolServer(t), 4)
		client.expect(msgSuccess, msgHello, map[string]any{"user_agent": "test/1"})
		packer := bolt.NewPacker()
		packer.PackStructStart(msgLogon, 1)
		bolt.EncodeValue(packer, map[string]any{"scheme": "none", "extra": strings.Repeat("x", size)})
		_ = bolt.WriteMessage(bufio.NewWriter(client.conn), packer.Bytes()) // the server can close the connection meanwhile
		answer, _ := bolt.ReadMessage(client.reader)
		if large := size > 8<<20; isMessage(answer, msgSuccess) == large {
			t.Errorf("LOGON with %d bytes: answer %x", size, answer)
		}
	}
}
