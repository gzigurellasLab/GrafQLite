package cypher

import "github.com/gzigurellasLab/GrafQLite/internal/graph"

// pathNames returns the names that the query gives to the whole path. There
// are two in q = ANY SHORTEST (p = (a)-->+(b)).
func (p Pattern) pathNames() []string {
	var names []string
	for _, name := range []string{p.PathVar, p.SubpathVar} {
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}

// namePaths stores the path of each frame under the names of the pattern.
func (p Pattern) namePaths(frames []matchFrame) {
	for _, name := range p.pathNames() {
		for i := range frames {
			frames[i].r[name] = PathValue(append([]any(nil), frames[i].path...))
		}
	}
}

// repeatsNode reports whether two nodes of the path have the same name.
func (p Pattern) repeatsNode() bool {
	seen := map[string]bool{}
	for part := &p; part != nil; part = part.Prefix {
		for _, element := range part.Elements {
			node, ok := element.(NodeElem)
			if !ok || node.Var == "" {
				continue
			}
			if seen[node.Var] {
				return true
			}
			seen[node.Var] = true
		}
	}
	return false
}

// asPart returns the pattern as the beginning of a longer one. The name and
// the selector belong to the whole path.
func (p Pattern) asPart() Pattern {
	p.PathVar = ""
	p.PathSelector, p.PathSelectorCount, p.PathSelectorCountExpr = "", 0, nil
	return p
}

func visitsNodeTwice(path []any) bool {
	seen := map[uint64]bool{}
	for _, element := range path {
		if node, ok := element.(*graph.Node); ok && node != nil {
			if seen[node.ID] {
				return true
			}
			seen[node.ID] = true
		}
	}
	return false
}
