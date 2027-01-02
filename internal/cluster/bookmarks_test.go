package cluster

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/gzigurellasLab/GrafQLite/internal/bolt"
)

// after runs a query on one server after what the bookmarks stand for, and
// returns its first value and the new bookmarks.
func (s *testServers) after(i int, database, query string, bookmarks neo4j.Bookmarks) (any, neo4j.Bookmarks, error) {
	s.t.Helper()
	driver, err := neo4j.NewDriverWithContext("bolt://"+s.addresses[i].Bolt, neo4j.NoAuth())
	if err != nil {
		s.t.Fatal(err)
	}
	ctx := context.Background()
	defer func() { _ = driver.Close(ctx) }()
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database, Bookmarks: bookmarks})
	defer func() { _ = session.Close(ctx) }()
	result, err := session.Run(ctx, query, nil)
	if err != nil {
		return nil, nil, err
	}
	records, err := result.Collect(ctx)
	if err != nil || len(records) == 0 {
		return nil, session.LastBookmarks(), err
	}
	return records[0].Values[0], session.LastBookmarks(), nil
}

// later returns the bookmark of a change that is still to come.
func later(t *testing.T, bookmarks neo4j.Bookmarks, changes int64) neo4j.Bookmarks {
	t.Helper()
	if len(bookmarks) != 1 {
		t.Fatalf("bookmarks: %q", bookmarks)
	}
	bookmark, err := bolt.ParseBookmark(bookmarks[0])
	if err != nil || len(bookmark) != 1 {
		t.Fatalf("bookmark %v: %v", bookmark, err)
	}
	for database := range bookmark {
		bookmark[database] += changes
	}
	return neo4j.Bookmarks{bookmark.String()}
}

// A client sees on every server what it has written on another one.
func TestBookmarksInACluster(t *testing.T) {
	s := newTestClusterWithClients(t, 3)
	change := func(database, query string) neo4j.Bookmarks {
		t.Helper()
		var bookmarks neo4j.Bookmarks
		waitUntil(t, "server for writes", func() bool {
			for i := range s.nodes {
				if _, got, err := s.after(i, database, query, nil); err == nil {
					bookmarks = got
					return true
				}
			}
			return false
		})
		return bookmarks
	}
	// wantAll asks all servers before the change is there. The servers can make
	// changes of their own, so the bookmark is a few changes later.
	const more = 5
	wantAll := func(database, query string, bookmarks neo4j.Bookmarks, want any, do func()) {
		t.Helper()
		failures := make(chan error)
		for i := range s.nodes {
			go func() {
				got, _, err := s.after(i, database, query, bookmarks)
				if err == nil && got != want {
					err = fmt.Errorf("got %v, want %v", got, want)
				}
				failures <- err
			}()
		}
		time.Sleep(100 * time.Millisecond)
		do()
		for range more {
			if database == "system" {
				change(database, `CREATE OR REPLACE ALIAS other FOR DATABASE neo4j`)
			} else {
				change(database, `CREATE (:Other)`)
			}
		}
		for range s.nodes {
			if err := <-failures; err != nil {
				t.Errorf("%s: %v", query, err)
			}
		}
	}
	written := change("neo4j", `CREATE (:Movie)`)
	wantAll("neo4j", `MATCH (m:Movie) RETURN count(m)`, later(t, written, more), int64(2), func() { change("neo4j", `CREATE (:Movie)`) })
	wantAll("neo4j", `SHOW INDEXES YIELD name WHERE name = 'titles' RETURN name`, later(t, change("neo4j", `CREATE (:Other)`), more), "titles", func() {
		change("neo4j", `CREATE INDEX titles FOR (m:Movie) ON (m.title)`)
	})
	// The same holds for the catalogs, which each server has in memory.
	renamed := change("system", `CREATE ALIAS films FOR DATABASE neo4j`)
	wantAll("system", `SHOW ALIAS pictures FOR DATABASE YIELD name`, later(t, renamed, more), "pictures", func() {
		change("system", `CREATE ALIAS pictures FOR DATABASE neo4j`)
	})
	// What never comes is an error in the end.
	s.command(`CALL dbms.setConfigValue('db.transaction.bookmark_ready_timeout', '1s')`)
	defer s.command(`CALL dbms.setConfigValue('db.transaction.bookmark_ready_timeout', '')`)
	for database, bookmarks := range map[string]neo4j.Bookmarks{"neo4j": written, "system": renamed} {
		if _, _, err := s.after(0, database, `SHOW CURRENT USER`, later(t, bookmarks, 1000)); err == nil || !strings.Contains(err.Error(), "Neo.TransientError.Transaction.BookmarkTimeout") {
			t.Errorf("late bookmark of %s: %v", database, err)
		}
	}
}
