package graph

import (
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

type indexReads struct {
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

// trackReads forgets the reads of indexes that are gone, and begins to count
// those of new ones. Known has reads of other catalogs, or is nil. The caller
// holds mu.
func (c *IndexCatalog) trackReads(known map[string]*indexReads) {
	now, reads := time.Now(), map[string]*indexReads{}
	track := func(name string) {
		switch {
		case c.reads[name] != nil:
			reads[name] = c.reads[name]
		case known[name] != nil:
			reads[name] = known[name]
		default:
			reads[name] = &indexReads{since: now}
		}
	}
	track(nodeLookup)
	track(relationshipLookup)
	for _, index := range c.property {
		track(index.Name)
	}
	for name := range c.fulltext {
		track(name)
	}
	for name := range c.vector {
		track(name)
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
