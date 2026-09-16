package db

import (
	"errors"
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/cypher"
	"github.com/gzigurella/GrafQLite/internal/graph"
	"github.com/gzigurella/GrafQLite/internal/storage"
	"os"
	"regexp"
	"sort"
	"strings"
)

func (d *DB) Query(src string) (*cypher.Result, error) {
	return d.QueryParams(src, nil)
}

// QueryParams parses and executes a Cypher statement with query parameters.
func (d *DB) QueryParams(src string, p cypher.Params) (*cypher.Result, error) {
	params := make(cypher.Params, len(p)+1)
	for key, value := range p {
		params[key] = value
	}
	if _, ok := params["__gql.databaseInfo"]; !ok {
		params["__gql.databaseInfo"] = map[string]any{
			"id":           d.info.ID,
			"name":         "gql",
			"creationDate": d.info.CreationDate,
		}
	}
	if _, ok := params["__gql.statsIndexes"]; !ok {
		indexes, constraints := d.statsSchemaRows()
		params["__gql.statsIndexes"] = indexes
		params["__gql.statsConstraints"] = constraints
	}
	p = params
	if result, handled, err := d.querySchemaStatement(src); handled {
		return result, err
	}
	if result, handled, err := d.queryAdministration(src, p); handled {
		return result, err
	}
	q, err := cypher.Parse(src)
	if err != nil {
		return nil, err
	}
	if cypher.HasCreate(q) {
		if err := d.ensureWritable(); err != nil {
			return &cypher.Result{}, err
		}
		d.constraintsMu.RLock()
		defer d.constraintsMu.RUnlock()
		// Multi-writer: execute on a private clone with no global lock held (writers run concurrently), then
		// commit optimistically. On a write conflict we retry against a fresh snapshot; bounded so a livelock
		// cannot spin forever.
		// Conflicts are transient (a retried CREATE re-clones a fresh base and allocates new IDs), so we retry
		// until success. The cap is only a safety bound against pathological livelock; finite workloads always
		// terminate well before it because each retry advances the base past prior concurrent commits.
		const maxAttempts = 100_000
		var lastErr error
		for range maxAttempts {
			// Capture the base version and its graph atomically so they can never skew apart; a skewed pair would let a
			// writer re-allocate an ID another commit just created and pass conflict detection (a lost update).
			base, before := d.ds.Snapshot()
			next := graph.Clone(before)
			res, err := cypher.ExecParams(next, q, p)
			if err != nil {
				return res, err // failed write: nothing is logged or applied
			}
			if err := validateConstraints(next, d.constraints); err != nil {
				return res, err
			}
			delta := storage.DiffGraphs(before, next)
			if len(delta) == 0 && os.Getenv("GDB_DBG_COMMIT") != "" {
				fmt.Fprintf(os.Stderr, "EMPTY-DELTA write base=%d beforeNodes=%d nextNodes=%d\n", base, before.NodeCount(), next.NodeCount())
			}
			cerr := d.ds.CommitTx(base, delta)
			if cerr == nil {
				return res, nil
			}
			lastErr = cerr
			if !errors.Is(cerr, storage.ErrConflict) {
				return res, cerr // non-conflict error: do not retry
			}
			// conflict: another commit touched our write set; loop to rebase and try again
		}
		return nil, lastErr
	}
	// Read: run against a consistent MVCC snapshot of the committed state. No lock is taken, so concurrent
	// reads never block each other or writers.
	snap := d.Begin()
	res, err := cypher.ExecParams(snap.g, q, p)
	return res, err
}

// showAdminPipeline applies the read-only projection clauses commonly
// used with Neo4j's SHOW table outputs. Keep this separate from the
// Cypher parser: SHOW is an administrative table source, not a graph clause,
// but its YIELD/WHERE/RETURN/ORDER BY tail still has observable semantics.
func showAdminPipeline(src, prefix string, source *cypher.Result) (*cypher.Result, bool, error) {
	text := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(src), ";"))
	if len(text) < len(prefix) || !strings.EqualFold(text[:len(prefix)], prefix) {
		return nil, false, nil
	}
	rest := strings.TrimSpace(text[len(prefix):])
	returnAt := indexFold(rest, " RETURN ")
	hasReturn := returnAt >= 0
	yieldText := rest
	returnText := ""
	if hasReturn {
		yieldText = strings.TrimSpace(rest[:returnAt])
		returnText = strings.TrimSpace(rest[returnAt+len(" RETURN "):])
	}
	orderText := ""
	orderSource := &returnText
	if !hasReturn {
		orderSource = &yieldText
	}
	if orderAt := indexFold(*orderSource, " ORDER BY "); orderAt >= 0 {
		orderText = strings.TrimSpace((*orderSource)[orderAt+len(" ORDER BY "):])
		*orderSource = strings.TrimSpace((*orderSource)[:orderAt])
	}
	whereText := ""
	if whereAt := indexFold(yieldText, " WHERE "); whereAt >= 0 {
		whereText = strings.TrimSpace(yieldText[whereAt+len(" WHERE "):])
		yieldText = strings.TrimSpace(yieldText[:whereAt])
	}
	if !hasReturn {
		returnText = yieldText
	}

	available := make(map[string]int, len(source.Columns))
	for i, column := range source.Columns {
		available[column] = i
	}
	selected, err := parseShowSelectors(yieldText, available)
	if err != nil {
		return nil, true, err
	}
	rows := make([]map[string]any, 0, len(source.Rows))
	for _, row := range source.Rows {
		values := make(map[string]any, len(source.Columns))
		for i, column := range source.Columns {
			if i < len(row) {
				values[column] = row[i]
			}
		}
		if whereText != "" && !showProcedureWhere(values, whereText) {
			continue
		}
		projected := make(map[string]any, len(selected))
		for _, selector := range selected {
			projected[selector.alias] = values[selector.source]
		}
		rows = append(rows, projected)
	}
	returned, err := parseShowSelectors(returnText, nil)
	if err != nil {
		return nil, true, err
	}
	if orderText != "" {
		order, descending, err := parseShowOrder(orderText)
		if err != nil {
			return nil, true, err
		}
		sort.SliceStable(rows, func(i, j int) bool {
			left, right := fmt.Sprint(rows[i][order]), fmt.Sprint(rows[j][order])
			if descending {
				return left > right
			}
			return left < right
		})
	}
	result := &cypher.Result{}
	for _, selector := range returned {
		result.Columns = append(result.Columns, selector.alias)
	}
	for _, row := range rows {
		out := make([]any, len(returned))
		for i, selector := range returned {
			out[i] = row[selector.source]
		}
		result.Rows = append(result.Rows, out)
		result.RawRows = append(result.RawRows, out)
	}
	return result, true, nil
}

// ShowAdminPipeline applies the same projection/filter/order semantics used
// by the database's SHOW views to an administrative result owned by another
// package, such as Bolt user administration.
func ShowAdminPipeline(src, prefix string, source *cypher.Result) (*cypher.Result, bool, error) {
	return showAdminPipeline(src, prefix, source)
}

type showSelector struct{ source, alias string }

func parseShowSelectors(text string, available map[string]int) ([]showSelector, error) {
	if strings.TrimSpace(text) == "*" {
		if available == nil {
			return nil, fmt.Errorf("cypher: SHOW PROCEDURES RETURN * requires YIELD columns")
		}
		out := make([]showSelector, 0, len(available))
		for column := range available {
			out = append(out, showSelector{source: column, alias: column})
		}
		sort.Slice(out, func(i, j int) bool { return available[out[i].source] < available[out[j].source] })
		return out, nil
	}
	var out []showSelector
	for _, item := range strings.Split(text, ",") {
		fields := strings.Fields(strings.TrimSpace(item))
		if len(fields) == 0 || len(fields) > 3 || (len(fields) == 3 && !strings.EqualFold(fields[1], "AS")) {
			return nil, fmt.Errorf("cypher: invalid SHOW PROCEDURES selector %q", item)
		}
		selector := showSelector{source: fields[0], alias: fields[0]}
		if len(fields) == 3 {
			selector.alias = fields[2]
		}
		if available != nil {
			if _, ok := available[selector.source]; !ok {
				return nil, fmt.Errorf("cypher: unknown SHOW PROCEDURES column %q", selector.source)
			}
		}
		out = append(out, selector)
	}
	return out, nil
}

func showProcedureWhere(values map[string]any, expression string) bool {
	if match := regexp.MustCompile(`(?is)^([A-Za-z_][A-Za-z0-9_]*)\s*=\s*['"]([^'"]*)['"]$`).FindStringSubmatch(strings.TrimSpace(expression)); match != nil {
		return fmt.Sprint(values[match[1]]) == match[2]
	}
	if match := regexp.MustCompile(`(?is)^([A-Za-z_][A-Za-z0-9_]*)\s+IN\s*\[(.*)\]$`).FindStringSubmatch(strings.TrimSpace(expression)); match != nil {
		for _, item := range strings.Split(match[2], ",") {
			item = strings.Trim(strings.TrimSpace(item), "'\"")
			if fmt.Sprint(values[match[1]]) == item {
				return true
			}
		}
	}
	return false
}

func parseShowOrder(text string) (string, bool, error) {
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) == 0 || len(fields) > 2 {
		return "", false, fmt.Errorf("cypher: invalid SHOW PROCEDURES ORDER BY")
	}
	return fields[0], len(fields) == 2 && strings.EqualFold(fields[1], "DESC"), nil
}

func indexFold(text, needle string) int {
	return strings.Index(strings.ToLower(text), strings.ToLower(needle))
}

// Begin starts a read transaction, capturing an MVCC snapshot of the current committed state: an immutable
// graph reference plus the commit LSN at which it was taken. Reads run against this frozen view; commits that
// land after Begin() are invisible to it (snapshot isolation). The returned Snapshot is safe for concurrent use.
