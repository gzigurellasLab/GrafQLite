package boltserver

// databaseUpdates counts what a command on a database will change in the
// catalogs: a replaced database counts as deleted and created, and an alias
// that is deleted with its database counts too.
func (s *Server) databaseUpdates(c *databaseCommand, kindOf func(name string) nameKind) int {
	if s.manager == nil {
		return 0
	}
	done, err := c.check(kindOf)
	switch {
	case done || err != nil:
		return 0
	case c.Replace && kindOf(c.name) != unusedName:
		return 2
	case c.Cascade:
		return 1 + s.manager.CountAliases(c.name)
	}
	return 1
}

// aliasUpdates is databaseUpdates for a command on an alias.
func (s *Server) aliasUpdates(c *aliasCommand, kindOf func(name string) nameKind) int {
	done, err := s.checkAliasCommand(c, kindOf)
	switch {
	case done || err != nil:
		return 0
	case c.Replace && kindOf(c.name) != unusedName:
		return 2
	}
	return 1
}
