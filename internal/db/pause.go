package db

import "fmt"

// PauseReplication stops or continues the changes of a database on this
// server, which has to have a secondary. It returns the new state. A pause ends
// when the server starts again, and when the copy becomes a primary.
func (m *Manager) PauseReplication(name string, pause bool) (string, error) {
	canonical := m.CanonicalName(m.FoldName(name))
	m.mu.RLock()
	database := m.topology.Databases[canonical]
	var member ClusterMember
	here := false
	if database != nil && m.InCluster() {
		member, here = database.On(m.localServerIDLocked())
	}
	m.mu.RUnlock()
	if !here || member.Primary {
		return "", fmt.Errorf("Database '%s' has no secondary on this server.", name)
	}
	if err := m.cluster.view.PauseCopy(database.ID, pause); err != nil {
		return "", err
	}
	if pause {
		return "Paused", nil
	}
	return "Running", nil
}
