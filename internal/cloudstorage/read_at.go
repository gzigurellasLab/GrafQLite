package cloudstorage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// blockSize is how much a request reads of an object.
const blockSize = 64 << 10

// At reads parts of an object without the rest. It keeps them, so it is not for
// reading all of a large one.
func At(ctx context.Context, entry Entry, options Options) io.ReaderAt {
	return &blocks{ctx: ctx, entry: entry, options: options, known: map[int64][]byte{}}
}

type blocks struct {
	ctx     context.Context
	entry   Entry
	options Options
	known   map[int64][]byte // by their offsets
}

func (b *blocks) ReadAt(into []byte, offset int64) (read int, err error) {
	if offset < 0 {
		return 0, errors.New("negative offset")
	}
	for read < len(into) {
		if offset >= b.entry.Size {
			return read, io.EOF
		}
		start := offset - offset%blockSize
		block, err := b.block(start)
		if err != nil {
			return read, err
		}
		n := copy(into[read:], block[offset-start:])
		read, offset = read+n, offset+int64(n)
	}
	return read, nil
}

func (b *blocks) block(start int64) ([]byte, error) {
	if block := b.known[start]; block != nil {
		return block, nil
	}
	named, err := parse(b.entry.URI)
	if err != nil {
		return nil, err
	}
	block := make([]byte, min(blockSize, b.entry.Size-start))
	named.headers = []string{"Range", fmt.Sprintf("bytes=%d-%d", start, start+int64(len(block))-1)}
	response, err := get(b.ctx, named, b.options)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusPartialContent && int64(len(block)) != b.entry.Size {
		return nil, errors.New("the storage cannot give a part of an object")
	}
	if _, err := io.ReadFull(response.Body, block); err != nil {
		return nil, err
	}
	b.known[start] = block
	return block, nil
}
