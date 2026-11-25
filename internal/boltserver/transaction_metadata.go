package boltserver

// boltTransactionMetadata extracts the optional tx_metadata entry from Bolt
// transaction metadata and copies it so caller-owned maps cannot mutate an
// active transaction after BEGIN/RUN.
func boltTransactionMetadata(raw any) map[string]any {
	options, ok := raw.(map[string]any)
	if !ok {
		return map[string]any{}
	}
	metadata, ok := options["tx_metadata"].(map[string]any)
	if !ok {
		return map[string]any{}
	}
	copy := make(map[string]any, len(metadata))
	for key, value := range metadata {
		copy[key] = value
	}
	return copy
}
