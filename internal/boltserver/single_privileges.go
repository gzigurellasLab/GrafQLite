package boltserver

import "strings"

// singlePrivileges splits what one command grants or denies into privileges
// for one graph, one kind of entity and one name each. So REVOKE can take back
// a part of it: READ {name} after GRANT READ {name, age}.
func singlePrivileges(privilege Privilege) []Privilege {
	result := []Privilege{privilege}
	split := func(names func(Privilege) []string, set func(*Privilege, string)) {
		var parts []Privilege
		for _, privilege := range result {
			values := names(privilege)
			if len(values) < 2 {
				parts = append(parts, privilege)
				continue
			}
			for _, value := range values {
				part := privilege
				set(&part, value)
				parts = append(parts, part)
			}
		}
		result = parts
	}
	if privilege.Scope == "GRAPH" || privilege.Scope == "DATABASE" {
		split(func(p Privilege) []string { return splitPrivilegeNames(p.Graph) },
			func(p *Privilege, name string) { p.Graph = renderPrivilegeNames([]string{name}) })
	}
	hasPattern := privilege.Predicate != "" || privilege.PatternProperties != "" || privilege.PathPattern != "" || privilege.PatternDirection != ""
	if !hasPattern {
		if privilege.Scope == "GRAPH" && privilege.Action != "SET LABEL" && privilege.Action != "REMOVE LABEL" {
			split(func(p Privilege) []string {
				if p.EntityKind == "" || p.EntityKind == "ELEMENT" {
					return []string{"NODE", "RELATIONSHIP"}
				}
				return nil
			}, func(p *Privilege, kind string) { p.EntityKind = kind })
			for index := range result {
				result[index].Elements = everyName(result[index].Elements)
			}
		}
		split(func(p Privilege) []string { return p.Elements }, func(p *Privilege, name string) { p.Elements = []string{name} })
	}
	split(func(p Privilege) []string { return p.Properties }, func(p *Privilege, name string) { p.Properties = []string{name} })
	split(func(p Privilege) []string { return p.Users }, func(p *Privilege, name string) { p.Users = []string{name} })
	for _, prefix := range []string{
		"EXECUTE PROCEDURE ", "EXECUTE BOOSTED PROCEDURE ",
		"EXECUTE USER DEFINED FUNCTION ", "EXECUTE BOOSTED USER DEFINED FUNCTION ",
	} {
		if names, ok := strings.CutPrefix(privilege.Action, prefix); ok {
			split(func(Privilege) []string { return splitPrivilegeNames(names) },
				func(p *Privilege, name string) { p.Action = prefix + name })
			for index := range result {
				for _, name := range splitPrivilegeNames(strings.TrimPrefix(result[index].Action, prefix)) {
					result[index].Action = prefix + quotedPattern(name)
				}
			}
		}
	}
	return result
}
