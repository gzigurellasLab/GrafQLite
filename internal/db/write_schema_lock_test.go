package db

import (
	"testing"
	"time"
)

// A schema command that waits for a running write must not stop that write.
func TestWritesAndSchemaCommandsDoNotBlockEachOther(t *testing.T) {
	for name, write := range map[string]string{
		"write":        "UNWIND range(1, 20) AS i CREATE (:Item {n: i})",
		"transactions": "UNWIND range(1, 20) AS i CALL (i) { CREATE (:Item {n: i}) } IN TRANSACTIONS OF 10 ROWS",
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			const rounds = 100
			finished := make(chan error, 2)
			run := func(queries ...string) {
				for range rounds {
					for _, query := range queries {
						if _, err := d.Query(query); err != nil {
							finished <- err
							return
						}
					}
				}
				finished <- nil
			}
			go run(write)
			go run("CREATE CONSTRAINT c FOR (n:Other) REQUIRE n.k IS UNIQUE", "DROP CONSTRAINT c")
			timeout := time.After(30 * time.Second)
			for range 2 {
				select {
				case err := <-finished:
					if err != nil {
						t.Fatal(err)
					}
				case <-timeout:
					t.Fatal("the write and the schema command wait for each other")
				}
			}
		})
	}
}
