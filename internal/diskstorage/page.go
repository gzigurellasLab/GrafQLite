package diskstorage

import (
	"container/list"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// pageSize is the fixed on-disk block size. All reads and writes go through whole pages, which keeps I/O aligned and lets
// the cache serve any byte range by touching at most two adjacent pages.
const pageSize = 4096 // 4KB

type pageEntry struct {
	index int
	data  []byte
	dirty bool
}

// PageManager reads and writes fixed-size (pageSize) blocks from a backing file, keeping the hottest blocks in an LRU
// cache so repeated access avoids redundant I/O. It is the disk substrate for the record files: callers address data by
// absolute byte offset and the manager maps that to page index/offset internally. Dirty pages are flushed to the file on
// Flush or Close, which is what makes committed records durable across process restarts.
// fileLike is the small subset of os.File the page cache needs, so backing stores can be either a real file or an
// in-memory buffer (used by Clone and transaction working copies that must not touch disk).
type fileLike interface {
	ReadAt(p []byte, off int64) (int, error)
	WriteAt(p []byte, off int64) (int, error)
	Stat() (os.FileInfo, error)
	Sync() error
	Close() error
}

// PageManager reads and writes fixed-size (pageSize) blocks from a backing store, keeping the hottest blocks in an LRU
// cache so repeated access avoids redundant I/O. It is the disk substrate for the record files: callers address data by
// absolute byte offset; dirty pages are flushed to the backing store on Flush or Close, which makes committed records
// durable across process restarts (a no-op for a memory-backed manager).
type PageManager struct {
	path     string
	f        fileLike // backing store: a real page file or an in-memory buffer (see NewPageMemory)
	pageSize int
	limit    int // max number of cached pages; bounds RAM usage regardless of how many records exist

	cache map[int]*list.Element // page index -> list element
	lru   *list.List            // front = most recently used; each value is *pageEntry
}

// NewPageManager opens (or creates) a fixed-size page file at path and returns a manager caching up to limit pages. A
// non-positive limit defaults to 256 pages (~1 MiB of cache), enough for the hot set while keeping RAM bounded.
func NewPageManager(path string, limit int) (*PageManager, error) {
	if limit <= 0 {
		limit = 256
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, fmt.Errorf("diskstorage: open %s: %w", path, err)
	}
	return &PageManager{path: path, f: f, pageSize: pageSize, limit: limit, cache: map[int]*list.Element{}, lru: list.New()}, nil
}

// memFile is an in-memory fileLike backed by a growable byte slice; reads past the end return EOF and short reads leave
// the destination zero-filled (matching how a fresh sparse page file behaves).
type memFile struct{ buf []byte }

func (m *memFile) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(m.buf)) {
		return 0, io.EOF
	}
	n := copy(p, m.buf[off:])
	if n < len(p) {
		return n, io.ErrUnexpectedEOF
	}
	return n, nil
}

func (m *memFile) WriteAt(p []byte, off int64) (int, error) {
	need := off + int64(len(p))
	if need > int64(cap(m.buf)) {
		b := make([]byte, need)
		copy(b, m.buf)
		m.buf = b
	} else if need > int64(len(m.buf)) {
		m.buf = m.buf[:need]
	}
	copy(m.buf[off:], p)
	return len(p), nil
}

func (m *memFile) Stat() (os.FileInfo, error) { return memFileInfo{size: int64(len(m.buf))}, nil }
func (m *memFile) Sync() error                { return nil }
func (m *memFile) Close() error               { return nil }

type memFileInfo struct{ size int64 }

func (memFileInfo) IsDir() bool        { return false }
func (f memFileInfo) Size() int64      { return f.size }
func (memFileInfo) Mode() os.FileMode  { return 0o644 }
func (memFileInfo) ModTime() time.Time { return time.Time{} }
func (memFileInfo) Name() string       { return "<memory>" }
func (memFileInfo) Sys() any           { return nil }

// NewPageMemory returns a manager backed by an in-memory buffer instead of a file. It is used for independent copies and
// transaction working sets that should never reach disk; Flush/Close are no-ops on the buffer.
func NewPageMemory(limit int) *PageManager {
	if limit <= 0 {
		limit = 256
	}
	return &PageManager{path: "<memory>", f: &memFile{}, pageSize: pageSize, limit: limit, cache: map[int]*list.Element{}, lru: list.New()}
}

// SetLength grows the backing file to at least n bytes (zero-filled beyond current size). No-op when already large enough.
func (p *PageManager) SetLength(n int) error {
	fi, err := p.f.Stat()
	if err != nil {
		return fmt.Errorf("diskstorage: stat %s: %w", p.path, err)
	}
	if n <= int(fi.Size()) {
		return nil
	}
	pages := (n + pageSize - 1) / pageSize
	buf := make([]byte, pages*pageSize) // zero-filled
	if _, err := p.f.WriteAt(buf, fi.Size()); err != nil {
		return fmt.Errorf("diskstorage: extend %s: %w", p.path, err)
	}
	return nil
}

// LoadPage returns the byte slice for page index i, loading it from disk on a cache miss and evicting the least-recently-
// used page if the cache is full. The returned slice is owned by the manager; callers must copy out anything they retain.
func (p *PageManager) loadPage(i int) ([]byte, error) {
	if el, ok := p.cache[i]; ok {
		p.lru.MoveToFront(el)
		return el.Value.(*pageEntry).data, nil
	}

	data := make([]byte, p.pageSize)
	if _, rerr := p.f.ReadAt(data, int64(i*p.pageSize)); rerr != nil && !errors.Is(rerr, io.EOF) { // fresh/sparse pages are zeros; only surface real I/O errors
		return nil, fmt.Errorf("diskstorage: read page %d of %s: %w", i, p.path, rerr)
	}

	if p.lru.Len() >= p.limit {
		if err := p.evictOne(); err != nil {
			return nil, err
		}
	}
	el := p.lru.PushFront(&pageEntry{index: i, data: data})
	p.cache[i] = el
	return data, nil
}

func (p *PageManager) evictOne() error {
	back := p.lru.Back()
	if back == nil {
		return nil
	}
	e := back.Value.(*pageEntry)
	if e.dirty { // preserve a dirty page before dropping it from the cache
		n, err := p.f.WriteAt(e.data, int64(e.index*p.pageSize))
		if err != nil {
			return fmt.Errorf("diskstorage: evict page %d of %s: %w", e.index, p.path, err)
		}
		if n != len(e.data) {
			return fmt.Errorf("diskstorage: evict page %d of %s: short write %d/%d", e.index, p.path, n, len(e.data))
		}
	}
	p.lru.Remove(back)
	delete(p.cache, e.index)
	return nil
}

// ReadBytes copies n bytes starting at absolute offset off into a fresh slice, loading whichever page(s) cover that range.
// This is the primitive for fetching one fixed-size record by its computed offset (offset = id * recordSize).
func (p *PageManager) ReadBytes(off, n int) ([]byte, error) {
	out := make([]byte, n)
	pos := 0 // write cursor into out; must advance each iteration or later chunks clobber earlier bytes on multi-page reads
	remaining := n
	for remaining > 0 {
		pageIdx := off / p.pageSize
		inPage := off % p.pageSize
		chunk := p.pageSize - inPage
		if chunk > remaining {
			chunk = remaining
		}
		data, err := p.loadPage(pageIdx)
		if err != nil {
			return nil, err
		}
		copy(out[pos:pos+chunk], data[inPage:inPage+chunk])
		pos += chunk
		off += chunk
		remaining -= chunk
	}
	return out, nil
}

// WriteBytes writes b at absolute offset off, marking the covered pages dirty (they reach disk on Flush/Close). This is how
// a fixed-size record is persisted in place.
func (p *PageManager) WriteBytes(off int, b []byte) error {
	remaining := len(b)
	for remaining > 0 {
		pageIdx := off / p.pageSize
		inPage := off % p.pageSize
		chunk := p.pageSize - inPage
		if chunk > remaining {
			chunk = remaining
		}
		data, err := p.loadPage(pageIdx)
		if err != nil {
			return err
		}
		copy(data[inPage:inPage+chunk], b[:chunk])
		p.cache[pageIdx].Value.(*pageEntry).dirty = true
		p.lru.MoveToFront(p.cache[pageIdx])
		b = b[chunk:]
		off += chunk
		remaining -= chunk
	}
	return nil
}

// Flush writes every dirty cached page to the backing file and forces it to stable storage, making all committed records
// durable. Called at commit boundaries so a crash or process exit loses nothing already acknowledged.
func (p *PageManager) Flush() error {
	for el := p.lru.Front(); el != nil; el = el.Next() {
		e := el.Value.(*pageEntry)
		if !e.dirty {
			continue
		}
		if _, err := p.f.WriteAt(e.data, int64(e.index*p.pageSize)); err != nil {
			return fmt.Errorf("diskstorage: flush page %d of %s: %w", e.index, p.path, err)
		}
		e.dirty = false
	}
	if err := p.f.Sync(); err != nil {
		return fmt.Errorf("diskstorage: sync %s: %w", p.path, err)
	}
	return nil
}

// Close flushes and releases the backing file.
func (p *PageManager) Close() error {
	flushErr := p.Flush()
	closeErr := p.f.Close()
	if flushErr != nil {
		return flushErr
	}
	return closeErr
}

// Path returns the on-disk file this manager is backed by.
func (p *PageManager) Path() string { return p.path }
