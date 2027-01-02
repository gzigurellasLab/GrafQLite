package db

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"sync"
)

// ClusterPort is a port that the servers of a cluster use among themselves.
type ClusterPort string

const (
	ClusterPortMessages ClusterPort = "CLUSTER"
	ClusterPortRaft     ClusterPort = "RAFT"
	ClusterPortBolt     ClusterPort = "INTRA_BOLT" // for transactions that a server passes
)

// ClusterConnection is a connection with another server.
type ClusterConnection struct {
	Inbound   bool
	Address   string // of the other side
	Encrypted bool
}

// CheckConnectivity tries the ports of the other servers, and returns the rows
// of dbms.cluster.checkConnectivity. An empty port or server stands for all.
// The function checkBolt tries the address of a ClusterPortBolt.
func (m *Manager) CheckConnectivity(port, server string, checkBolt func(address string) error) ([][]any, error) {
	ports := []ClusterPort{ClusterPortMessages, ClusterPortBolt, ClusterPortRaft}
	if port != "" {
		wanted := ClusterPort(strings.ToUpper(port))
		if !slices.Contains(ports, wanted) {
			return nil, fmt.Errorf("'%s' is not one of the ports %v.", port, ports)
		}
		ports = []ClusterPort{wanted}
	}
	m.mu.RLock()
	servers, own := cloneTopology(m.topology).Servers, m.localServerIDLocked()
	index := findManagedServer(m.topology, server)
	m.mu.RUnlock()
	if server != "" {
		if index < 0 {
			return nil, fmt.Errorf("Server '%s' does not exist.", server)
		}
		servers = servers[index : index+1]
	}
	if !m.InCluster() {
		return nil, nil
	}
	rows := make([][]any, 0, len(servers)*len(ports))
	var checks sync.WaitGroup
	for _, other := range servers {
		if other.State == "Dropped" || other.ID == own && server == "" {
			continue
		}
		for _, port := range ports {
			address := map[ClusterPort]string{
				ClusterPortMessages: other.ClusterAddress, ClusterPortRaft: other.RaftAddress, ClusterPortBolt: other.RoutingAddress,
			}[port]
			if address == "" {
				continue // the server does not use it
			}
			row := []any{other.ID, other.Name, other.Address, cmp.Or(other.ModeConstraint, "NONE"), string(port), address, "Success"}
			rows = append(rows, row)
			checks.Go(func() {
				var err error
				if port == ClusterPortBolt {
					err = checkBolt(address)
				} else {
					err = m.cluster.view.CheckConnection(other, port)
				}
				if err != nil {
					row[6] = "Failed: " + err.Error()
				}
			})
		}
	}
	checks.Wait()
	return rows, nil
}

// ClusterProtocols returns the rows of dbms.cluster.protocols.
func (m *Manager) ClusterProtocols() [][]any {
	if !m.InCluster() {
		return nil
	}
	var rows [][]any
	for _, one := range m.cluster.view.Connections() {
		direction, modifier := "outbound", ""
		if one.Inbound {
			direction = "inbound"
		}
		if one.Encrypted {
			modifier = "TLS"
		}
		rows = append(rows, []any{direction, one.Address, "raft", int64(1), modifier})
	}
	slices.SortFunc(rows, func(a, b []any) int {
		return cmp.Or(cmp.Compare(a[0].(string), b[0].(string)), cmp.Compare(a[1].(string), b[1].(string)))
	})
	return slices.CompactFunc(rows, slices.Equal) // each group has its own connection
}
