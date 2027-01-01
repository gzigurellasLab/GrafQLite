package main

import (
	"strings"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestMoreAddressesForClients(t *testing.T) {
	first, second := freeAddress(t), freeAddress(t)
	server := startAlone(t, "server.bolt.additional_listen_addresses="+first+", "+second)
	server.waitFor("neo4j", "RETURN 1 AS n", int64(1))
	client := neo4j.BasicAuth("neo4j", "secret-of-all", "")
	for _, address := range []string{"localhost:" + server.ports[0], first, second} {
		driver, err := neo4j.NewDriverWithContext("bolt://"+address, client)
		if err != nil {
			t.Fatal(err)
		}
		if err := driver.VerifyAuthentication(t.Context(), nil); err != nil {
			t.Errorf("%s: %v", address, err)
		}
		_ = driver.Close(t.Context())
	}
}

func TestMoreAddressesNeedUsers(t *testing.T) {
	output, err := gqlCommand("serve-root", t.TempDir(), "--port", "0", "--setting", "server.bolt.additional_listen_addresses=0.0.0.0:0").CombinedOutput()
	if err == nil || !strings.Contains(string(output), `refusing unauthenticated non-loopback Bolt bind "0.0.0.0"`) {
		t.Errorf("got %v: %s", err, output)
	}
}
