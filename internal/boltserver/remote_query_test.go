package boltserver

import (
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// A query on a remote alias ends with its time limit, also on the other server.
func TestTimeLimitOfQueriesOnRemoteAliases(t *testing.T) {
	connect, run := compositeServerWithDrivers(t)
	driver := connect("neo4j")
	for _, name := range []string{"far", "films.far"} {
		if got := run("system", `CREATE ALIAS `+name+` FOR DATABASE old AT 'bolt://`+driver.Target().Host+`' USER neo4j PASSWORD 'password' DRIVER {ssl_enforced: false}`); got != "" {
			t.Fatal(got)
		}
	}
	const long = `UNWIND range(1, 1000000000000) AS x WITH x WHERE x < 0 RETURN count(x)`
	limit := neo4j.WithTxTimeout(500 * time.Millisecond)
	for _, test := range []struct {
		database, query string
		explicit        bool
	}{
		{"far", long, false},
		{"far", long, true},
		{"films", `CALL () { USE films.far ` + long + ` AS found } RETURN found`, false},
		{"films", `CALL () { USE films.far ` + long + ` AS found } RETURN found`, true},
	} {
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: test.database})
		start := time.Now()
		err := func() error {
			if test.explicit {
				tx, err := session.BeginTransaction(limit)
				if err != nil {
					return err
				}
				defer func() { _ = tx.Close() }()
				result, err := tx.Run(test.query, nil)
				if err == nil {
					_, err = result.Consume()
				}
				return err
			}
			result, err := session.Run(test.query, nil, limit)
			if err == nil {
				_, err = result.Consume()
			}
			return err
		}()
		if code := codeOf(err); code != "Neo.ClientError.Transaction.TransactionTimedOutClientConfiguration" || time.Since(start) > 10*time.Second {
			t.Errorf("%s, explicit %t: %v after %s", test.database, test.explicit, err, time.Since(start))
		}
		_ = session.Close()
	}
	// The queries have ended on the other server too.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		running := run("system", `SHOW TRANSACTIONS YIELD currentQuery WHERE currentQuery CONTAINS 'range(' AND NOT currentQuery CONTAINS 'SHOW' RETURN currentQuery`)
		if running == "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("still running: %s", running)
		}
	}
}
