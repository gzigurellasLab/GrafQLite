package boltserver

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	bolt "github.com/gzigurellasLab/GrafQLite/internal/bolt"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// systemDatabaseID is the ID Neo4j gives the system database. GrafQLite does not
// number administration commands, so the transaction is always 1.
var systemDatabaseID = [16]byte{15: 1}

func databaseBookmark(database *db.DB) bolt.Bookmark {
	info := database.Info()
	id, err := hex.DecodeString(info.ID)
	if err != nil || len(id) != 16 {
		sum := sha256.Sum256([]byte(info.ID))
		id = sum[:16]
	}
	lsn, _ := database.LastCommittedLSN()
	return bolt.Bookmark{[16]byte(id): int64(lsn)}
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
		return nil, true, &statementError{"Neo.ClientError.Request.Invalid", `Illegal value for field "bookmarks": Expected list`}
	}
	for _, item := range list {
		if item == nil {
			continue
		}
		text, ok := item.(string)
		if !ok {
			return nil, true, &statementError{"Neo.ClientError.Request.Invalid", `Illegal value for field "bookmarks": Expected list of strings`}
		}
		parsed, err := bolt.ParseBookmark(text)
		if err != nil {
			return nil, false, &statementError{"Neo.ClientError.Transaction.InvalidBookmark", "Parsing of supplied bookmarks failed with message: " + err.Error()}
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

// checkBookmark refuses a transaction that the session database does not have.
// Neo4j waits for it first. Here a transaction is visible to every connection
// before a client can learn its bookmark, so waiting would not help.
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
		if requested := cs.bookmark[id]; requested > latest {
			return &statementError{
				"Neo.TransientError.Transaction.BookmarkTimeout",
				fmt.Sprintf("Database '%s' not up to the requested version: %d. Latest database version is %d", name, requested, latest),
			}
		}
	}
	return nil
}

// addBookmark adds to the metadata of a finished transaction what the client
// knew before it and what the transaction's database contains now. Remote and
// composite databases have no transaction log here and get no bookmark.
func (s *Server) addBookmark(cs *connState, metadata map[string]any, query string) {
	bookmark := bolt.Bookmark{}
	bookmark.Merge(cs.bookmark)
	if cs.database == "system" {
		bookmark.Merge(bolt.Bookmark{systemDatabaseID: 1})
	} else if database, _, err := s.databaseForQuery(cs, query, nil); err == nil && database != nil {
		bookmark.Merge(databaseBookmark(database))
	} else {
		return
	}
	metadata["bookmark"] = bookmark.String()
}
