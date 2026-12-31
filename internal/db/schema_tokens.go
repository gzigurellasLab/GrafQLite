package db

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"sync"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

const schemaTokensCatalogName = "schema_tokens.json"

type schemaTokens struct {
	Labels            []string `json:"labels,omitempty"`
	RelationshipTypes []string `json:"relationshipTypes,omitempty"`
	Properties        []string `json:"properties,omitempty"`
}

func loadSchemaTokensFrom(store schemaStore) (schemaTokens, error) {
	data, err := store.Load(schemaTokensCatalogName)
	if err != nil {
		if isNotExist(err) {
			return schemaTokens{}, nil
		}
		return schemaTokens{}, err
	}
	var tokens schemaTokens
	if err := json.Unmarshal(data, &tokens); err != nil {
		return schemaTokens{}, fmt.Errorf("invalid schema tokens catalog: %w", err)
	}
	tokens.Labels = normalizedSchemaTokens(tokens.Labels)
	tokens.RelationshipTypes = normalizedSchemaTokens(tokens.RelationshipTypes)
	tokens.Properties = normalizedSchemaTokens(tokens.Properties)
	return tokens, nil
}

func persistSchemaTokens(store schemaStore, tokens schemaTokens) error {
	tokens.Labels = normalizedSchemaTokens(tokens.Labels)
	tokens.RelationshipTypes = normalizedSchemaTokens(tokens.RelationshipTypes)
	tokens.Properties = normalizedSchemaTokens(tokens.Properties)
	data, err := json.Marshal(tokens)
	if err != nil {
		return err
	}
	return store.Save(schemaTokensCatalogName, data)
}

func normalizedSchemaTokens(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

// tokenCatalog keeps the names that db.createLabel and its siblings create. A
// name stays when the transaction that created it rolls back, as in Neo4j. The
// catalog has its own lock, because a query creates names while it runs.
type tokenCatalog struct {
	mu     sync.Mutex
	store  schemaStore
	tokens schemaTokens // its slices do not change
}

func (c *tokenCatalog) names() schemaTokens {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tokens
}

// replace saves the names of a catalog.
func (c *tokenCatalog) replace(tokens schemaTokens) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := persistSchemaTokens(c.store, tokens); err != nil {
		return err
	}
	c.tokens = tokens
	return nil
}

func (c *tokenCatalog) add(kind cypher.TokenKind, name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	next := c.tokens
	names := &next.Properties
	switch kind {
	case cypher.LabelToken:
		names = &next.Labels
	case cypher.RelationshipTypeToken:
		names = &next.RelationshipTypes
	}
	if slices.Contains(*names, name) {
		return nil
	}
	*names = append(slices.Clone(*names), name)
	if err := persistSchemaTokens(c.store, next); err != nil {
		return err
	}
	c.tokens = next
	return nil
}

func (d *DB) schemaTokenSnapshot() map[string]any {
	tokens := d.tokens.names()
	return map[string]any{
		"labels": tokens.Labels, "relationshipTypes": tokens.RelationshipTypes, "propertyKeys": tokens.Properties,
	}
}

// CreateToken saves the name of a label, a relationship type or a property.
func (d *DB) CreateToken(kind cypher.TokenKind, name string) error {
	if err := d.ensureWritable(); err != nil {
		return err
	}
	return d.tokens.add(kind, name)
}
