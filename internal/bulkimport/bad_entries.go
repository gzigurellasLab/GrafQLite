package bulkimport

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// badNode is the error for a node whose id another one has.
type badNode struct{ id nodeID }

func (b *badNode) Error() string { return fmt.Sprintf("another node has the id %v", b.id) }

// badRelationship is the error for a relationship without its type or a node.
type badRelationship struct {
	kind    string
	ids     [2]nodeID
	given   [2]bool
	missing string  // what the line does not have, or ""
	unknown *nodeID // the id that no node has, or nil
	matches int     // how many relationships an update or delete is for
}

func (b *badRelationship) Error() string {
	if b.missing != "" {
		return "the relationship has no " + b.missing
	}
	if b.unknown != nil {
		return fmt.Sprintf("no node has the id %v", *b.unknown)
	}
	if b.matches > 1 {
		return fmt.Sprintf("%d relationships have this type and these nodes, which needs more properties with {identifier:true} or --update-all-matching-relationships", b.matches)
	}
	return "no relationship has this type and these nodes"
}

// tooManyError is the error for more bad entries than the options allow.
type tooManyError struct {
	tolerance int64
	last      string
}

func (e *tooManyError) Error() string {
	return fmt.Sprintf("there are more than %d bad entries, the last one is %s", e.tolerance, e.last)
}

// skip returns the error for a line, or nil if the options let the import go on
// without it. Then the line is in the report.
func (i *importer) skip(path string, line int64, err error) error {
	var node *badNode
	var relationship *badRelationship
	allowed := errors.As(err, &node) && i.SkipDuplicateNodes || errors.As(err, &relationship) && i.SkipBadRelationships
	if !allowed || i.BadTolerance == 0 {
		return err
	}
	message := fmt.Sprintf("%s, line %d: %v", path, line, err)
	if i.counts.Skipped++; i.BadTolerance > 0 && i.counts.Skipped > i.BadTolerance {
		return &tooManyError{i.BadTolerance, message}
	}
	if i.SkipReport {
		return nil
	}
	entry := reportEntry{Message: message, Source: path, Line: line}
	if node != nil {
		entry.Problem, entry.Node = "DuplicateNode", reportID(node.id, true)
	} else {
		entry.Problem, entry.Relationship = "BadRelationship", &reportRelationship{
			Type:   optional(relationship.kind, relationship.kind != ""),
			Source: reportID(relationship.ids[0], relationship.given[0]), Target: reportID(relationship.ids[1], relationship.given[1]),
			Missing: relationship.missing != "",
		}
		if relationship.unknown != nil {
			entry.Relationship.Invalid = relationship.unknown.id
		}
	}
	if i.report == nil {
		if i.report, err = os.Create(i.ReportFile); err != nil {
			return fmt.Errorf("the report: %w", err)
		}
	}
	text, err := json.Marshal(entry)
	if err == nil {
		_, err = i.report.Write(append(text, '\n'))
	}
	return err
}

func (i *importer) closeReport() error {
	if i.report == nil {
		return nil
	}
	return i.report.Close()
}

// reportEntry is a line of the report. It has the fields that Neo4j writes.
type reportEntry struct {
	Problem      string              `json:"problem"`
	Message      string              `json:"message"`
	Source       string              `json:"source"`
	Line         int64               `json:"line"`
	Node         *reportNode         `json:"node,omitempty"`
	Relationship *reportRelationship `json:"relationship,omitempty"`
}

type reportNode struct {
	ID    *string `json:"id"`
	Group *string `json:"group"`
}

type reportRelationship struct {
	Type    *string     `json:"type"`
	Source  *reportNode `json:"source"`
	Target  *reportNode `json:"target"`
	Invalid string      `json:"invalid,omitempty"`
	Missing bool        `json:"missing,omitempty"`
}

func reportID(id nodeID, given bool) *reportNode {
	return &reportNode{optional(id.id, given), optional(id.group, id.group != "")}
}

func optional(text string, given bool) *string {
	if !given {
		return nil
	}
	return &text
}
