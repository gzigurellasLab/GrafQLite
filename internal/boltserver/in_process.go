package boltserver

import "net"

// Connect opens a connection for a client whose requests come to this process
// in another way, such as HTTP. The addresses are those of its requests. It has
// to log in like all others.
func (s *Server) Connect(client, server net.Addr) net.Conn {
	ours, theirs := net.Pipe()
	go s.serve(&pipe{ours, server, client}, fromClient)
	return theirs
}

// pipe is the end of a connection inside this process.
type pipe struct {
	net.Conn
	local, remote net.Addr
}

func (p *pipe) LocalAddr() net.Addr  { return p.local }
func (p *pipe) RemoteAddr() net.Addr { return p.remote }
