package cypher

import (
	"bytes"
	"encoding/binary"
	"maps"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// statsMeta is the section META of the statistics. The graph token is null
// unless the statistics are anonymized.
func statsMeta(tx *Tx, graphToken any) map[string]any {
	return map[string]any{
		"graphToken":            graphToken,
		"retrieveTime":          DateTimeValue{t: time.Now().UTC()},
		"relationshipTypeCount": len(tx.Types()),
		"propertyKeyCount":      len(statsTokens(tx)["propertyKeys"].([]string)),
		"labelCount":            len(tx.Labels()),
		"internal":              map[string]any{"numSilentQueryCollectionMisses": int64(0)},
		"system":                statsSystem(),
	}
}

// statsSystem describes the machine. It has the keys of Neo4j, so the ones
// about the JVM describe the Go runtime.
func statsSystem() map[string]any {
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	byteOrder := "LITTLE_ENDIAN"
	if binary.NativeEndian.Uint16([]byte{0, 1}) == 1 {
		byteOrder = "BIG_ENDIAN"
	}
	version, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	machine := machineMemory()
	return map[string]any{
		"availableProcessors":          int64(runtime.GOMAXPROCS(0)),
		"byteOrder":                    byteOrder,
		"fileEncoding":                 "UTF-8",
		"jvmJITCompiler":               "",
		"jvmMemoryFree":                int64(memory.HeapIdle),
		"jvmMemoryMax":                 machine["MemTotal"],
		"jvmMemoryTotal":               int64(memory.HeapSys),
		"jvmName":                      "Go",
		"jvmVendor":                    "Go",
		"jvmVersion":                   runtime.Version(),
		"osArch":                       runtime.GOARCH,
		"osName":                       strings.ToUpper(runtime.GOOS[:1]) + runtime.GOOS[1:],
		"osVersion":                    string(bytes.TrimSpace(version)),
		"systemCommittedVirtualMemory": int64(memory.Sys),
		"systemFreePhysicalMemory":     machine["MemFree"],
		"systemFreeSwapSpace":          machine["SwapFree"],
		"systemTotalPhysicalMemory":    machine["MemTotal"],
		"systemTotalSwapSpace":         machine["SwapTotal"],
		"userCountry":                  "",
		"userLanguage":                 "en",
		"userTimezone":                 time.Local.String(),
	}
}

// machineMemory returns the sizes of /proc/meminfo in bytes, or 0.
func machineMemory() map[string]int64 {
	sizes := map[string]int64{}
	content, _ := os.ReadFile("/proc/meminfo")
	for line := range strings.Lines(string(content)) {
		name, size, _ := strings.Cut(line, ":")
		if kilobytes, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(size), " kB"), 10, 64); err == nil {
			sizes[name] = kilobytes * 1024
		}
	}
	return sizes
}

// statsConstraint describes a constraint as Neo4j does.
func statsConstraint(constraint map[string]any) map[string]any {
	described := maps.Clone(constraint)
	if kind, _ := constraint["type"].(string); strings.HasSuffix(kind, "UNIQUENESS") {
		described["type"] = "Uniqueness constraint"
	}
	if types, ok := constraint["relationshipTypes"]; ok {
		delete(described, "relationshipTypes")
		if names := itemsOf(types); len(names) > 0 {
			described["relationshipType"] = names[0]
		}
	}
	return described
}

// anonymizer replaces the names of a graph by their number, as Neo4j does: the
// first label is L0, the first relationship type R0 and the first property p0.
type anonymizer struct {
	labels, types, properties []string
}

func newAnonymizer(tx *Tx) anonymizer {
	return anonymizer{labels: tx.Labels(), types: tx.Types(), properties: statsTokens(tx)["propertyKeys"].([]string)}
}

func anonymousName(prefix string, names []string, name string) string {
	if number := slices.Index(names, name); number >= 0 {
		return prefix + strconv.Itoa(number)
	}
	return "UNKNOWN"
}

// graphCounts returns the section GRAPH COUNTS without names.
func (a anonymizer) graphCounts(sections map[string]any) map[string]any {
	anonymous := make(map[string]any, len(sections))
	for section, entries := range sections {
		hidden := []any{}
		for _, entry := range entries.([]any) {
			hidden = append(hidden, a.entry(entry.(map[string]any)))
		}
		anonymous[section] = hidden
	}
	return anonymous
}

func (a anonymizer) entry(entry map[string]any) map[string]any {
	hidden := make(map[string]any, len(entry))
	for key, value := range entry {
		switch key {
		case "label", "startLabel", "endLabel", "labels":
			value = anonymousNames("L", a.labels, value)
		case "relationshipType", "relationshipTypes":
			value = anonymousNames("R", a.types, value)
		case "properties":
			value = anonymousNames("p", a.properties, value)
		}
		hidden[key] = value
	}
	return hidden
}

// anonymousNames replaces one name or a list of names.
func anonymousNames(prefix string, names []string, value any) any {
	hidden := []any{}
	switch value := value.(type) {
	case string:
		return anonymousName(prefix, names, value)
	case []string:
		for _, name := range value {
			hidden = append(hidden, anonymousName(prefix, names, name))
		}
	case []any:
		for _, name := range value {
			name, _ := name.(string)
			hidden = append(hidden, anonymousName(prefix, names, name))
		}
	}
	return hidden
}
