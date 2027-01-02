package consensus

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"
)

// TransportConfig describes how a server talks to the others.
type TransportConfig struct {
	// Resolve returns the current address of another member of a group.
	Resolve func(group string, id uint64) (address string, err error)
	// TLS is nil for connections without encryption. Both sides use it.
	TLS *tls.Config
	// Timeout is how long a server can take to answer. The default is 5 s.
	Timeout time.Duration
}

// Transport carries the messages of all groups of a server over TCP. Each group
// has its own connection to each other server, and the state of a database gets
// one for itself, so that nothing holds up the signs of life of a leader.
//
// The side that connects sends magic and a hello, and then messages. The other
// side answers each of them with one byte.
type Transport struct {
	config TransportConfig
	ctx    context.Context
	cancel context.CancelFunc

	mu          sync.Mutex
	groups      map[string]*Group
	connections map[net.Conn]bool // true if the other side has connected
	listeners   []net.Listener
	running     sync.WaitGroup
}

const (
	magic          = "GrafQLite cluster 1\n"
	defaultTimeout = 5 * time.Second
	accepted       = byte(1)
	refused        = byte(2)
	chunkSize      = 1 << 20 // has to arrive within the timeout
)

var errTransportClosed = errors.New("consensus: the transport is closed")

func NewTransport(config TransportConfig) *Transport {
	if config.Timeout == 0 {
		config.Timeout = defaultTimeout
	}
	t := &Transport{config: config, groups: map[string]*Group{}, connections: map[net.Conn]bool{}}
	t.ctx, t.cancel = context.WithCancel(context.Background())
	return t
}

// Serve takes connections until the transport or the listener is closed.
func (t *Transport) Serve(listener net.Listener) error {
	t.mu.Lock()
	t.listeners = append(t.listeners, listener)
	t.mu.Unlock()
	if t.ctx.Err() != nil {
		_ = listener.Close()
		return nil
	}
	for {
		connection, err := listener.Accept()
		if t.ctx.Err() != nil {
			if err == nil {
				_ = connection.Close()
			}
			return nil
		}
		if errors.Is(err, net.ErrClosed) {
			return err
		}
		if err != nil { // such as too many open files
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if t.config.TLS != nil {
			connection = tls.Server(connection, t.config.TLS)
		}
		if t.add(connection, true) {
			go func() {
				defer t.remove(connection)
				t.receive(connection)
			}()
		}
	}
}

// Close ends all connections. The groups have to be closed before.
func (t *Transport) Close() {
	t.cancel()
	t.mu.Lock()
	for _, listener := range t.listeners {
		_ = listener.Close()
	}
	for connection := range t.connections {
		_ = connection.Close()
	}
	t.mu.Unlock()
	t.running.Wait()
}

// Connection is one with another server.
type Connection struct {
	Inbound   bool
	Address   string // of the other side
	Encrypted bool
}

// Connections returns what is connected now.
func (t *Transport) Connections() []Connection {
	t.mu.Lock()
	defer t.mu.Unlock()
	connections := make([]Connection, 0, len(t.connections))
	for connection, inbound := range t.connections {
		connections = append(connections, Connection{inbound, connection.RemoteAddr().String(), t.config.TLS != nil})
	}
	return connections
}

func (t *Transport) add(connection net.Conn, inbound bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ctx.Err() != nil {
		_ = connection.Close()
		return false
	}
	t.connections[connection] = inbound
	t.running.Add(1)
	return true
}

func (t *Transport) remove(connection net.Conn) {
	_ = connection.Close()
	t.mu.Lock()
	delete(t.connections, connection)
	t.mu.Unlock()
	t.running.Done()
}

// Join lets a group get the messages for its name.
func (t *Transport) Join(name string, group *Group) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.groups[name] = group
}

// Leave ends what Join began.
func (t *Transport) Leave(name string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.groups, name)
}

func (t *Transport) group(name string) *Group {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.groups[name]
}

// receive gives the messages of a connection to its group.
func (t *Transport) receive(connection net.Conn) {
	_ = connection.SetDeadline(time.Now().Add(t.config.Timeout))
	name, group, err := t.readHello(connection)
	if err != nil {
		_, _ = connection.Write([]byte{refused})
		return
	}
	_, err = connection.Write([]byte{accepted})
	for err == nil {
		// The next message can take any time. But once it has begun, it goes on.
		_ = connection.SetDeadline(time.Time{})
		var data []byte
		if data, err = readFrame(connection, func() { _ = connection.SetDeadline(time.Now().Add(t.config.Timeout)) }); err != nil {
			return
		}
		message := new(raftpb.Message)
		if err := proto.Unmarshal(data, message); err != nil || message.GetTo() != group.config.ID {
			return
		}
		if t.group(name) != group {
			return // it is closed meanwhile
		}
		group.Receive(message)
		_ = connection.SetDeadline(time.Now().Add(t.config.Timeout))
		_, err = connection.Write([]byte{accepted})
	}
}

func (t *Transport) readHello(connection net.Conn) (name string, group *Group, err error) {
	got := make([]byte, len(magic)+8+2)
	if _, err := io.ReadFull(connection, got); err != nil {
		return "", nil, err
	}
	if string(got[:len(magic)]) != magic {
		return "", nil, errors.New("consensus: this is no server of a cluster")
	}
	text := make([]byte, binary.BigEndian.Uint16(got[len(magic)+8:]))
	if _, err := io.ReadFull(connection, text); err != nil {
		return "", nil, err
	}
	name = string(text)
	group = t.group(name)
	if to := binary.BigEndian.Uint64(got[len(magic):]); group == nil || group.config.ID != to {
		return "", nil, fmt.Errorf("consensus: member %d of %q is not here", to, name)
	}
	return name, group, nil
}

// A frame is the length of a message and the message.
func writeFrame(w io.Writer, data []byte, progress func()) error {
	progress()
	// One write for short messages, as each can be a packet.
	first := data[:min(len(data), chunkSize)]
	if _, err := w.Write(append(binary.BigEndian.AppendUint64(nil, uint64(len(data))), first...)); err != nil {
		return err
	}
	for data = data[len(first):]; len(data) != 0; {
		progress()
		n, err := w.Write(data[:min(len(data), chunkSize)])
		if err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

func readFrame(r io.Reader, progress func()) ([]byte, error) {
	var header [8]byte
	if _, err := io.ReadFull(r, header[:1]); err != nil {
		return nil, err
	}
	progress()
	if _, err := io.ReadFull(r, header[1:]); err != nil {
		return nil, err
	}
	// The memory grows with what arrives, not with what the header claims.
	var data bytes.Buffer
	for left := binary.BigEndian.Uint64(header[:]); left != 0; {
		progress()
		n, err := io.CopyN(&data, r, int64(min(left, chunkSize)))
		if err != nil {
			return nil, err
		}
		left -= uint64(n)
	}
	return data.Bytes(), nil
}

// Network returns the connections of one group. They end with Close.
func (t *Transport) Network(group string) *GroupNetwork {
	return &GroupNetwork{transport: t, group: group, streams: map[uint64]*stream{}}
}

// GroupNetwork is the Network of one group.
type GroupNetwork struct {
	transport *Transport
	group     string

	mu      sync.Mutex
	streams map[uint64]*stream
	closed  bool
}

// Send returns an error if the message is lost. Without an error, it can be
// lost too.
func (n *GroupNetwork) Send(ctx context.Context, message *raftpb.Message) error {
	data, err := proto.Marshal(message)
	if err != nil {
		return fmt.Errorf("consensus: encode a message: %w", err)
	}
	to := message.GetTo()
	if message.GetType() == raftpb.MsgSnap {
		s, err := n.connect(ctx, to)
		if err != nil {
			return err
		}
		defer s.close()
		if err := s.send(data); err != nil {
			return err
		}
		return s.wait(ctx)
	}
	n.mu.Lock()
	s := n.streams[to]
	n.mu.Unlock()
	if s == nil || s.isClosed() {
		if s, err = n.connect(ctx, to); err != nil {
			return err
		}
		n.mu.Lock()
		if n.closed {
			n.mu.Unlock()
			s.close()
			return errTransportClosed
		}
		n.streams[to] = s
		n.mu.Unlock()
	}
	return s.send(data)
}

// Check connects with another member to find out whether that is possible.
func (n *GroupNetwork) Check(ctx context.Context, to uint64) error {
	s, err := n.connect(ctx, to)
	if err == nil {
		s.close()
	}
	return err
}

// Close ends the connections of the group.
func (n *GroupNetwork) Close() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.closed = true
	for _, s := range n.streams {
		s.close()
	}
}

// stream is a connection to a group on another server.
type stream struct {
	connection net.Conn
	timeout    time.Duration
	ended      chan struct{} // closed when the connection is

	mu         sync.Mutex
	unanswered int
	answered   chan struct{} // gets a value when there is an answer to all
}

func (n *GroupNetwork) connect(ctx context.Context, to uint64) (*stream, error) {
	t := n.transport
	address, err := t.config.Resolve(n.group, to)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, t.config.Timeout)
	defer cancel()
	stop := context.AfterFunc(t.ctx, cancel)
	defer stop()
	connection, err := new(net.Dialer).DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	if t.config.TLS != nil {
		secure := t.config.TLS.Clone()
		if secure.ServerName == "" {
			if secure.ServerName, _, err = net.SplitHostPort(address); err != nil {
				_ = connection.Close()
				return nil, err
			}
		}
		connection = tls.Client(connection, secure)
	}
	if !t.add(connection, false) {
		return nil, errTransportClosed
	}
	if err := n.sayHello(ctx, connection, to); err != nil {
		t.remove(connection)
		return nil, fmt.Errorf("consensus: connect to member %d at %s: %w", to, address, err)
	}
	s := &stream{connection: connection, timeout: t.config.Timeout, ended: make(chan struct{}), answered: make(chan struct{}, 1)}
	go func() {
		defer t.remove(connection)
		defer close(s.ended)
		s.readAnswers()
	}()
	return s, nil
}

func (n *GroupNetwork) sayHello(ctx context.Context, connection net.Conn, to uint64) error {
	deadline, _ := ctx.Deadline()
	_ = connection.SetDeadline(deadline)
	hello := binary.BigEndian.AppendUint64([]byte(magic), to)
	hello = binary.BigEndian.AppendUint16(hello, uint16(len(n.group)))
	if _, err := connection.Write(append(hello, n.group...)); err != nil {
		return err
	}
	var answer [1]byte
	if _, err := io.ReadFull(connection, answer[:]); err != nil {
		return err
	}
	if answer[0] != accepted {
		return fmt.Errorf("it does not take part in %q", n.group)
	}
	return connection.SetDeadline(time.Time{})
}

func (s *stream) send(data []byte) error {
	s.mu.Lock()
	if s.unanswered++; s.unanswered == 1 {
		_ = s.connection.SetReadDeadline(time.Now().Add(s.timeout))
	}
	s.mu.Unlock()
	err := writeFrame(s.connection, data, func() {
		deadline := time.Now().Add(s.timeout)
		_ = s.connection.SetWriteDeadline(deadline)
		if len(data) > chunkSize { // the answer comes after the last part
			_ = s.connection.SetReadDeadline(deadline)
		}
	})
	if err != nil {
		s.close()
	}
	return err
}

// readAnswers ends the connection if the other side is silent. Otherwise it
// would take the system many minutes to notice a broken network.
func (s *stream) readAnswers() {
	answers := make([]byte, 256)
	for {
		n, err := s.connection.Read(answers)
		if err != nil {
			return
		}
		s.mu.Lock()
		deadline := time.Now().Add(s.timeout)
		if s.unanswered -= n; s.unanswered == 0 {
			deadline = time.Time{}
			select {
			case s.answered <- struct{}{}:
			default:
			}
		}
		_ = s.connection.SetReadDeadline(deadline)
		s.mu.Unlock()
	}
}

// wait returns when the other side has all messages.
func (s *stream) wait(ctx context.Context) error {
	select {
	case <-s.answered:
		return nil
	case <-s.ended:
		return errors.New("consensus: the connection ended before the answer")
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *stream) close() { _ = s.connection.Close() }

func (s *stream) isClosed() bool {
	select {
	case <-s.ended:
		return true
	default:
		return false
	}
}
