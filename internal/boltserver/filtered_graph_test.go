package boltserver

import (
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// A user with a part of the read privileges must get from each query what an
// administrator gets on a copy of the graph that has only the visible part. The
// test compares them for random graphs, privileges and queries.
func TestRestrictedUserSeesFilteredGraph(t *testing.T) {
	const graphs, queriesEach = 25, 100
	rows, hidden := 0, 0
	for seed := range int64(graphs) {
		random := rand.New(rand.NewSource(seed))
		full := randomGraph(random)
		rules := randomReadRules(random)
		visible := full.visibleWith(rules)
		if len(visible.nodes) < len(full.nodes) {
			hidden++
		}

		restricted := serveGraph(t, full)
		restricted("neo4j", "CREATE ROLE low")
		restricted("neo4j", "GRANT ACCESS ON DATABASE * TO low")
		for _, rule := range rules {
			if _, err := restricted("neo4j", rule.command()); err != nil {
				t.Fatalf("%s: %v", rule.command(), err)
			}
		}
		filtered := serveGraph(t, visible)
		for range queriesEach {
			query := randomReadQuery(random)
			got, err := restricted("low", query)
			want, wantErr := filtered("neo4j", query)
			if wantErr != nil {
				t.Fatalf("%s: %v", query, wantErr)
			}
			if err != nil || !slices.Equal(got, want) {
				var commands []string
				for _, rule := range rules {
					commands = append(commands, rule.command())
				}
				t.Fatalf("graph %d: %s\n got %v, %v\nwant %v\nwith %s", seed, query, got, err, want, strings.Join(commands, "\n     "))
			}
			rows += len(want)
		}
	}
	if hidden < graphs/2 || rows < 2*graphs*queriesEach {
		t.Errorf("the test compares too little: %d graphs with hidden nodes, %d rows", hidden, rows)
	}
}

// serveGraph returns a function that runs a query as the administrator neo4j
// or as a user with the role low.
func serveGraph(t *testing.T, g testGraph) func(user, query string) ([]string, error) {
	t.Helper()
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	server := NewServerWithAuth(database, "test", "neo4j", "password")
	run := func(user, query string) ([]string, error) {
		cs := &connState{principal: user, roles: []string{"low"}, database: "neo4j"}
		if user == "neo4j" {
			cs.roles = []string{"admin"}
		}
		params := cypher.Params{}
		if err := server.authorizeQueryWithParams(cs, query, params); err != nil {
			return nil, err
		}
		result, err := server.executeQuery(cs, query, params)
		if err != nil {
			return nil, err
		}
		var rows []string
		for _, row := range result.Rows {
			var text []string
			for _, value := range row {
				text = append(text, cypher.ValueText(value))
			}
			rows = append(rows, strings.Join(text, " | "))
		}
		slices.Sort(rows) // the order of the rows is not defined
		return rows, nil
	}
	for _, command := range append([]string{
		"CREATE INDEX FOR (n:A) ON (n.k)", "CREATE INDEX FOR (n:B) ON (n.k, n.v)", "CREATE INDEX FOR ()-[r:R]-() ON (r.w)",
		"CREATE TEXT INDEX FOR (n:A) ON (n.s)", "CREATE FULLTEXT INDEX texts FOR (n:A|B) ON EACH [n.s]",
	}, g.commands()...) {
		if _, err := run("neo4j", command); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	return run
}

type testElement struct {
	names      []string // labels, or one type
	properties map[string]int64
	from, to   int // positions of the nodes of a relationship
}

type testGraph struct{ nodes, relationships []testElement }

var (
	graphLabels         = []string{"A", "B", "C"}
	graphTypes          = []string{"R", "S"}
	graphNodeProperties = []string{"k", "v", "s"}
	graphRelProperties  = []string{"w", "x"}
)

// someOf returns each of the values with a chance of one half.
func someOf(random *rand.Rand, values []string) []string {
	return slices.DeleteFunc(slices.Clone(values), func(string) bool { return random.Intn(2) == 0 })
}

func randomGraph(random *rand.Rand) testGraph {
	var g testGraph
	element := func(names, properties []string, id int) testElement {
		values := map[string]int64{"id": int64(id)}
		for _, name := range properties {
			values[name] = int64(random.Intn(3))
		}
		return testElement{names: names, properties: values}
	}
	for id := range 12 {
		g.nodes = append(g.nodes, element(someOf(random, graphLabels), someOf(random, graphNodeProperties), id))
	}
	for id := range 30 {
		relationship := element([]string{graphTypes[random.Intn(2)]}, someOf(random, graphRelProperties), id)
		relationship.from, relationship.to = random.Intn(12), random.Intn(12)
		g.relationships = append(g.relationships, relationship)
	}
	return g
}

func (g testGraph) commands() []string {
	var commands []string
	properties := func(element testElement) string {
		var parts []string
		for _, name := range slices.Sorted(maps.Keys(element.properties)) {
			value := fmt.Sprint(element.properties[name])
			if name == "s" {
				value = "'word" + value + "'"
			}
			parts = append(parts, name+": "+value)
		}
		return " {" + strings.Join(parts, ", ") + "}"
	}
	for _, node := range g.nodes {
		labels := ""
		for _, label := range node.names {
			labels += ":" + label
		}
		commands = append(commands, "CREATE ("+labels+properties(node)+")")
	}
	for _, r := range g.relationships {
		commands = append(commands, fmt.Sprintf("MATCH (a {id: %d}), (b {id: %d}) CREATE (a)-[:%s%s]->(b)", r.from, r.to, r.names[0], properties(r)))
	}
	return commands
}

// graphRule is a privilege on nodes or relationships. Without names or
// properties, it is for all of them.
type graphRule struct {
	verb, action      string
	nodes             bool
	names, properties []string
	where             string // a property that must be 1
}

func randomReadRules(random *rand.Rand) []graphRule {
	// Queries compare identifiers, so they stay visible.
	var rules []graphRule
	for _, nodes := range []bool{true, false} {
		names, properties := graphLabels, graphNodeProperties
		if !nodes {
			names, properties = graphTypes, graphRelProperties
		}
		rules = append(rules, graphRule{verb: "GRANT", action: "READ", nodes: nodes, properties: []string{"id"}})
		rule := func(verb, action string) {
			r := graphRule{verb: verb, action: action, nodes: nodes, names: someOf(random, names)}
			if action != "TRAVERSE" {
				r.properties = someOf(random, properties)
				if verb == "DENY" && len(r.properties) == 0 {
					r.properties = properties[:1]
				}
			}
			if random.Intn(3) == 0 {
				r.where = properties[random.Intn(2)]
			}
			rules = append(rules, r)
		}
		if random.Intn(4) != 0 {
			rules = append(rules, graphRule{verb: "GRANT", action: "TRAVERSE", nodes: nodes})
		}
		for range 2 + random.Intn(2) {
			rule("GRANT", []string{"MATCH", "MATCH", "TRAVERSE", "READ"}[random.Intn(4)])
		}
		for range random.Intn(3) {
			rule("DENY", []string{"READ", "TRAVERSE"}[random.Intn(2)])
		}
	}
	return rules
}

func (r graphRule) command() string {
	properties := ""
	if r.action != "TRAVERSE" {
		properties = " {*}"
		if len(r.properties) > 0 {
			properties = " {" + strings.Join(r.properties, ", ") + "}"
		}
	}
	command := r.verb + " " + r.action + properties + " ON GRAPH * "
	if r.where != "" {
		names := ""
		if len(r.names) > 0 {
			names = ":" + strings.Join(r.names, "|")
		}
		pattern := "(x" + names + ")"
		if !r.nodes {
			pattern = "()-[x" + names + "]-()"
		}
		return command + "FOR " + pattern + " WHERE x." + r.where + " = 1 TO low"
	}
	kind, names := "RELATIONSHIPS ", "*"
	if r.nodes {
		kind = "NODES "
	}
	if len(r.names) > 0 {
		names = strings.Join(r.names, ", ")
	}
	return command + kind + names + " TO low"
}

// allows decides about an element, or about one of its properties.
func allows(rules []graphRule, nodes bool, element testElement, action, property string) bool {
	granted := false
	for _, r := range rules {
		if r.nodes != nodes || r.action != action && r.action != "MATCH" || r.where != "" && element.properties[r.where] != 1 ||
			len(r.names) > 0 && !slices.ContainsFunc(r.names, func(name string) bool { return slices.Contains(element.names, name) }) ||
			action == "READ" && len(r.properties) > 0 && !slices.Contains(r.properties, property) {
			continue
		}
		if r.verb == "DENY" {
			return false
		}
		granted = true
	}
	return granted
}

func (g testGraph) visibleWith(rules []graphRule) testGraph {
	var visible testGraph
	positions := map[int]int{}
	reduce := func(nodes bool, element testElement) testElement {
		properties := maps.Clone(element.properties)
		maps.DeleteFunc(properties, func(name string, _ int64) bool { return !allows(rules, nodes, element, "READ", name) })
		element.properties = properties
		return element
	}
	for _, node := range g.nodes {
		if allows(rules, true, node, "TRAVERSE", "") {
			positions[int(node.properties["id"])] = len(visible.nodes)
			visible.nodes = append(visible.nodes, reduce(true, node))
		}
	}
	for _, r := range g.relationships {
		_, from := positions[r.from]
		_, to := positions[r.to]
		if from && to && allows(rules, false, r, "TRAVERSE", "") {
			visible.relationships = append(visible.relationships, reduce(false, r))
		}
	}
	return visible
}

// randomReadQuery combines a pattern with the node n and the relationship r, a
// condition on them and a result.
func randomReadQuery(random *rand.Rand) string {
	pick := func(options ...string) string { return options[random.Intn(len(options))] }
	label := pick("", "", "", ":A", ":B", ":C", ":A|B", ":!A", ":A&B")
	types := pick("", ":R", ":S", ":R|S")
	if random.Intn(8) == 0 {
		return pick(
			"CALL db.schema.nodeTypeProperties() YIELD nodeType, propertyName, mandatory RETURN *",
			"CALL db.schema.relTypeProperties() YIELD relType, propertyName, mandatory RETURN *",
			"CALL db.index.fulltext.queryNodes('texts', 'word1 word2') YIELD node RETURN node.id, node.s",
			"CYPHER 25 MATCH (n:A|B) SEARCH n IN (FULLTEXT INDEX texts FOR 'word1' LIMIT 20) RETURN n.id, n.k",
			"MATCH (n:A) RETURN count(*)", "MATCH (n) RETURN count(n), count(n.k)", "MATCH ()-[r"+types+"]->() RETURN count(*)",
			"MATCH p = shortestPath((n:A)-[*]-(m:B)) WHERE n <> m RETURN n.id, m.id, length(p)",
			"MATCH (n"+label+") RETURN max(n.k), min(n.v), sum(n.k)",
			"MATCH (n"+label+") RETURN n.k AS k ORDER BY k LIMIT 3",
			"MATCH (n"+label+") RETURN n.id, n.k LIMIT 100", "MATCH (n"+label+")-[r"+types+"]->(m) RETURN n.id, r.w, m.id LIMIT 100",
			"MATCH (n"+label+")-[r"+types+"]->(m) WITH n LIMIT 1000 RETURN n.id",
		)
	}
	pattern := pick(
		"(n"+label+")-[r"+types+"]->(m)", "(m)-[r"+types+"]->(n"+label+")", "(n"+label+")-[r"+types+"]-()", "(m:A)-->()-[r"+types+"]->(n"+label+")",
		"(n"+label+"), ()-[r"+types+" {w: 1}]->()", "p = (n"+label+")-[*1..2]->()-[r"+types+"]->()", "((n"+label+")-[r"+types+"]->()){1,1}",
		"(n"+label+" {k: 1})-[r"+types+"]-()",
	)
	if strings.HasPrefix(pattern, "((") {
		return "MATCH " + pattern + " UNWIND n AS one UNWIND r AS other RETURN one.id, one.k, one.s, other.id, other.w"
	}
	condition := pick("", "", "", "", "", "", "n.k = 1", "n.k > 0 AND n.v >= 0", "n.s STARTS WITH 'word'", "n.s CONTAINS '1'", "n.k IS NULL", "r.w > 0", "r.x <> 1",
		"n:A OR r.w = 1", "EXISTS {(n)-->(:B)}", "COUNT {(n)--()} > 2", "NOT (n)-[:S]->()", "(n)-[:R {w: 1}]-()", "n['k'] IN [1, 2]",
		"any(x IN keys(n) WHERE x = 'v')", "n.k = r.w")
	if condition != "" {
		condition = " WHERE " + condition
	}
	return "MATCH " + pattern + condition + pick(
		" RETURN n.id, r.id", " RETURN n.id, n.k, n.v, n.s, r.w, r.x", " RETURN properties(n), properties(r)", " RETURN n {.*}, r {.w, .id}", " RETURN labels(n), type(r), count(*)",
		" RETURN DISTINCT n.k, n.v", " WITH n AS a, count(r) AS c RETURN a.id, a.s, c", " RETURN n.id, size([(n)--(x) | x.k]), COUNT {(n)-->(:A)}",
		" OPTIONAL MATCH (n)-[q:S]->(o:B) RETURN n.id, q.w, o.id, o.k", " RETURN n.id, [x IN keys(n) WHERE x <> 'id' | n[x]] = []", " RETURN startNode(r).k, endNode(r).v",
		" RETURN reduce(s = 0, x IN [(n)-[y]-() | y.w] | s + coalesce(x, 10)) AS s, n.id", " WITH DISTINCT n MATCH (n)<-[y]-(z) RETURN n.id, y.id, z.id, z.s",
		" CALL { WITH n MATCH (n)--(z:C) RETURN count(z) AS c } RETURN n.id, c", " RETURN n.k AS x UNION MATCH (z:C) RETURN z.v AS x",
	)
}
