package tck

import (
	"fmt"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// parseProcField splits a "(name :: TYPE?, name2 :: TYPE)" list into ordered name/type pairs.
func parseProcField(section string) ([][2]string, error) {
	section = strings.TrimSpace(section)
	if len(section) == 0 || section[0] != '(' {
		return nil, fmt.Errorf("tck: expected '(' in procedure field %q", section)
	}
	end := strings.LastIndexByte(section, ')')
	if end < 0 {
		return nil, fmt.Errorf("tck: missing ')' in procedure field %q", section)
	}
	inner := strings.TrimSpace(section[1:end])
	var out [][2]string
	if inner == "" {
		return out, nil
	}
	for _, item := range strings.Split(inner, ",") {
		item = strings.TrimSpace(item)
		parts := strings.SplitN(item, "::", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("tck: malformed procedure field %q", item)
		}
		name := strings.TrimSpace(parts[0])
		typ := strings.TrimSuffix(strings.TrimSpace(parts[1]), "?")
		out = append(out, [2]string{name, typ})
	}
	return out, nil
}

// registerProcedureStep parses a "there exists a procedure <name>(args) :: (outs):" step plus its
// data table and registers the procedure with the engine.
func registerProcedureStep(text, body string) error {
	rest := text
	if i := strings.Index(rest, "procedure"); i >= 0 {
		rest = rest[i+len("procedure"):]
	}
	rest = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), ":"))

	nameEnd := strings.IndexAny(rest, "(")
	if nameEnd < 0 {
		return fmt.Errorf("tck: cannot find procedure signature in %q", text)
	}
	name := strings.TrimSpace(rest[:nameEnd])
	sig := rest[nameEnd:]

	// Split into the argument list and (after ") :: (") the output list. Neither section has
	// nested parentheses, so the first closing paren ends the args section.
	closeIdx := strings.Index(sig, ")")
	if closeIdx < 0 {
		return fmt.Errorf("tck: malformed procedure signature %q", sig)
	}
	argsSec := sig[:closeIdx+1]
	var outsSec string
	if i := strings.Index(sig[closeIdx+1:], "("); i >= 0 {
		outsSec = sig[closeIdx+1+i:]
	}
	sigArgs, err := parseProcField(argsSec)
	if err != nil {
		return err
	}
	sigOuts, err := parseProcField(outsSec)
	if err != nil {
		return err
	}

	var args []cypher.ProcParam
	for _, a := range sigArgs {
		args = append(args, cypher.ProcParam{Name: a[0], Type: a[1]})
	}
	var outs []cypher.ProcOut
	for _, o := range sigOuts {
		outs = append(outs, cypher.ProcOut{Name: o[0], Type: o[1]})
	}

	// Parse the data table. The first row is the header (arg names then output names); the rest are rows.
	header := false
	var rows [][]any
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := splitTableRow(line)
		if !header {
			header = true
			continue // header row: column names already captured from the signature
		}
		row := make([]any, len(cells))
		for i, c := range cells {
			v, ok := parseParamScalar(strings.TrimSpace(c))
			if !ok {
				row[i] = nil
			} else {
				row[i] = v
			}
		}
		rows = append(rows, row)
	}

	cypher.RegisterRowTable(name, args, outs, rows)
	return nil
}

// splitTableRow splits a "| a | b |" line into trimmed cells.
func splitTableRow(line string) []string {
	line = strings.TrimPrefix(strings.TrimSpace(line), "|")
	line = strings.TrimSuffix(line, "|")
	parts := strings.Split(line, "|")
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = strings.TrimSpace(p)
	}
	return out
}
