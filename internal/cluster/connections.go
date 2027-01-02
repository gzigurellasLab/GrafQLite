package cluster

import (
	"context"
	"errors"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// CheckConnection tries one of the ports of another server that package
// cluster uses.
func (n *Node) CheckConnection(server db.ManagedServer, port db.ClusterPort) error {
	ctx, cancel := context.WithTimeout(n.ctx, confirmationTimeout/6)
	defer cancel()
	if port == db.ClusterPortMessages {
		_, err := ask[status](ctx, n, server.ClusterAddress, "status", n.status())
		return err
	}
	catalogs := n.catalogs.Load()
	if catalogs.system == nil || n.systemMember() == nil {
		return errors.New("this server does not have the catalogs yet")
	}
	member, here := catalogs.system.On(server.ID)
	if !here {
		return errors.New("the server does not have the catalogs yet")
	}
	return n.systemMember().network.Check(ctx, member.Number)
}

// Connections returns those that the groups use.
func (n *Node) Connections() []db.ClusterConnection {
	var connections []db.ClusterConnection
	for _, one := range n.transport.Connections() {
		connections = append(connections, db.ClusterConnection(one))
	}
	return connections
}
