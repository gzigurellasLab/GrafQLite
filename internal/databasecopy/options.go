package databasecopy

import (
	"fmt"
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Options says what the copy has. Without any, it has all nodes and
// relationships with the same IDs.
type Options struct {
	OnlyNodesWithLabels, IgnoreNodesWithLabels               []string
	OnlyRelationshipsWithTypes, IgnoreRelationshipsWithTypes []string
	SkipLabels, SkipProperties                               []string
	OnlyNodeProperties, SkipNodeProperties                   []Property
	OnlyRelationshipProperties, SkipRelationshipProperties   []Property
	CompactIDs                                               bool // the IDs of the copy have no gaps

	CopySchema      bool
	SchemaDirectory string // for a file with the schema, if the copy has none. "" is for no file
}

func (o *Options) check() error {
	for _, pair := range []struct {
		first, second  string
		given, givenTo bool
	}{
		{"--copy-only-nodes-with-labels", "--ignore-nodes-with-labels", o.OnlyNodesWithLabels != nil, o.IgnoreNodesWithLabels != nil},
		{"--copy-only-relationships-with-types", "--ignore-relationships-with-types", o.OnlyRelationshipsWithTypes != nil, o.IgnoreRelationshipsWithTypes != nil},
		{"--skip-properties", "--copy-only-node-properties", o.SkipProperties != nil, o.OnlyNodeProperties != nil},
		{"--skip-properties", "--skip-node-properties", o.SkipProperties != nil, o.SkipNodeProperties != nil},
		{"--skip-properties", "--copy-only-relationship-properties", o.SkipProperties != nil, o.OnlyRelationshipProperties != nil},
		{"--skip-properties", "--skip-relationship-properties", o.SkipProperties != nil, o.SkipRelationshipProperties != nil},
		{"--skip-node-properties", "--copy-only-node-properties", o.SkipNodeProperties != nil, o.OnlyNodeProperties != nil},
		{"--skip-relationship-properties", "--copy-only-relationship-properties", o.SkipRelationshipProperties != nil, o.OnlyRelationshipProperties != nil},
	} {
		if pair.given && pair.givenTo {
			return fmt.Errorf("%s and %s exclude each other", pair.first, pair.second)
		}
	}
	return nil
}

// keepsNode decides with the labels that a node has in the source.
func (o *Options) keepsNode(labels []string) bool {
	among := func(names []string) bool {
		return slices.ContainsFunc(labels, func(label string) bool { return slices.Contains(names, label) })
	}
	return (o.OnlyNodesWithLabels == nil || among(o.OnlyNodesWithLabels)) && !among(o.IgnoreNodesWithLabels)
}

func (o *Options) keepsRelationship(kind string) bool {
	return (o.OnlyRelationshipsWithTypes == nil || slices.Contains(o.OnlyRelationshipsWithTypes, kind)) &&
		!slices.Contains(o.IgnoreRelationshipsWithTypes, kind)
}

func (o *Options) labels(labels []string) []string {
	return slices.DeleteFunc(slices.Clone(labels), func(label string) bool { return slices.Contains(o.SkipLabels, label) })
}

// keptProperties returns the properties that are in the copy. The names are the
// labels of a node, or the type of a relationship.
func (o *Options) keptProperties(names []string, all graph.Properties, only, skip []Property) graph.Properties {
	restricted := slices.ContainsFunc(only, func(p Property) bool { return slices.Contains(names, p.Name) })
	if !restricted && skip == nil && o.SkipProperties == nil {
		return all
	}
	listed := func(list []Property, key string) bool {
		return slices.ContainsFunc(list, func(p Property) bool { return p.Property == key && slices.Contains(names, p.Name) })
	}
	kept := graph.Properties{}
	for key, value := range all {
		if (!restricted || listed(only, key)) && !listed(skip, key) && !slices.Contains(o.SkipProperties, key) {
			kept[key] = value
		}
	}
	return kept
}
