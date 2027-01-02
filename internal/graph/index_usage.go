package graph

import (
	"strings"
	"sync/atomic"
	"time"
)

// IndexUsage tells how often queries have read an index since this process
// knows it.
type IndexUsage struct {
	Reads    uint64
	LastRead time.Time // zero without reads
	Since    time.Time
}

// KindUsage is about all indexes of a kind, also those that are gone.
type KindUsage struct {
	Reads   uint64
	Created uint64 // since the database is open
}

type kindCounts struct{ reads, created atomic.Uint64 }

type indexReads struct {
	kind  string
	count atomic.Uint64
	last  atomic.Int64 // in Unix milliseconds
	since time.Time
}

// The lookup indexes are counted by what they find, as a database has at most
// one of each.
const (
	nodeLookup         = "\x00NODE"
	relationshipLookup = "\x00RELATIONSHIP"
)

func lookupName(entityType string) string {
	if entityType == "RELATIONSHIP" {
		return relationshipLookup
	}
	return nodeLookup
}

// newKindCounts returns the counts of each kind of index.
func newKindCounts() map[string]*kindCounts {
	kinds := map[string]*kindCounts{}
	for _, kind := range []string{"FULLTEXT", "LOOKUP", "POINT", "RANGE", "TEXT", "VECTOR"} {
		kinds[kind] = &kindCounts{}
	}
	return kinds
}

// trackReads forgets the reads of indexes that are gone, and begins to count
// those of new ones. Known has reads of other catalogs, or is nil. The caller
// holds mu.
func (c *IndexCatalog) trackReads(known map[string]*indexReads) {
	now, reads := time.Now(), map[string]*indexReads{}
	track := func(name, kind string) {
		if reads[name] = c.reads[name]; reads[name] != nil {
			return
		}
		c.kinds[kind].created.Add(1)
		if reads[name] = known[name]; reads[name] == nil {
			reads[name] = &indexReads{kind: kind, since: now}
		}
	}
	track(nodeLookup, "LOOKUP")
	track(relationshipLookup, "LOOKUP")
	for _, index := range c.property {
		kind := strings.ToUpper(index.Type)
		if c.kinds[kind] == nil {
			kind = "RANGE"
		}
		track(index.Name, kind)
	}
	for name := range c.fulltext {
		track(name, "FULLTEXT")
	}
	for name := range c.vector {
		track(name, "VECTOR")
	}
	c.reads = reads
}

// CountReads notes that a query has read an index a number of times.
func (c *IndexCatalog) CountReads(name string, times int) {
	if c == nil || times == 0 {
		return
	}
	c.mu.RLock()
	reads := c.reads[name]
	c.mu.RUnlock()
	if reads != nil {
		reads.count.Add(uint64(times))
		c.kinds[reads.kind].reads.Add(uint64(times))
		reads.last.Store(time.Now().UnixMilli())
	}
}

// CountLookup notes that a query has read the index of all labels, or of all
// relationship types if entityType is RELATIONSHIP.
func (c *IndexCatalog) CountLookup(entityType string) { c.CountReads(lookupName(entityType), 1) }

// Usage returns what is known of the reads of an index.
func (c *IndexCatalog) Usage(name string) (usage IndexUsage, known bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	reads := c.reads[name]
	if reads == nil {
		return IndexUsage{}, false
	}
	usage = IndexUsage{Reads: reads.count.Load(), Since: reads.since}
	if last := reads.last.Load(); last != 0 {
		usage.LastRead = time.UnixMilli(last)
	}
	return usage, true
}

// LookupUsage is Usage for the index that CountLookup counts.
func (c *IndexCatalog) LookupUsage(entityType string) (usage IndexUsage, known bool) {
	return c.Usage(lookupName(entityType))
}

// ForgetCreated makes the indexes of a database that was just opened no new
// ones.
func (c *IndexCatalog) ForgetCreated() {
	for _, kind := range c.kinds {
		kind.created.Store(0)
	}
}

// UsageOfKinds returns the counts of RANGE and the other kinds of indexes.
func (c *IndexCatalog) UsageOfKinds() map[string]KindUsage {
	usage := map[string]KindUsage{}
	for name, kind := range c.kinds {
		usage[name] = KindUsage{kind.reads.Load(), kind.created.Load()}
	}
	return usage
}
