package cypher

import (
	"fmt"
	"slices"
)

// variableUse is a place in the text that names a variable.
type variableUse struct {
	name   string
	offset int
}

// referencesTo returns where the property maps after the given token name a
// variable of the patterns. Those that a comprehension declares are among them.
func (p *parser) referencesTo(first int, patterns ...Pattern) []variableUse {
	if p.deprecations == nil {
		return nil // the parser of a part of the text does not know the offsets
	}
	created := createdVariables(patterns)
	var uses []variableUse
	depth := 0
	for i := first; i < p.pos; i++ {
		switch t := p.toks[i]; t.kind {
		case tLBrace:
			depth++
		case tRBrace:
			depth--
		case tIdent, tKeyword:
			if _, ok := created[t.text]; ok && depth > 0 && !p.namesProperty(i) {
				uses = append(uses, variableUse{t.text, t.start})
			}
		}
	}
	p.deprecatedByType = p.deprecatedByType || len(uses) != 0
	return uses
}

// namesProperty reports whether the token is the name in n.name or {name: 1}.
func (p *parser) namesProperty(i int) bool {
	before := p.toks[i-1].kind
	return before == tDot || (before == tLBrace || before == tComma) && p.toks[i+1].kind == tColon
}

// creation is a CREATE, INSERT or MERGE clause while its properties are checked.
type creation struct {
	clause     string
	references []variableUse
	variables  map[string]createdVariable
	pattern    int // index of the pattern that is checked
}

type createdVariable struct {
	kind    string // as in semVar
	pattern int    // index of the pattern that creates it
}

// createdVariables returns all variables of the patterns.
func createdVariables(patterns []Pattern) map[string]createdVariable {
	created := map[string]createdVariable{}
	add := func(name, kind string, pattern int) {
		if _, known := created[name]; !known && name != "" {
			created[name] = createdVariable{kind, pattern}
		}
	}
	for i, pattern := range patterns {
		add(pattern.PathVar, "path", i)
		for _, element := range pattern.Elements {
			switch e := element.(type) {
			case NodeElem:
				add(e.Var, "node", i)
			case RelElem:
				add(e.Var, "rel", i)
			}
		}
	}
	return created
}

// startCreation finds the variables that a clause creates.
func (s *semScope) startCreation(clause string, references []variableUse, patterns ...Pattern) *creation {
	created := createdVariables(patterns)
	for name := range created {
		if s.has(name) {
			delete(created, name)
		}
	}
	return &creation{clause: clause, references: references, variables: created}
}

// creationScope is the scope of the properties or the labels in the current
// pattern of a clause that creates something.
func (s *semScope) creationScope(clause *creation, labels bool) *semScope {
	scope := cloneSemScope(s)
	if labels {
		scope.deprecations = nil // Neo4j 5.26 reports only properties
	}
	scope.redeclarable, scope.creation = s.redeclarable, clause
	for name, variable := range clause.variables {
		if variable.kind == "path" && variable.pattern > clause.pattern && !s.isCypher25() {
			continue // Cypher 5 does not know it yet
		}
		scope.vars[name] = semVar{kind: variable.kind, created: true}
	}
	return scope
}

// referCreated checks a reference to a variable that the same clause creates.
// Cypher 5 allows some of them, and they are deprecated.
func (s *semScope) referCreated(name string) error {
	if !s.vars[name].created || s.creation == nil {
		return nil
	}
	clause := s.creation
	if s.isCypher25() || clause.clause == "INSERT" {
		return fmt.Errorf("cypher: Creating an entity (%s) and referencing that entity in a property definition in the same %s is not allowed. "+
			"Only reference variables created in earlier clauses.", name, clause.clause)
	}
	if variable := clause.variables[name]; clause.clause == "CREATE" && variable.pattern == clause.pattern {
		kind := map[string]string{"node": "Node", "rel": "Relationship", "path": "Path"}[variable.kind]
		return fmt.Errorf("cypher: The %s variable '%s' is referencing a %s that is created in the same CREATE clause which is not allowed. "+
			"Please only reference variables created in earlier clauses.", kind, name, kind)
	}
	s.noteCreatedReference(name)
	return nil
}

// noteCreatedReference keeps the first deprecated reference of the clause.
func (s *semScope) noteCreatedReference(name string) {
	references := s.creation.references
	i := slices.IndexFunc(references, func(use variableUse) bool { return use.name == name })
	if s.deprecations == nil || i < 0 {
		return
	}
	for _, use := range references[:i] {
		if _, noted := s.deprecations[use.offset]; noted {
			return
		}
	}
	for _, use := range references[i:] {
		delete(s.deprecations, use.offset)
	}
	verb := "Creating"
	if s.creation.clause == "MERGE" {
		verb = "Merging"
	}
	text := fmt.Sprintf("%s an entity (%s) and referencing that entity in a property definition in the same %s is deprecated.", verb, name, s.creation.clause)
	s.deprecations[references[i].offset] = deprecatedUse{offset: references[i].offset, status: func(string) map[string]any {
		return deprecatedStatus(text, text)
	}}
}

// elementProperty is a property that the pattern of MERGE asks of an element.
type elementProperty struct {
	element int
	key     string
	value   Expr
}

// splitOwnReferences takes the properties out of a pattern of MERGE whose value
// refers to the pattern itself. They are compared after the match.
func splitOwnReferences(pattern Pattern) (Pattern, []elementProperty) {
	created := createdVariables([]Pattern{pattern})
	refers := func(value Expr) bool {
		for name := range created {
			if exprReferencesVariable(value, name) {
				return true
			}
		}
		return false
	}
	var own []elementProperty
	split := func(element int, properties map[string]Expr) map[string]Expr {
		var others map[string]Expr
		for key, value := range properties {
			if refers(value) {
				own = append(own, elementProperty{element, key, value})
				continue
			}
			if others == nil {
				others = map[string]Expr{}
			}
			others[key] = value
		}
		return others
	}
	elements := slices.Clone(pattern.Elements)
	for i, element := range elements {
		switch e := element.(type) {
		case NodeElem:
			e.Props = split(i, e.Props)
			elements[i] = e
		case RelElem:
			e.Props = split(i, e.Props)
			elements[i] = e
		}
	}
	if len(own) == 0 {
		return pattern, nil
	}
	pattern.Elements = elements
	return pattern, own
}

// withProperties returns the matches whose elements have the properties.
func (c *EvalCtx) withProperties(matches []matchFrame, properties []elementProperty) ([]matchFrame, error) {
	if len(properties) == 0 {
		return matches, nil
	}
	var kept []matchFrame
matches:
	for _, match := range matches {
		for _, property := range properties {
			current := PropExpr{Target: LitExpr{Val: match.path[property.element]}, Key: property.key}
			equal, err := evalExpr(match.r, c, BinExpr{Op: "=", L: current, R: property.value})
			if err != nil {
				return nil, err
			}
			if equal != true {
				continue matches
			}
		}
		kept = append(kept, match)
	}
	return kept, nil
}

// isCreatedLater reports whether the current clause creates the variable, which
// is null until then.
func (c *EvalCtx) isCreatedLater(name string) bool {
	return c != nil && slices.ContainsFunc(c.creates, func(pattern Pattern) bool {
		_, created := createdVariables([]Pattern{pattern})[name]
		return created
	})
}
