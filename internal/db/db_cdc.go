package db

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

type storedCDCChange struct {
	DatabaseID     string             `json:"databaseId"`
	DatabaseName   string             `json:"databaseName"`
	Mode           string             `json:"mode"`
	CommitTime     string             `json:"commitTime"`
	Origin         *storedOrigin      `json:"origin,omitempty"` // nil in older files
	Before         []byte             `json:"before"`
	After          []byte             `json:"after"`
	KeyConstraints []cdcKeyConstraint `json:"keyConstraints,omitempty"`
}

type cdcKeyConstraint struct {
	Label      string   `json:"label"`
	EntityType string   `json:"entityType"`
	Properties []string `json:"properties"`
}

// ChangeCaptureMode reports the mode persisted in this native single-file
// database. Directory-backed legacy stores do not yet have an in-file CDC log.
func (d *DB) ChangeCaptureMode() string {
	if store, ok := d.ds.(*storage.SingleFileStore); ok {
		return store.ChangeCaptureMode()
	}
	return "OFF"
}

// SetChangeCaptureMode configures optional CDC for a native .gqlite file.
// Capturing is opt-in because retained events consume space in the primary
// database file. FULL and DIFF follow Neo4j's event-state modes.
func (d *DB) SetChangeCaptureMode(mode string) error {
	if err := d.ensureWritable(); err != nil {
		return err
	}
	store, ok := d.ds.(*storage.SingleFileStore)
	if !ok {
		return fmt.Errorf("change capture is supported only for native single-file databases")
	}
	d.accessMu.Lock()
	defer d.accessMu.Unlock()
	return store.SetChangeCaptureMode(mode)
}

func (d *DB) commitTxWithChangeCapture(origin transactionOrigin, base uint64, before, after *graph.Graph, delta []storage.Mutation) error {
	d.known.add(delta)
	store, ok := d.ds.(*storage.SingleFileStore)
	if !ok || store.ChangeCaptureMode() == "OFF" {
		return d.ds.CommitTx(base, delta)
	}
	payload, err := encodeStoredCDCChange(d, store.ChangeCaptureMode(), origin, before, after, delta)
	if err != nil {
		return err
	}
	return store.CommitTxWithChanges(base, delta, payload)
}

func encodeStoredCDCChange(database *DB, mode string, origin transactionOrigin, before, after *graph.Graph, delta []storage.Mutation) ([]byte, error) {
	nodeIDs, relationshipIDs := storage.MutationEntityIDs(delta)
	ends := map[uint64]struct{}{} // of relationships, in both states so that they do not look new or deleted
	for _, source := range []*graph.Graph{before, after} {
		for _, id := range relationshipIDs {
			if rel := source.Rel(id); rel != nil {
				ends[rel.Start], ends[rel.End] = struct{}{}, struct{}{}
			}
		}
	}
	beforeProjection, err := cdcGraphProjection(before, nodeIDs, relationshipIDs, ends)
	if err != nil {
		return nil, fmt.Errorf("capture CDC before-state: %w", err)
	}
	afterProjection, err := cdcGraphProjection(after, nodeIDs, relationshipIDs, ends)
	if err != nil {
		return nil, fmt.Errorf("capture CDC after-state: %w", err)
	}
	change := storedCDCChange{
		DatabaseID:     database.Info().ID,
		DatabaseName:   database.databaseName,
		Mode:           mode,
		CommitTime:     time.Now().UTC().Format(time.RFC3339Nano),
		Before:         storage.MarshalBytes(beforeProjection),
		After:          storage.MarshalBytes(afterProjection),
		Origin:         origin.stored(),
		KeyConstraints: database.cdcKeyConstraints(),
	}
	return json.Marshal(change)
}

// cdcGraphProjection copies the changed elements of a graph, and the nodes at
// the ends of changed relationships.
func cdcGraphProjection(source *graph.Graph, nodeIDs, relationshipIDs []uint64, ends map[uint64]struct{}) (*graph.Graph, error) {
	projection := graph.New()
	neededNodes := maps.Clone(ends)
	for _, id := range nodeIDs {
		neededNodes[id] = struct{}{}
	}
	for id := range neededNodes {
		node := source.Node(id)
		if node == nil {
			continue
		}
		if err := projection.AdoptNode(id, append([]string(nil), node.Labels...), cloneCDCProperties(node.Props)); err != nil {
			return nil, err
		}
	}
	for _, id := range relationshipIDs {
		rel := source.Rel(id)
		if rel == nil {
			continue
		}
		if err := projection.AdoptRel(id, rel.Type, rel.Start, rel.End, cloneCDCProperties(rel.Props)); err != nil {
			return nil, err
		}
	}
	return projection, nil
}

func cloneCDCProperties(props map[string]any) map[string]any {
	if props == nil {
		return nil
	}
	copy := make(map[string]any, len(props))
	for key, value := range props {
		copy[key] = value
	}
	return copy
}

func (d *DB) cdcStore() (*storage.SingleFileStore, error) {
	store, ok := d.ds.(*storage.SingleFileStore)
	if !ok || store.ChangeCaptureMode() == "OFF" {
		return nil, captureError(captureDisabled, "51N68")
	}
	return store, nil
}

func (d *DB) CDCCurrentID() (string, error) {
	store, err := d.cdcStore()
	if err != nil {
		return "", err
	}
	lsn, _ := store.Snapshot()
	return d.cursorAfter(store, lsn), nil
}

// cursorAfter writes the cursor after a whole transaction.
func (d *DB) cursorAfter(store *storage.SingleFileStore, lsn uint64) string {
	return changeCursor{d.Info().ID, store.ChangeCaptureEpoch(), lsn, wholeTransaction}.String()
}

func (d *DB) CDCCurrentCommitTime() (time.Time, bool, error) {
	store, err := d.cdcStore()
	if err != nil {
		return time.Time{}, false, err
	}
	_, last, captured := store.ChangeBatchEnds()
	if !captured {
		return time.Time{}, false, nil
	}
	var change storedCDCChange
	if err := json.Unmarshal(last.Data, &change); err != nil {
		return time.Time{}, false, fmt.Errorf("decode latest change batch: %w", err)
	}
	commitTime, err := time.Parse(time.RFC3339Nano, change.CommitTime)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("decode latest change commit time: %w", err)
	}
	return commitTime, true, nil
}

func (d *DB) CDCEarliestID() (string, error) {
	store, err := d.cdcStore()
	if err != nil {
		return "", err
	}
	current, _ := store.Snapshot()
	earliest := current
	if first, _, captured := store.ChangeBatchEnds(); captured {
		earliest = first.LSN - 1
	}
	return d.cursorAfter(store, earliest), nil
}

// CDCTranslateID rebinds a well-formed cursor from another database or CDC
// epoch to this database while preserving its transaction-log position. The
// standalone file retains CDC batches, so the encoded log sequence is the
// portable position; reject positions beyond the target file's committed LSN.
func (d *DB) CDCTranslateID(from string) (string, error) {
	store, err := d.cdcStore()
	if err != nil {
		return "", err
	}
	cursor, err := parseChangeCursor(from)
	if err != nil {
		return "", err
	}
	current, _ := store.Snapshot()
	if cursor.lsn > current {
		return "", captureError(futureIdentifier, "52N30")
	}
	cursor.database, cursor.epoch = d.Info().ID, store.ChangeCaptureEpoch()
	return cursor.String(), nil
}

func (d *DB) CDCQuery(from string, selectors []any) ([][]any, error) {
	store, err := d.cdcStore()
	if err != nil {
		return nil, err
	}
	current, _ := store.Snapshot()
	start := changeCursor{d.Info().ID, store.ChangeCaptureEpoch(), current, wholeTransaction}
	if from != "" {
		cursor, err := parseChangeCursor(from)
		if err != nil {
			return nil, err
		}
		if cursor.database != start.database {
			return nil, captureError(invalidIdentifier, "52N31", from)
		}
		if cursor.epoch != start.epoch { // the capture was off since then
			return nil, captureError(invalidIdentifier, "52N29")
		}
		start = cursor
		if start.lsn > current {
			return nil, captureError(futureIdentifier, "52N30")
		}
	}
	wanted, err := parseChangeSelectors(selectors)
	if err != nil {
		return nil, err
	}
	batches, removed := store.ChangeBatchesAfter(max(start.lsn, 1)-1), store.RemovedChanges()
	if start.lsn < removed || start.lsn == removed && start.sequence != wholeTransaction {
		return nil, captureError(scanFailure, "52N38")
	}
	var rows [][]any
	for _, batch := range batches {
		var change storedCDCChange
		if err := json.Unmarshal(batch.Data, &change); err != nil {
			return nil, fmt.Errorf("decode change batch %d: %w", batch.LSN, err)
		}
		before, err := storage.Unmarshal(change.Before)
		if err != nil {
			return nil, fmt.Errorf("decode change batch %d before-state: %w", batch.LSN, err)
		}
		after, err := storage.Unmarshal(change.After)
		if err != nil {
			return nil, fmt.Errorf("decode change batch %d after-state: %w", batch.LSN, err)
		}
		events := capturedChange{d.databaseName, change.Mode, change.KeyConstraints, before, after}.events()
		if start.lsn == batch.LSN && start.sequence >= int64(len(events)) {
			return nil, captureError(invalidIdentifier, "52N32", from, start.sequence)
		}
		metadata, err := change.metadata()
		if err != nil {
			return nil, fmt.Errorf("change batch %d: %w", batch.LSN, err)
		}
		for index, event := range events {
			sequence := int64(index)
			if start.includes(batch.LSN, sequence) {
				continue
			}
			if len(wanted) > 0 && !slices.ContainsFunc(wanted, func(s changeSelector) bool { return s.matches(event, metadata) }) {
				continue
			}
			id := changeCursor{start.database, start.epoch, batch.LSN, sequence}.String()
			rows = append(rows, []any{id, int64(batch.LSN), sequence, metadata, event.value})
		}
	}
	return rows, nil
}
