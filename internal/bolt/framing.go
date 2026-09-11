package bolt

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Bolt messages are exchanged as "chunks": a 2-byte big-endian length prefix N,
// followed by exactly N bytes of PackStream payload. A chunk whose length is zero
// is the empty message (an empty struct), which delimits the end of a message's
// chunk sequence. This mirrors the on-the-wire framing used by Bolt v3/v4/v5.

var errShortChunk = errors.New("bolt: short read while reading chunk")

const maxMessageSize = 8 << 20 // bound aggregate chunks before PackStream decoding

// writeChunk writes one length-prefixed PackStream chunk to w, flushing so that
// clients see each message as it completes (keeping per-message latency low).
func WriteChunk(w *bufio.Writer, data []byte) error {
	if len(data) > 0xFFFF {
		return fmt.Errorf("bolt: chunk of %d bytes exceeds the 65535-byte limit", len(data))
	}
	var hdr [2]byte
	binary.BigEndian.PutUint16(hdr[:], uint16(len(data)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	return w.Flush()
}

// writeEmptyChunk writes the zero-length chunk that terminates a message.
func WriteEmptyChunk(w *bufio.Writer) error {
	var hdr [2]byte // both bytes are 0x00
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	return w.Flush()
}

// readChunk reads one length-prefixed chunk from r. A zero-length chunk is returned
// as an empty (non-nil) slice; callers treat it as the end-of-message marker.
func readChunk(r *bufio.Reader) ([]byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err // io.EOF propagates a clean close
	}
	n := int(binary.BigEndian.Uint16(hdr[:]))
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, errShortChunk
	}
	return buf, nil
}

// readMessage reads a full Bolt message: the sequence of chunks up to and
// including the terminating empty chunk, concatenated into a single PackStream
// byte slice. It returns an empty slice for the zero-chunk (empty) message.
func ReadMessage(r *bufio.Reader) ([]byte, error) {
	var msg []byte
	for {
		chunk, err := readChunk(r)
		if err != nil {
			return nil, err
		}
		if len(chunk) == 0 {
			return msg, nil
		}
		if len(msg)+len(chunk) > maxMessageSize {
			return nil, fmt.Errorf("bolt: message exceeds %d-byte limit", maxMessageSize)
		}
		msg = append(msg, chunk...)
	}
}
