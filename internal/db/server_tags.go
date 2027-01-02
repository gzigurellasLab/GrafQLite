package db

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The apostrophes, double quotes and backticks that Neo4j's manual lists.
const quotationMarks = "'‘’‛ʼ＇\"“”„‟＂`｀"

// DeprecatedServerTag says whether a tag breaks a rule that Neo4j only warns
// about.
func DeprecatedServerTag(tag string) bool {
	length := utf8.RuneCountInString(tag)
	return length == 0 || length > 63 || strings.ContainsFunc(tag, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.Is(unicode.Z, r) || unicode.In(r, unicode.Cc, unicode.Cf) || strings.ContainsRune(quotationMarks, r)
	})
}

// ServerTags returns the tags of a server.
func (m *Manager) ServerTags(selector string) []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	index := findManagedServer(m.topology, selector)
	if index < 0 {
		return nil
	}
	return slices.Clone(m.topology.Servers[index].Tags)
}

// ServerState returns the state of the server with this name or ID, or "".
func (m *Manager) ServerState(selector any) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	name, _ := selector.(string)
	if index := findManagedServer(m.topology, name); index >= 0 {
		return m.topology.Servers[index].State
	}
	return ""
}

// ServersInState returns the IDs of these servers in order.
func (m *Manager) ServersInState(state string) (ids []string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, server := range m.topology.Servers {
		if server.State == state {
			ids = append(ids, server.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

// readServerTags checks the tags of a server, which are stored in lower case.
func readServerTags(value any) ([]string, error) {
	values, isList := value.([]any)
	if !isList {
		return nil, refused("Server option tags must be a list of strings")
	}
	tags := make([]string, len(values))
	for i, value := range values {
		tag, isText := value.(string)
		if !isText {
			return nil, refused("Server option tags must contain only strings")
		}
		if strings.Contains(tag, ",") {
			return nil, refused(`Server tag "%s" is invalid, due to the inclusion of ","`, tag)
		}
		tags[i] = strings.ToLower(tag)
	}
	sorted := slices.Sorted(slices.Values(tags))
	if len(slices.Compact(slices.Clone(sorted))) != len(tags) {
		return nil, refused("Server tags [%s] should not have duplicates", strings.Join(tags, ", "))
	}
	return sorted, nil
}
