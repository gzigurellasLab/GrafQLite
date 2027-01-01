package cypher

import (
	"slices"
	"strings"
)

// ServerCommand is a command about the servers of a cluster, or about the
// databases on them.
type ServerCommand struct {
	Verb   string // CREATE, ENABLE, ALTER, RENAME, DROP, REALLOCATE or DEALLOCATE
	DryRun bool
	// Names has one name, or those after DEALLOCATE DATABASES FROM SERVERS.
	Names   []CommandText
	NewName CommandText
	Address *CommandText
	options Expr
}

// Options returns the map after OPTIONS, which is nil without it.
func (c *ServerCommand) Options(params Params) (map[string]any, error) {
	return commandMap("OPTIONS", c.options, params)
}

// ParseServerCommand reads a command about servers, without its prefix. The
// result is nil for any other query.
func ParseServerCommand(query string) (*ServerCommand, error) {
	words := strings.Fields(query)
	if len(words) == 0 {
		return nil, nil
	}
	c := &ServerCommand{Verb: strings.ToUpper(words[0])}
	ofServer := slices.Contains([]string{"CREATE", "ALTER", "RENAME", "DROP"}, c.Verb)
	if !ofServer && !slices.Contains([]string{"ENABLE", "REALLOCATE", "DEALLOCATE", "DRYRUN"}, c.Verb) {
		return nil, nil
	}
	toks, err := lex(query)
	if err != nil {
		return nil, nil
	}
	p := newParser(query, toks)
	p.pos++
	if ofServer && (!p.wordAt(0, "server") || c.Verb == "CREATE" && p.peekN(1).kind == tEq) { // = follows the name of a path
		return nil, nil
	}
	if err := p.parseServerCommand(c); err != nil {
		placeIn(err, query)
		return nil, syntaxError(err)
	}
	return c, nil
}

func (p *parser) parseServerCommand(c *ServerCommand) (err error) {
	if c.Verb == "DRYRUN" {
		c.DryRun = true
		if c.Verb, err = p.expectOneOf("DEALLOCATE", "REALLOCATE"); err != nil {
			return err
		}
	}
	switch c.Verb {
	case "REALLOCATE":
		err = p.expectWord("DATABASE", "DATABASES")
	case "DEALLOCATE":
		err = p.parseDeallocation(c)
	default:
		err = p.parseServerChange(c)
	}
	if err == nil && !p.endsCommand() {
		err = p.wrongInput("<EOF>")
	}
	return err
}

func (p *parser) parseDeallocation(c *ServerCommand) error {
	if err := p.expectWord("DATABASE", "DATABASES"); err != nil {
		return err
	}
	if err := p.expectWord("FROM"); err != nil {
		return err
	}
	if err := p.expectWord("SERVER", "SERVERS"); err != nil {
		return err
	}
	for {
		name, err := p.commandString()
		if err != nil {
			return err
		}
		c.Names = append(c.Names, name)
		if !p.at(tComma) {
			p.follow("','")
			return nil
		}
		p.pos++
	}
}

func (p *parser) parseServerChange(c *ServerCommand) error {
	if err := p.expectWord("SERVER"); err != nil {
		return err
	}
	name, err := p.commandString()
	if err != nil {
		return err
	}
	c.Names = []CommandText{name}
	switch c.Verb {
	case "RENAME":
		if err := p.expectWord("TO"); err != nil {
			return err
		}
		c.NewName, err = p.commandString()
		return err
	case "ALTER":
		if err := p.expectWord("SET"); err != nil {
			return err
		}
		if err := p.expectWord("OPTIONS"); err != nil {
			return err
		}
	case "CREATE":
		if p.takeWords("address") {
			c.Address, err = pointer(p.commandString())
			return err
		}
		p.follow("'ADDRESS'")
		fallthrough
	case "ENABLE":
		if !p.takeWords("options") {
			p.follow("'OPTIONS'")
			return nil
		}
	default:
		return nil
	}
	c.options, err = p.commandMapExpression()
	return err
}
