package cypher

import (
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func containsString(values []string, want string) bool { return slices.Contains(values, want) }

func nodeHasAnyLabel(node *graph.Node, labels []string) bool {
	return len(labels) == 0 || slices.ContainsFunc(labels, func(label string) bool { return hasLabel(node.Labels, label) })
}

func hasLabel(labels []string, want string) bool { return slices.Contains(labels, want) }
