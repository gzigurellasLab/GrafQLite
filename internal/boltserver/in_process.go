package boltserver

import (
	"net"
	"sync/atomic"
)

// Connection is the client's end of a connection inside this process.
type Connection struct {
	net.Conn
	user *atomic.Value
}

// User returns the name of the user who has logged in, if the server has users.
func (c *Connection) User() string {
	name, _ := c.user.Load().(string)
	return name
}

// Connect opens a connection for a client whose requests come to this process
// in another way, such as HTTP. The addresses are those of its requests. It has
// to log in like all others.
func (s *Server) Connect(client, server net.Addr) *Connection {
	ours, theirs := net.Pipe()
	end := &pipe{Conn: ours, local: server, remote: client}
	go s.serve(end, fromClient)
	return &Connection{theirs, &end.user}
}

// pipe is the server's end.
type pipe struct {
	net.Conn
	local, remote net.Addr
	user          atomic.Value
}

func (p *pipe) LocalAddr() net.Addr  { return p.local }
func (p *pipe) RemoteAddr() net.Addr { return p.remote }
