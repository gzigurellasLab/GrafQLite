package boltserver

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	bolt "github.com/gzigurellasLab/GrafQLite/internal/bolt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// systemDatabaseID is the ID Neo4j gives the system database. Without a cluster,
// GrafQLite does not number administration commands, so the transaction is
// always 1.
var systemDatabaseID = [16]byte{15: 1}

func databaseBookmark(database *db.DB) bolt.Bookmark {
	info := database.Info()
	id, err := hex.DecodeString(info.ID)
	if err != nil || len(id) != 16 {
		sum := sha256.Sum256([]byte(info.ID))
		id = sum[:16]
	}
	version, _ := database.Version()
	return bolt.Bookmark{[16]byte(id): int64(version)}
}

// requestedBookmarks reads the bookmarks in RUN or BEGIN metadata. A malformed
// request, unlike an invalid bookmark, leaves the connection usable.
func requestedBookmarks(metadata any) (bookmark bolt.Bookmark, malformed bool, err error) {
	options, _ := metadata.(map[string]any)
	value := options["bookmarks"]
	bookmark = bolt.Bookmark{}
	if value == nil {
		return bookmark, false, nil
	}
	list, ok := value.([]any)
	if !ok {
		return nil, true, newStatementError("Neo.ClientError.Request.Invalid", `Illegal value for field "bookmarks": Expected list`)
	}
	for _, item := range list {
		if item == nil {
			continue
		}
		text, ok := item.(string)
		if !ok {
			return nil, true, newStatementError("Neo.ClientError.Request.Invalid", `Illegal value for field "bookmarks": Expected list of strings`)
		}
		parsed, err := bolt.ParseBookmark(text)
		if err != nil {
			return nil, false, newStatementError("Neo.ClientError.Transaction.InvalidBookmark", "Parsing of supplied bookmarks failed with message: "+err.Error())
		}
		bookmark.Merge(parsed)
	}
	return bookmark, false, nil
}

// receiveBookmarks remembers the bookmarks a transaction starts with. If they
// are not valid it answers the message and returns false.
func (s *Server) receiveBookmarks(w *bufio.Writer, cs *connState, metadata any, context string) bool {
	bookmark, malformed, err := requestedBookmarks(metadata)
	if err != nil {
		message := err.Error()
		if malformed {
			message = context + message
		}
		s.sendFailure(w, cs, boltErrorCode(err), message)
		if malformed {
			cs.failed = false
		}
		return false
	}
	cs.bookmark = bookmark
	return true
}

// awaitCatalogs waits, in a cluster, until this server has the databases and
// users that the client has seen on another one.
func (s *Server) awaitCatalogs(cs *connState) error {
	requested := cs.bookmark[systemDatabaseID]
	if requested == 0 || s.manager == nil || !s.manager.InCluster() {
		return nil
	}
	return awaitVersion("system", requested, s.manager.CatalogVersion)
}

// checkBookmark refuses a transaction that the session database does not have.
// In a cluster, it waits for it first. On a single server, a transaction is
// visible to every connection before a client can learn its bookmark, so
// waiting would not help.
func (s *Server) checkBookmark(cs *connState) error {
	if len(cs.bookmark) == 0 {
		return nil
	}
	database, name, err := s.databaseForQuery(cs, "", nil)
	if err != nil || database == nil {
		return nil // reported when the database is used
	}
	if _, persistent := database.LastCommittedLSN(); !persistent {
		return nil // a higher number may be from before the last start
	}
	for id, latest := range databaseBookmark(database) {
		requested := cs.bookmark[id]
		if s.manager != nil && s.manager.InCluster() && requested > 0 {
			return awaitVersion(name, requested, database.Version)
		}
		if requested > latest {
			return lateBookmark(name, requested, latest)
		}
	}
	return nil
}

// awaitVersion waits until a copy has what a bookmark stands for.
func awaitVersion(database string, requested int64, version func() (latest uint64, visible bool)) error {
	deadline := time.Now().Add(cypher.BookmarkTimeout())
	for {
		number, visible := version()
		latest := int64(number)
		if visible && latest >= requested {
			return nil
		}
		if !time.Now().Before(deadline) {
			return lateBookmark(database, requested, latest)
		}
		time.Sleep(time.Millisecond)
	}
}

func lateBookmark(database string, requested, latest int64) error {
	return newStatementError("Neo.TransientError.Transaction.BookmarkTimeout",
		fmt.Sprintf("Database '%s' not up to the requested version: %d. Latest database version is %d", database, requested, latest))
}

// addBookmark adds to the metadata of a finished transaction what the client
// knew before it and what the transaction's database contains now. Remote and
// composite databases have no transaction log here and get no bookmark.
func (s *Server) addBookmark(cs *connState, metadata map[string]any, query string) {
	bookmark := bolt.Bookmark{}
	bookmark.Merge(cs.bookmark)
	if cs.database == "system" || forSystem(query) {
		version := int64(1)
		if s.manager != nil && s.manager.InCluster() {
			number, _ := s.manager.CatalogVersion()
			version = int64(number)
		}
		bookmark.Merge(bolt.Bookmark{systemDatabaseID: version})
	} else if database, _, err := s.databaseForQuery(cs, query, nil); err == nil && database != nil {
		bookmark.Merge(databaseBookmark(database))
	} else {
		return
	}
	metadata["bookmark"] = bookmark.String()
}
