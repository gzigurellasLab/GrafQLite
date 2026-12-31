package cypher

// removedSyntax is the error for the token at a position, which starts syntax
// that Cypher 5 knows only to name its replacement.
func (p *parser) removedSyntax(at int, message string) error {
	return errorAt(p.sourceOffset(at), "42I52", []any{message}, message)
}

// periodicCommit reads USING PERIODIC COMMIT and returns the error for it.
func (p *parser) periodicCommit() error {
	p.pos++
	at := p.pos
	if !p.atWord("periodic") {
		return p.wrongInput("'PERIODIC COMMIT'")
	}
	p.pos++
	if !p.atWord("commit") {
		return p.wrongInput("'COMMIT'")
	}
	return p.removedSyntax(at, "The PERIODIC COMMIT query hint is no longer supported. Please use CALL { ... } IN TRANSACTIONS instead.")
}
