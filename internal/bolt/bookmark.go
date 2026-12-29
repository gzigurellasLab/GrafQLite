package bolt

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"sort"
	"strings"
)

// Bookmark names the last transaction that a client has seen in each database,
// by database ID. Its text form is Neo4j's: "FB:" and the Base64 form of a
// PackStream list of database IDs, each followed by a transaction ID, and then
// an empty list of properties.
type Bookmark map[[16]byte]int64

const bookmarkPrefix = "FB:"

// Merge adds the databases of other, and keeps the later transaction of each.
func (b Bookmark) Merge(other Bookmark) {
	for database, transaction := range other {
		if current, ok := b[database]; !ok || transaction > current {
			b[database] = transaction
		}
	}
}

func (b Bookmark) String() string {
	databases := make([][16]byte, 0, len(b))
	for database := range b {
		databases = append(databases, database)
	}
	sort.Slice(databases, func(i, j int) bool { return bytes.Compare(databases[i][:], databases[j][:]) < 0 })
	p := NewPacker()
	p.PackListStart(len(databases))
	for _, database := range databases {
		p.PackBytes(database[:])
		p.PackInt(b[database])
	}
	p.PackListStart(0)
	return bookmarkPrefix + base64.StdEncoding.EncodeToString(p.Bytes())
}

// ParseBookmark reads the text form. "FB:" alone is an empty bookmark.
func ParseBookmark(text string) (Bookmark, error) {
	if len(text) < len(bookmarkPrefix) || !strings.EqualFold(text[:len(bookmarkPrefix)], bookmarkPrefix) {
		return nil, fmt.Errorf("a bookmark must start with %q", bookmarkPrefix)
	}
	data, err := base64.StdEncoding.DecodeString(text[len(bookmarkPrefix):])
	if err != nil {
		return nil, err
	}
	bookmark := Bookmark{}
	if len(data) == 0 {
		return bookmark, nil
	}
	u := NewUnpacker(data)
	marker, _ := u.byteAt()
	var count int64
	switch {
	case marker >= 0x90 && marker <= 0x9F:
		count = int64(marker & 0x0F)
	case marker == 0xD4:
		count, err = u.readLen(1)
	case marker == 0xD5:
		count, err = u.readLen(2)
	default:
		err = fmt.Errorf("expected a list of databases")
	}
	if err != nil {
		return nil, err
	}
	for ; count > 0; count-- {
		database, err := u.ReadValue()
		if err != nil {
			return nil, err
		}
		transaction, err := u.ReadValue()
		if err != nil {
			return nil, err
		}
		id, isBytes := database.([]byte)
		number, isNumber := transaction.(int64)
		if !isBytes || len(id) != 16 || !isNumber {
			return nil, fmt.Errorf("expected a database ID and a transaction ID")
		}
		bookmark.Merge(Bookmark{[16]byte(id): number})
	}
	return bookmark, nil
}
