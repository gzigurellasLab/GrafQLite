package bolt

import (
	"bufio"
	"errors"
	"io"
	"net"
)

// The messages that a Client sends and receives.
const (
	MessageHello    byte = 0x01
	MessageLogon    byte = 0x6a
	MessageRun      byte = 0x10
	MessageBegin    byte = 0x11
	MessageCommit   byte = 0x12
	MessageRollback byte = 0x13
	MessagePull     byte = 0x3f
	MessageSuccess  byte = 0x70
	MessageRecord   byte = 0x71
)

// Client is the side of the client in a connection with one version of Bolt.
type Client struct {
	conn    net.Conn
	r       *bufio.Reader
	w       *bufio.Writer
	dialect Dialect
}

// NewClient begins the protocol on a connection, which it then owns.
func NewClient(conn net.Conn, major, minor byte) (*Client, error) {
	c := &Client{conn: conn, r: bufio.NewReaderSize(conn, 32*1024), w: bufio.NewWriterSize(conn, 32*1024), dialect: DialectFor(major, minor)}
	request := [20]byte{0x60, 0x60, 0xb0, 0x17, 0, 0, minor, major}
	if _, err := conn.Write(request[:]); err != nil {
		return nil, err
	}
	var version [4]byte
	if _, err := io.ReadFull(c.r, version[:]); err != nil {
		return nil, err
	}
	if version != [4]byte{0, 0, minor, major} {
		return nil, errors.New("bolt: the server does not have this version of the protocol")
	}
	return c, nil
}

// Send sends a message. The client can send more before it reads the answers.
func (c *Client) Send(tag byte, fields ...any) error {
	p := NewPacker()
	p.PackStructStart(tag, len(fields))
	for _, field := range fields {
		c.dialect.Encode(p, field)
	}
	return WriteMessage(c.w, p.Bytes())
}

// Receive waits for the next message of the server.
func (c *Client) Receive() (*PackStruct, error) {
	for {
		message, err := ReadMessage(c.r)
		if err != nil {
			return nil, err
		}
		if len(message) == 0 {
			continue // keeps the connection open
		}
		value, err := NewUnpacker(message).ReadValue()
		if err != nil {
			return nil, err
		}
		if answer, ok := value.(*PackStruct); ok {
			return answer, nil
		}
		return nil, errors.New("bolt: a message must be a structure")
	}
}

// Decode turns a value of the server, other than an element of a graph, into a
// Cypher value.
func (c *Client) Decode(value any) (any, error) { return c.dialect.Decode(value) }

func (c *Client) Close() error { return c.conn.Close() }
