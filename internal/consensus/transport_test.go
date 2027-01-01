package consensus

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"
)

// tcpNetwork gives each server of a testCluster a transport of its own. All
// connections go through a proxy, which can swallow everything.
type tcpNetwork struct {
	t   *testing.T
	tls map[uint64]*tls.Config

	mu         sync.Mutex
	addresses  map[uint64]string // of the proxies
	targets    map[uint64]string
	silent     map[uint64]bool
	transports map[uint64]*Transport
	networks   map[uint64]*GroupNetwork
}

func newTCPNetwork(t *testing.T, secure map[uint64]*tls.Config) *tcpNetwork {
	return &tcpNetwork{
		t: t, tls: secure, addresses: map[uint64]string{}, targets: map[uint64]string{}, silent: map[uint64]bool{},
		transports: map[uint64]*Transport{}, networks: map[uint64]*GroupNetwork{},
	}
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func (n *tcpNetwork) open(_ *testCluster, config Config) (*Group, error) {
	id := config.ID
	n.mu.Lock()
	if n.addresses[id] == "" {
		proxy := listen(n.t)
		n.addresses[id] = proxy.Addr().String()
		go n.proxy(id, proxy)
	}
	n.mu.Unlock()
	transport := NewTransport(TransportConfig{
		TLS: n.tls[id], Timeout: 300 * time.Millisecond,
		Resolve: func(_ string, to uint64) (string, error) {
			n.mu.Lock()
			defer n.mu.Unlock()
			if n.silent[id] || n.addresses[to] == "" {
				return "", errors.New("no connection")
			}
			return n.addresses[to], nil
		},
	})
	network := transport.Network("books")
	config.Network = network
	g, err := Open(config)
	if err != nil {
		transport.Close()
		return nil, err
	}
	transport.Join("books", g)
	listener := listen(n.t)
	go func() { _ = transport.Serve(listener) }()
	n.mu.Lock()
	defer n.mu.Unlock()
	n.targets[id], n.transports[id], n.networks[id] = listener.Addr().String(), transport, network
	return g, nil
}

func (n *tcpNetwork) stop(id uint64) {
	n.mu.Lock()
	transport, network := n.transports[id], n.networks[id]
	n.mu.Unlock()
	transport.Leave("books")
	network.Close()
	transport.Close()
}

func (n *tcpNetwork) cut(id uint64, cut bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.silent[id] = cut
}

func (n *tcpNetwork) proxy(id uint64, listener net.Listener) {
	silent := func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.silent[id]
	}
	for {
		from, err := listener.Accept()
		if err != nil {
			return
		}
		n.mu.Lock()
		target := n.targets[id]
		n.mu.Unlock()
		to, err := net.Dial("tcp", target)
		if err != nil {
			_ = from.Close()
			continue
		}
		pipe := func(w, r net.Conn) {
			defer func() { _, _ = w.Close(), r.Close() }()
			buffer := make([]byte, 64<<10)
			for lost := false; ; {
				count, err := r.Read(buffer)
				if err != nil {
					return
				}
				if lost = lost || silent(); lost {
					continue // like a network that drops packets
				}
				if _, err := w.Write(buffer[:count]); err != nil {
					return
				}
			}
		}
		go pipe(to, from)
		go pipe(from, to)
	}
}

func newTCPCluster(t *testing.T, secure map[uint64]*tls.Config, founders ...uint64) *testCluster {
	c := newTestCluster(t)
	c.tcp = newTCPNetwork(t, secure)
	for _, id := range founders {
		c.start(id, founders...)
	}
	return c
}

func TestTransportCarriesAGroup(t *testing.T) {
	c := newTCPCluster(t, nil, 1, 2, 3)
	c.write("a", "b")
	c.wantText("a b", 1, 2, 3)
	old := c.leader()
	c.stop(old)
	c.write("c")
	c.start(old)
	c.write("d")
	c.wantText("a b c d", 1, 2, 3)
}

// The connection stays open, but nothing arrives.
func TestTransportNoticesASilentNetwork(t *testing.T) {
	c := newTCPCluster(t, nil, 1, 2, 3)
	c.write("a")
	behind := c.leader()%3 + 1
	c.disconnect(true, behind)
	c.write("b")
	time.Sleep(500 * time.Millisecond)
	c.disconnect(false, behind)
	c.wantText("a b", 1, 2, 3)
}

func TestTransportCarriesALargeState(t *testing.T) {
	c := newTCPCluster(t, nil)
	c.limit = 3
	for id := range uint64(3) {
		c.start(id+1, 1, 2, 3)
	}
	c.write("0")
	behind := c.leader()%3 + 1
	c.stop(behind)
	large := strings.Repeat("x", 5<<20)
	c.write(large, "1", "2", "3", "4", "5", "6", "7", "8", "9")
	c.start(behind)
	c.wantText("0 "+large+" 1 2 3 4 5 6 7 8 9", 1, 2, 3)
	if c.books[behind].restored == 0 {
		t.Error("the server got single commands")
	}
}

// authority signs certificates for servers.
type authority struct {
	t           *testing.T
	certificate *x509.Certificate
	key         *ecdsa.PrivateKey
}

func newAuthority(t *testing.T) *authority {
	a := &authority{t: t}
	a.certificate, a.key = a.sign(&x509.Certificate{IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign})
	return a
}

func (a *authority) sign(template *x509.Certificate) (*x509.Certificate, *ecdsa.PrivateKey) {
	a.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(a.t, err)
	template.SerialNumber = big.NewInt(time.Now().UnixNano())
	template.Subject = pkix.Name{CommonName: "test"}
	template.NotBefore, template.NotAfter = time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	parent, signer := a.certificate, a.key
	if parent == nil {
		parent, signer = template, key
	}
	data, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, signer)
	must(a.t, err)
	certificate, err := x509.ParseCertificate(data)
	must(a.t, err)
	return certificate, key
}

func (a *authority) server() *tls.Config {
	certificate, key := a.sign(&x509.Certificate{
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	})
	pool := x509.NewCertPool()
	pool.AddCert(a.certificate)
	return &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{certificate.Raw}, PrivateKey: key}},
		RootCAs:      pool, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS12,
	}
}

func TestTransportWithMutualTLS(t *testing.T) {
	ours, others := newAuthority(t), newAuthority(t)
	stranger := others.server()
	stranger.RootCAs = ours.server().RootCAs // it trusts us, but we do not trust it
	c := newTCPCluster(t, map[uint64]*tls.Config{1: ours.server(), 2: ours.server(), 3: stranger, 4: nil}, 1, 2)
	c.write("a")
	c.wantText("a", 1, 2)
	for _, id := range []uint64{3, 4} {
		c.start(id)
		message := &raftpb.Message{To: proto.Uint64(1), From: proto.Uint64(id)}
		if err := c.tcp.networks[id].Send(t.Context(), message); err == nil {
			t.Errorf("server %d without a certificate of ours is accepted", id)
		}
	}
}

func TestTransportRefusesWrongReceivers(t *testing.T) {
	c := newTCPCluster(t, nil, 1)
	c.leader()
	address := c.tcp.targets[1]
	sender := NewTransport(TransportConfig{Resolve: func(string, uint64) (string, error) { return address, nil }})
	t.Cleanup(sender.Close)
	for _, test := range []struct {
		group string
		to    uint64
		ok    bool
	}{{"books", 1, true}, {"books", 7, false}, {"films", 1, false}} {
		err := sender.Network(test.group).Send(t.Context(), &raftpb.Message{To: &test.to, From: proto.Uint64(2)})
		if (err == nil) != test.ok {
			t.Errorf("group %s on server %d: %v", test.group, test.to, err)
		}
	}
}

// Anybody can reach the port. Nothing that arrives there may stop the server or
// take its memory.
func TestTransportSurvivesStrangers(t *testing.T) {
	c := newTCPCluster(t, nil, 1)
	c.leader()
	hello := magic + "\x00\x00\x00\x00\x00\x00\x00\x01\x00\x05books"
	for _, text := range []string{
		"", "GET / HTTP/1.1\r\n\r\n", magic, magic + "\x00\x00", strings.Repeat("\xff", 1000), hello,
		hello + "\xff\xff\xff\xff\xff\xff\xff\xff", hello + "\x00\x00\x00\x00\x00\x00\x00\x03abc",
		hello + "\x00\x00\x00\x00\x00\x00\x00\x00", hello + "\x00\x00\x00",
	} {
		connection, err := net.Dial("tcp", c.tcp.targets[1])
		must(t, err)
		_, err = connection.Write([]byte(text))
		must(t, err)
		if text != hello { // waits for messages
			_ = connection.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, err := io.ReadAll(connection); errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
				t.Errorf("the server waits for ever after %q", text[:min(len(text), 50)])
			}
		}
		_ = connection.Close()
	}
	c.write("a")
}

func isTimeout(err error) bool {
	var timeout net.Error
	return errors.As(err, &timeout) && timeout.Timeout()
}
