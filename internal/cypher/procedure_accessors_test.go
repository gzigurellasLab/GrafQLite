package cypher

func ProcedureSignature(name string) (string, bool) {
	procedure, ok := lookupProcedure(name)
	if !ok {
		return "", false
	}
	return procedure.Signature(), true
}

func ProcedureArgumentDescription(name string) ([]any, bool) {
	procedure, ok := lookupProcedure(name)
	if !ok {
		return nil, false
	}
	return procedure.ArgumentDescription(), true
}
