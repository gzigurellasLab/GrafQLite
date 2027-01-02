package db

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

type storedCDCChange struct {
	DatabaseID     string             `json:"databaseId"`
	DatabaseName   string             `json:"databaseName"`
	Mode           string             `json:"mode"`
	CommitTime     string             `json:"commitTime"`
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

func (d *DB) commitTxWithChangeCapture(base uint64, before, after *graph.Graph, delta []storage.Mutation) error {
	d.known.add(delta)
	store, ok := d.ds.(*storage.SingleFileStore)
	if !ok || store.ChangeCaptureMode() == "OFF" {
		return d.ds.CommitTx(base, delta)
	}
	payload, err := encodeStoredCDCChange(d, store.ChangeCaptureMode(), before, after, delta)
	if err != nil {
		return err
	}
	return store.CommitTxWithChanges(base, delta, payload)
}

func encodeStoredCDCChange(database *DB, mode string, before, after *graph.Graph, delta []storage.Mutation) ([]byte, error) {
	nodeIDs, relationshipIDs := storage.MutationEntityIDs(delta)
	beforeProjection, err := cdcGraphProjection(before, nodeIDs, relationshipIDs)
	if err != nil {
		return nil, fmt.Errorf("capture CDC before-state: %w", err)
	}
	afterProjection, err := cdcGraphProjection(after, nodeIDs, relationshipIDs)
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
		KeyConstraints: database.cdcKeyConstraints(),
	}
	return json.Marshal(change)
}

func cdcGraphProjection(source *graph.Graph, nodeIDs, relationshipIDs []uint64) (*graph.Graph, error) {
	projection := graph.New()
	neededNodes := make(map[uint64]struct{}, len(nodeIDs)+2*len(relationshipIDs))
	for _, id := range nodeIDs {
		if source.Node(id) != nil {
			neededNodes[id] = struct{}{}
		}
	}
	for _, id := range relationshipIDs {
		if rel := source.Rel(id); rel != nil {
			neededNodes[rel.Start] = struct{}{}
			neededNodes[rel.End] = struct{}{}
		}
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
	if !ok {
		return nil, fmt.Errorf("change capture is supported only for native single-file databases")
	}
	if store.ChangeCaptureMode() == "OFF" {
		return nil, fmt.Errorf("change capture is disabled")
	}
	return store, nil
}

func (d *DB) CDCCurrentID() (string, error) {
	store, err := d.cdcStore()
	if err != nil {
		return "", err
	}
	lsn, _ := store.Snapshot()
	return encodeCDCCursor(d.Info().ID, store.ChangeCaptureEpoch(), lsn), nil
}

func (d *DB) CDCCurrentCommitTime() (time.Time, bool, error) {
	store, err := d.cdcStore()
	if err != nil {
		return time.Time{}, false, err
	}
	batches := store.ChangeBatchesAfter(0)
	if len(batches) == 0 {
		return time.Time{}, false, nil
	}
	var change storedCDCChange
	if err := json.Unmarshal(batches[len(batches)-1].Data, &change); err != nil {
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
	if batches := store.ChangeBatchesAfter(0); len(batches) > 0 {
		earliest = batches[0].LSN - 1
	}
	return encodeCDCCursor(d.Info().ID, store.ChangeCaptureEpoch(), earliest), nil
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
	_, _, lsn, err := decodeAnyCDCCursor(from)
	if err != nil {
		return "", err
	}
	current, _ := store.Snapshot()
	if lsn > current {
		return "", fmt.Errorf("change identifier is ahead of the current database cursor")
	}
	return encodeCDCCursor(d.Info().ID, store.ChangeCaptureEpoch(), lsn), nil
}

func encodeCDCCursor(databaseID, epoch string, lsn uint64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(databaseID + ":" + epoch + ":" + strconv.FormatUint(lsn, 10)))
}

func decodeCDCCursor(cursor, databaseID, epoch string) (uint64, error) {
	decodedDatabaseID, decodedEpoch, lsn, err := decodeAnyCDCCursor(cursor)
	if err != nil {
		return 0, err
	}
	if decodedDatabaseID != databaseID || decodedEpoch != epoch {
		return 0, fmt.Errorf("change identifier does not belong to this database")
	}
	return lsn, nil
}

func decodeAnyCDCCursor(cursor string) (string, string, uint64, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", "", 0, fmt.Errorf("invalid change identifier")
	}
	parts := strings.Split(string(decoded), ":")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" {
		return "", "", 0, fmt.Errorf("invalid change identifier")
	}
	lsn, err := strconv.ParseUint(parts[2], 10, 64)
	if err != nil {
		return "", "", 0, fmt.Errorf("invalid change identifier")
	}
	return parts[0], parts[1], lsn, nil
}

func (d *DB) CDCQuery(from string, selectors []any) ([][]any, error) {
	store, err := d.cdcStore()
	if err != nil {
		return nil, err
	}
	current, _ := store.Snapshot()
	fromLSN := current
	if from != "" {
		fromLSN, err = decodeCDCCursor(from, d.Info().ID, store.ChangeCaptureEpoch())
		if err != nil {
			return nil, err
		}
		if fromLSN > current {
			return nil, fmt.Errorf("change identifier is ahead of the current database cursor")
		}
	}
	parsedSelectors, err := parseCDCSelectors(selectors)
	if err != nil {
		return nil, err
	}
	var rows [][]any
	for _, batch := range store.ChangeBatchesAfter(fromLSN) {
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
		metadata := map[string]any{
			"databaseId":   change.DatabaseID,
			"databaseName": change.DatabaseName,
			"captureMode":  change.Mode,
			"txCommitTime": change.CommitTime,
		}
		id := encodeCDCCursor(d.Info().ID, store.ChangeCaptureEpoch(), batch.LSN)
		for sequence, event := range events {
			if len(parsedSelectors) > 0 && !cdcEventMatchesAny(event, parsedSelectors) {
				continue
			}
			rows = append(rows, []any{id, int64(batch.LSN), int64(sequence), metadata, event})
		}
	}
	return rows, nil
}

type cdcSelector map[string]any

func parseCDCSelectors(values []any) ([]cdcSelector, error) {
	selectors := make([]cdcSelector, 0, len(values))
	for index, value := range values {
		selector, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("selector %d must be a MAP", index)
		}
		for key := range selector {
			switch key {
			case "select", "operation", "changesTo", "labels", "type", "elementId", "key", "start", "end":
			default:
				return nil, fmt.Errorf("unsupported CDC selector field %q", key)
			}
		}
		if selectKind, ok := selector["select"]; ok {
			value, ok := selectKind.(string)
			if !ok || (value != "e" && value != "n" && value != "r") {
				return nil, fmt.Errorf("selector %d has invalid select value", index)
			}
		}
		if operation, ok := selector["operation"]; ok {
			value, ok := operation.(string)
			if !ok || (value != "c" && value != "u" && value != "d") {
				return nil, fmt.Errorf("selector %d has invalid operation value", index)
			}
		}
		if key, exists := selector["key"]; exists {
			if _, ok := key.(map[string]any); !ok {
				return nil, fmt.Errorf("selector %d key must be a MAP", index)
			}
		}
		for _, endpointName := range []string{"start", "end"} {
			if raw, exists := selector[endpointName]; exists {
				if _, err := parseCDCNodeSelector(raw, index, endpointName); err != nil {
					return nil, err
				}
			}
		}
		selectors = append(selectors, cdcSelector(selector))
	}
	return selectors, nil
}

func parseCDCNodeSelector(value any, index int, name string) (cdcSelector, error) {
	selector, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("selector %d %s must be a MAP", index, name)
	}
	for key := range selector {
		switch key {
		case "select", "elementId", "key", "labels":
		default:
			return nil, fmt.Errorf("selector %d %s has unsupported field %q", index, name, key)
		}
	}
	if selected, exists := selector["select"]; exists {
		if selected != "n" {
			return nil, fmt.Errorf("selector %d %s select must be \"n\"", index, name)
		}
	}
	if key, exists := selector["key"]; exists {
		if _, ok := key.(map[string]any); !ok {
			return nil, fmt.Errorf("selector %d %s key must be a MAP", index, name)
		}
	}
	if labels, exists := selector["labels"]; exists {
		if _, ok := cdcStringList(labels); !ok {
			return nil, fmt.Errorf("selector %d %s labels must be a LIST<STRING>", index, name)
		}
	}
	return cdcSelector(selector), nil
}

func cdcEventMatchesAny(event map[string]any, selectors []cdcSelector) bool {
	for _, selector := range selectors {
		if cdcEventMatches(event, selector) {
			return true
		}
	}
	return false
}

func cdcEventMatches(event map[string]any, selector cdcSelector) bool {
	kind, _ := event["eventType"].(string)
	if selected, ok := selector["select"].(string); ok && selected != "e" && selected != kind {
		return false
	}
	if operation, ok := selector["operation"].(string); ok && event["operation"] != operation {
		return false
	}
	if elementID, ok := selector["elementId"].(string); ok && event["elementId"] != elementID {
		return false
	}
	if typ, ok := selector["type"].(string); ok && event["type"] != typ {
		return false
	}
	if requested, ok := selector["key"].(map[string]any); ok && !cdcKeyMatches(event["keys"], requested) {
		return false
	}
	for _, endpointName := range []string{"start", "end"} {
		if raw, exists := selector[endpointName]; exists {
			endpointSelector, err := parseCDCNodeSelector(raw, 0, endpointName)
			if err != nil || !cdcEndpointMatches(event[endpointName], endpointSelector) {
				return false
			}
		}
	}
	if requested, ok := selector["labels"]; ok {
		labels, ok := cdcStringList(requested)
		if !ok || !cdcLabelsMatch(event, labels) {
			return false
		}
	}
	if requested, ok := selector["changesTo"]; ok {
		keys, ok := cdcStringList(requested)
		if !ok || !cdcChangedPropertiesMatch(event, keys) {
			return false
		}
	}
	return true
}

func cdcKeyMatches(keys any, requested map[string]any) bool {
	if nodeKeys, ok := keys.(map[string]any); ok {
		for _, raw := range nodeKeys {
			if cdcKeyMapMatches(raw, requested) {
				return true
			}
		}
		return false
	}
	return cdcKeyMapMatches(keys, requested)
}

func cdcKeyMapMatches(raw any, requested map[string]any) bool {
	var candidates []any
	switch value := raw.(type) {
	case []any:
		candidates = value
	case map[string]any:
		candidates = []any{value}
	default:
		return false
	}
	for _, candidate := range candidates {
		properties, ok := candidate.(map[string]any)
		if !ok {
			continue
		}
		matched := true
		for name, value := range requested {
			if actual, exists := properties[name]; !exists || !reflect.DeepEqual(actual, value) {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func cdcEndpointMatches(endpoint any, selector cdcSelector) bool {
	current, ok := endpoint.(map[string]any)
	if !ok {
		return false
	}
	if elementID, ok := selector["elementId"].(string); ok && current["elementId"] != elementID {
		return false
	}
	if labels, exists := selector["labels"]; exists {
		requested, ok := cdcStringList(labels)
		if !ok || !cdcContainsAll(cdcAnyStrings(current["labels"]), requested) {
			return false
		}
	}
	if key, ok := selector["key"].(map[string]any); ok && !cdcKeyMatches(current["keys"], key) {
		return false
	}
	return true
}

func cdcStringList(value any) ([]string, bool) {
	switch values := value.(type) {
	case []string:
		return values, true
	case []any:
		result := make([]string, len(values))
		for index, item := range values {
			text, ok := item.(string)
			if !ok {
				return nil, false
			}
			result[index] = text
		}
		return result, true
	default:
		return nil, false
	}
}

func cdcLabelsMatch(event map[string]any, requested []string) bool {
	state, _ := event["state"].(map[string]any)
	for _, side := range []string{"before", "after"} {
		if raw, exists := state[side]; exists && raw != nil {
			if current, ok := raw.(map[string]any); ok {
				if cdcContainsAll(cdcAnyStrings(current["labels"]), requested) {
					return true
				}
			}
		}
	}
	return cdcContainsAll(cdcAnyStrings(event["labels"]), requested)
}

func cdcAnyStrings(value any) []string {
	values, _ := cdcStringList(value)
	return values
}

func cdcContainsAll(values, required []string) bool {
	set := make(map[string]bool, len(values))
	for _, value := range values {
		set[value] = true
	}
	for _, value := range required {
		if !set[value] {
			return false
		}
	}
	return true
}

func cdcChangedPropertiesMatch(event map[string]any, requested []string) bool {
	state, _ := event["state"].(map[string]any)
	changed := make(map[string]bool)
	for _, side := range []string{"before", "after"} {
		if raw, exists := state[side]; exists && raw != nil {
			if current, ok := raw.(map[string]any); ok {
				properties, _ := current["properties"].(map[string]any)
				for key := range properties {
					changed[key] = true
				}
			}
		}
	}
	for _, key := range requested {
		if !changed[key] {
			return false
		}
	}
	return true
}
