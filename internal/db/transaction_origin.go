package db

import (
	"fmt"
	"maps"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/bolt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// transactionOrigin tells where a transaction comes from, for captured changes.
type transactionOrigin struct {
	started    time.Time
	connection map[string]any // nil in a program that embeds the database
	metadata   map[string]any // a procedure can change it until the commit
}

func originOfTransaction(params cypher.Params, started time.Time) transactionOrigin {
	origin := transactionOrigin{started: started}
	origin.connection, _ = params["__gql.connection"].(map[string]any)
	origin.metadata, _ = params[cypher.TransactionMetadataParam].(map[string]any)
	return origin
}

// storedValues is the version of the Bolt protocol that stored metadata has.
var storedValues = bolt.DialectFor(6, 1)

// storedOrigin is a transactionOrigin in the file.
type storedOrigin struct {
	Started           time.Time `json:"startTime"`
	User              string    `json:"user,omitempty"`
	AuthenticatedUser string    `json:"authenticatedUser,omitempty"`
	ConnectionType    string    `json:"connectionType"`
	Client            string    `json:"client,omitempty"`
	Server            string    `json:"server,omitempty"`
	ServerID          string    `json:"serverId,omitempty"`
	Metadata          []byte    `json:"metadata,omitempty"` // as the Bolt protocol sends it
}

func (o transactionOrigin) stored() *storedOrigin {
	text := func(name string) string {
		value, _ := o.connection[name].(string)
		return value
	}
	stored := &storedOrigin{
		Started: o.started.UTC(), User: text("username"), AuthenticatedUser: text("authenticatedUser"), ConnectionType: "embedded",
		Client: text("clientAddress"), Server: text("serverAddress"), ServerID: text("serverId"),
	}
	if o.connection != nil {
		stored.ConnectionType = text("connector")
	}
	if len(o.metadata) != 0 {
		packer := bolt.NewPacker()
		storedValues.Encode(packer, o.metadata)
		stored.Metadata = packer.Bytes()
	}
	return stored
}

// metadata describes the transaction for a program that reads the changes.
// Changes from before the origin was stored have none.
func (c storedCDCChange) metadata() (map[string]any, error) {
	committed, err := time.Parse(time.RFC3339Nano, c.CommitTime)
	if err != nil {
		return nil, fmt.Errorf("decode commit time: %w", err)
	}
	result := map[string]any{
		"databaseId": c.DatabaseID, "databaseName": c.DatabaseName, "captureMode": c.Mode,
		"txCommitTime": cypher.NewDateTimeValue(committed), "txMetadata": map[string]any{},
		"executingUser": nil, "authenticatedUser": nil, "txStartTime": nil, "serverId": nil,
		"connectionType": nil, "connectionClient": nil, "connectionServer": nil,
	}
	if c.Origin == nil {
		return result, nil
	}
	maps.Copy(result, map[string]any{
		"executingUser": c.Origin.User, "authenticatedUser": c.Origin.AuthenticatedUser, "serverId": c.Origin.ServerID,
		"connectionType": c.Origin.ConnectionType, "connectionClient": c.Origin.Client, "connectionServer": c.Origin.Server,
		"txStartTime": cypher.NewDateTimeValue(c.Origin.Started),
	})
	if len(c.Origin.Metadata) != 0 {
		packed, err := bolt.NewUnpacker(c.Origin.Metadata).ReadValue()
		if err != nil {
			return nil, fmt.Errorf("decode transaction metadata: %w", err)
		}
		if result["txMetadata"], err = storedValues.Decode(packed); err != nil {
			return nil, fmt.Errorf("decode transaction metadata: %w", err)
		}
	}
	return result, nil
}
