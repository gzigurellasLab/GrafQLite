package bolt

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
)

// Bolt messages are exchanged as "chunks": a 2-byte big-endian length prefix N,
// followed by exactly N bytes of PackStream payload. A chunk whose length is zero
// is the empty message (an empty struct), which delimits the end of a message's
// chunk sequence. This mirrors the on-the-wire framing used by Bolt v3/v4/v5.

var errShortChunk = errors.New("bolt: short read while reading chunk")

const (
	// SmallMessage is how large a message from anybody may be.
	SmallMessage   = 8 << 20
	maxMessageSize = math.MaxInt32
)

// WriteMessage writes payload as chunks of at most 65,535 bytes and the empty
// chunk that ends the message, and flushes w.
func WriteMessage(w *bufio.Writer, payload []byte) error {
	for chunk := range slices.Chunk(payload, math.MaxUint16) {
		if err := writeChunk(w, chunk); err != nil {
			return err
		}
	}
	if err := writeChunk(w, nil); err != nil {
		return err
	}
	return w.Flush()
}

func writeChunk(w *bufio.Writer, data []byte) error {
	var header [2]byte
	binary.BigEndian.PutUint16(header[:], uint16(len(data)))
	if _, err := w.Write(header[:]); err != nil {
		return err
	}
	_, err := w.Write(data)
	return err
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

// ReadMessage reads a full Bolt message: the sequence of chunks up to and
// including the terminating empty chunk, concatenated into a single PackStream
// byte slice. It returns an empty slice for the zero-chunk (empty) message.
func ReadMessage(r *bufio.Reader) ([]byte, error) {
	return ReadMessageFrom(r, func() bool { return true })
}

// ReadMessageFrom is ReadMessage for a sender that needs a permission, for
// which it asks once, to send more than SmallMessage bytes.
func ReadMessageFrom(r *bufio.Reader, allowed func() bool) ([]byte, error) {
	limit := SmallMessage
	var msg []byte
	for {
		chunk, err := readChunk(r)
		if err != nil {
			return nil, err
		}
		if len(chunk) == 0 {
			return msg, nil
		}
		if len(msg)+len(chunk) > limit && limit == SmallMessage && allowed() {
			limit = maxMessageSize
		}
		if len(msg)+len(chunk) > limit {
			return nil, fmt.Errorf("bolt: message exceeds %d-byte limit", limit)
		}
		msg = append(msg, chunk...)
	}
}
