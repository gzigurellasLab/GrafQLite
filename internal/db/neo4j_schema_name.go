package db

import (
	"fmt"
	"math/bits"
	"strconv"
	"strings"
)

// neo4jGraphTypeConstraintName mirrors SchemaNameUtil's deterministic
// SchemaNameUtil.generateName inputs for the schema rules represented by
// graph-type declarations. Keep this local: graph-type SHOW output must not
// depend on an external Neo4j process.
func neo4jGraphTypeConstraintName(row graphTypeConstraintRow) (string, bool) {
	entityType := int64(0) // EntityType.NODE.ordinal()
	if strings.EqualFold(row.entityType, "RELATIONSHIP") {
		entityType = 1
	}

	patternType := int64(1) // bit flag for COMPLETE_ALL_TOKENS
	if len(row.properties) == 1 {
		// A single-property schema is equivalent for COMPLETE_ALL_TOKENS and
		// PARTIAL_ANY_TOKEN in Neo4j's generated-name algorithm.
		patternType = (1 << 0) | (1 << 1)
	}

	constraintType := int64(-1)
	var tail []int64
	switch row.kind {
	case "NODE_KEY", "RELATIONSHIP_KEY":
		constraintType = 2     // ConstraintType.UNIQUE_EXISTS
		tail = append(tail, 4) // IndexType.RANGE.getTypeNumber()
	case "NODE_PROPERTY_UNIQUENESS", "RELATIONSHIP_PROPERTY_UNIQUENESS":
		constraintType = 0     // ConstraintType.UNIQUE
		tail = append(tail, 4) // IndexType.RANGE.getTypeNumber()
	case "NODE_PROPERTY_EXISTENCE", "RELATIONSHIP_PROPERTY_EXISTENCE":
		constraintType = 1 // ConstraintType.EXISTS
	case "NODE_PROPERTY_TYPE", "RELATIONSHIP_PROPERTY_TYPE":
		constraintType = 3 // ConstraintType.PROPERTY_TYPE
		typeHash, ok := neo4jPropertyTypeSetHash(row.propertyType)
		if !ok {
			return "", false
		}
		tail = append(tail, int64(typeHash))
	case "NODE_LABEL_EXISTENCE":
		constraintType = 5   // ConstraintType.NODE_LABEL_EXISTENCE
		patternType = 1 << 3 // SINGLE_ENTITY_TOKEN
		tail = append(tail, int64(javaStringHash(row.enforcedLabel)))
	case "RELATIONSHIP_SOURCE_LABEL", "RELATIONSHIP_TARGET_LABEL":
		constraintType = 4       // ConstraintType.RELATIONSHIP_ENDPOINT_LABEL
		patternType = 1 << 3     // SINGLE_ENTITY_TOKEN
		endpointType := int64(0) // EndpointType.SOURCE.ordinal()
		if row.kind == "RELATIONSHIP_TARGET_LABEL" {
			endpointType = 1
		}
		tail = append(tail, int64(javaStringHash(row.enforcedLabel)), endpointType)
	default:
		return "", false
	}
	withoutProperties := row.kind == "NODE_LABEL_EXISTENCE" || row.kind == "RELATIONSHIP_SOURCE_LABEL" || row.kind == "RELATIONSHIP_TARGET_LABEL"
	if len(row.properties) == 0 && !withoutProperties {
		return "", false
	}
	if row.element == "" {
		return "", false
	}

	state := uint64(0x9e3779b97f4a7c15) + 0x27d4eb2f165667c5
	state = incrementalXXH64Update(state, entityType)
	state = incrementalXXH64Update(state, patternType)
	state = incrementalXXH64Update(state, 1) // entity-token array length
	state = incrementalXXH64Update(state, int64(javaStringHash(row.element)))
	state = incrementalXXH64Update(state, int64(len(row.properties)))
	for _, property := range row.properties {
		state = incrementalXXH64Update(state, int64(javaStringHash(property)))
	}
	state = incrementalXXH64Update(state, 1231) // Boolean.hashCode(true)
	state = incrementalXXH64Update(state, constraintType)
	for _, value := range tail {
		state = incrementalXXH64Update(state, value)
	}
	state = incrementalXXH64Finalise(state)
	name := uint32(state>>32) ^ uint32(state)
	return "constraint_" + strconv.FormatUint(uint64(name), 16), true
}

// neo4jSchemaIndexName mirrors the schema-rule fingerprint used for generated
// Neo4j index names. The ordinal values are the stable entity/index type values
// used by the schema catalog; this is not a hash of the source statement.
func neo4jSchemaIndexName(entityType, indexType string, tokens, properties []string) (string, bool) {
	entityOrdinal := int64(0) // EntityType.NODE
	if entityType == "" || strings.EqualFold(entityType, "NODE") {
		// Node is the zero/default entity type in the local index descriptors.
	} else if strings.EqualFold(entityType, "RELATIONSHIP") {
		entityOrdinal = 1
	} else {
		return "", false
	}

	indexOrdinal := int64(-1)
	switch strings.ToUpper(indexType) {
	case "FULLTEXT":
		indexOrdinal = 1
	case "LOOKUP":
		indexOrdinal = 2
	case "TEXT":
		indexOrdinal = 3
	case "RANGE":
		indexOrdinal = 4
	case "POINT":
		indexOrdinal = 5
	case "VECTOR":
		indexOrdinal = 6
	default:
		return "", false
	}

	patternType := int64(1) // COMPLETE_ALL_TOKENS
	if indexOrdinal == 1 {
		patternType = 1 << 1 // PARTIAL_ANY_TOKEN (full-text)
	} else if indexOrdinal == 2 {
		patternType = 1 << 2 // ENTITY_TOKENS (lookup)
	}
	if len(properties) == 1 && indexOrdinal != 2 {
		// Single-property schemas are equivalent for complete and partial token
		// matching in the generated-name fingerprint.
		patternType = (1 << 0) | (1 << 1)
	}

	state := uint64(0x9e3779b97f4a7c15) + 0x27d4eb2f165667c5
	state = incrementalXXH64Update(state, entityOrdinal)
	state = incrementalXXH64Update(state, patternType)
	state = updateSchemaNameStrings(state, tokens)
	state = updateSchemaNameStrings(state, properties)
	state = incrementalXXH64Update(state, 1237) // index is not a constraint
	state = incrementalXXH64Update(state, 1237) // not a unique index
	state = incrementalXXH64Update(state, indexOrdinal)
	state = incrementalXXH64Finalise(state)
	name := uint32(state>>32) ^ uint32(state)
	return "index_" + strconv.FormatUint(uint64(name), 16), true
}

func updateSchemaNameStrings(state uint64, values []string) uint64 {
	state = incrementalXXH64Update(state, int64(len(values)))
	for _, value := range values {
		state = incrementalXXH64Update(state, int64(javaStringHash(value)))
	}
	return state
}

func incrementalXXH64Update(hash uint64, value int64) uint64 {
	const prime1 uint64 = 0x9e3779b185ebca87
	const prime2 uint64 = 0xc2b2ae3d27d4eb4f
	const prime4 uint64 = 0x85ebca77c2b2ae63
	hash += 8
	block := uint64(value) * prime2
	block = bits.RotateLeft64(block, 31) * prime1
	hash ^= block
	return bits.RotateLeft64(hash, 27)*prime1 + prime4
}

func incrementalXXH64Finalise(hash uint64) uint64 {
	const prime2 uint64 = 0xc2b2ae3d27d4eb4f
	const prime3 uint64 = 0x165667b19e3779f9
	hash ^= hash >> 33
	hash *= prime2
	hash ^= hash >> 29
	hash *= prime3
	hash ^= hash >> 32
	return hash
}

func javaStringHash(value string) int32 {
	var hash int32
	for _, r := range value {
		// All schema identifiers and serialized property types in this path are
		// UTF-8. Java hashes UTF-16 code units, so account for supplementary
		// runes as their surrogate pair rather than their UTF-8 bytes.
		if r <= 0xffff {
			hash = hash*31 + int32(r)
			continue
		}
		r -= 0x10000
		hash = hash*31 + int32(0xd800+(r>>10))
		hash = hash*31 + int32(0xdc00+(r&0x3ff))
	}
	return hash
}

func neo4jPropertyTypeSetHash(expression string) (int32, bool) {
	normalized := normalizeGraphTypeName(expression)
	parts := splitGraphTypeUnion(normalized)
	if len(parts) == 0 {
		parts = []string{normalized}
	}
	seen := map[string]bool{}
	var hash int32
	for _, part := range parts {
		serialized, ok := neo4jPropertyTypeSerialization(part)
		if !ok {
			return 0, false
		}
		if seen[serialized] {
			continue
		}
		seen[serialized] = true
		hash += javaStringHash(serialized)
	}
	return hash, true
}

func neo4jPropertyTypeSerialization(expression string) (string, bool) {
	typ := normalizeGraphTypeName(expression)
	typ = strings.TrimSuffix(typ, " NOT NULL")
	if match := graphTypeVectorTypeRE.FindStringSubmatch(typ); match != nil {
		return fmt.Sprintf("VECTOR[coordinate=%s, dimensions=%s]", match[1], match[2]), true
	}
	if strings.HasPrefix(typ, "LIST<") && strings.HasSuffix(typ, ">") {
		inner := strings.TrimSuffix(strings.TrimSpace(typ[len("LIST<"):len(typ)-1]), " NOT NULL")
		innerType, ok := neo4jPropertyTypeSerialization(inner)
		if !ok || strings.HasPrefix(innerType, "VECTOR[") {
			return "", false
		}
		inner = strings.ReplaceAll(innerType, " ", "_")
		return "LIST_" + inner, true
	}
	for _, candidate := range []string{
		"BOOLEAN", "STRING", "UUID", "INTEGER", "FLOAT", "DATE", "LOCAL TIME",
		"ZONED TIME", "LOCAL DATETIME", "ZONED DATETIME", "DURATION", "POINT",
	} {
		if typ == candidate {
			return strings.ReplaceAll(candidate, " ", "_"), true
		}
	}
	return "", false
}
