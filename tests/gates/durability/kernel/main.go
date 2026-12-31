// Command kernel writes a database and checks it again. kernel_failures.py runs
// it with failing system calls.
package main

import (
	"fmt"
	"os"
	"runtime"
	"strconv"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

const steps = 12

var stopAtFailure bool

func main() {
	// strace counts the calls of each thread.
	runtime.LockOSThread()
	run := write
	switch os.Args[1] {
	case "check":
		run = check
	case "write-until-failure":
		stopAtFailure = true
	}
	if err := run(os.Args[2]); err != nil {
		fmt.Println("error", err)
		os.Exit(1)
	}
}

// write prints a line for each step, so that check knows what was confirmed.
func write(path string) error {
	d, err := db.Open(path)
	if err != nil {
		return err
	}
	report := func(what string, step int, err error) {
		if err != nil {
			fmt.Printf("failed %s %d %v\n", what, step, err)
			if stopAtFailure {
				os.Exit(1)
			}
			return
		}
		fmt.Printf("ok %s %d\n", what, step)
	}
	query := func(what string, step int, text string) {
		_, err := d.Query(text)
		report(what, step, err)
	}
	for step := 1; step <= steps; step++ {
		query("node", step, fmt.Sprintf("CREATE (:N {k: %d, text: '%05000d'})-[:R]->(:M {k: %[1]d})", step, step))
		switch step % 4 {
		case 1:
			query("index", step, fmt.Sprintf("CREATE INDEX i%d FOR (n:N) ON (n.p%[1]d)", step))
		case 2:
			query("constraint", step, fmt.Sprintf("CREATE CONSTRAINT c%d FOR (n:N) REQUIRE n.q%[1]d IS UNIQUE", step))
		case 3:
			report("checkpoint", step, d.Checkpoint())
		}
	}
	report("close", 0, d.Close())
	return nil
}

// check prints what the database holds.
func check(path string) error {
	d, err := db.Open(path)
	if err != nil {
		return err
	}
	if err := d.CheckIntegrity(); err != nil {
		return err
	}
	for what, query := range map[string]string{
		"node":       "MATCH (n:N)-[:R]->(m:M {k: n.k}) WHERE size(n.text) = 5000 RETURN n.k",
		"index":      "SHOW INDEXES YIELD name, owningConstraint WHERE name STARTS WITH 'i' AND owningConstraint IS NULL RETURN toInteger(substring(name, 1))",
		"constraint": "SHOW CONSTRAINTS YIELD name RETURN toInteger(substring(name, 1))",
	} {
		result, err := d.Query(query)
		if err != nil {
			return err
		}
		for _, row := range result.Rows {
			fmt.Println("has", what, strconv.FormatInt(row[0].(int64), 10))
		}
	}
	// The database accepts writes, and they are there after opening it again.
	if _, err := d.Query("CREATE (:Later)"); err != nil {
		return err
	}
	if err := d.Close(); err != nil {
		return err
	}
	if d, err = db.Open(path); err != nil {
		return err
	}
	result, err := d.Query("MATCH (n:Later) RETURN count(n)")
	if err != nil {
		return err
	}
	if result.Rows[0][0] != int64(1) {
		return fmt.Errorf("a later write is lost")
	}
	return d.Close()
}
