// planner_interior_anchor_parity compares multi-anchor fixed-path planning
// and execution over Bolt against Neo4j, while GrafQLite uses one standalone
// temporary .gqlite database (no Manager or multi-database catalog).
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

type planMetric struct {
	operator      string
	details       string
	pipeline      string
	estimatedRows any
	rows          int64
	hits          int64
	depth         int
}

type rangeEstimate struct {
	name        string
	neoEstimate any
	gqlEstimate any
	neoDetails  string
	gqlDetails  string
	neoRows     int
	gqlRows     int
}

type plannerExpansionProbe struct {
	name  string
	query string
}

type quantifiedEstimateProbe struct {
	name  string
	query string
}

type quantifiedEstimateResult struct {
	estimate float64
	rows     int64
}

type plannerFixtureLabels struct {
	person, root, companion, target, sink string
	few, many, repeated                   string
	partialTopUnique, tail                string
	qppPerson, qppSparsePerson            string
	background                            string
	statsNode, statsStart, statsEnd       string
}

func (labels plannerFixtureLabels) cleanupLabels(populationLabels []string) []string {
	return append([]string{
		labels.person, labels.root, labels.companion, labels.target, labels.sink,
		labels.few, labels.many, labels.repeated, labels.partialTopUnique, labels.tail,
		labels.qppPerson, labels.qppSparsePerson, labels.background,
		labels.statsNode, labels.statsStart, labels.statsEnd,
	}, populationLabels...)
}

var differentialFailures []string

func main() {
	neoURI := envOr("NEO4J_URI", "bolt://127.0.0.1:17688")
	neoDatabase := os.Getenv("NEO4J_DATABASE")
	user := envOr("NEO4J_USER", "neo4j")
	password := envOr("NEO4J_PASSWORD", "password")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	tempDir, err := os.MkdirTemp("", "gqlite-interior-anchor-")
	check("create temp directory: %v", err)
	defer os.RemoveAll(tempDir)
	database, err := db.OpenSingleFile(filepath.Join(tempDir, "planner.gqlite"))
	check("open standalone GrafQLite file: %v", err)
	defer database.Close()

	server := boltserver.NewServerWithAuth(database, "GrafQLite 1.0", "neo4j", password)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	check("listen for GrafQLite Bolt: %v", err)
	defer listener.Close()
	go func() { _ = server.Serve(listener) }()

	neoDriver, err := neo4j.NewDriverWithContext(neoURI, neo4j.BasicAuth(user, password, ""))
	check("connect to Neo4j: %v", err)
	defer neoDriver.Close(ctx)
	if neoDatabase == "" {
		neoDatabase = "gqlite-interior-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
		system := neoDriver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "system", AccessMode: neo4j.AccessModeWrite})
		created, createErr := system.Run(ctx, "CREATE DATABASE `"+neoDatabase+"` WAIT", nil)
		if createErr == nil {
			_, createErr = created.Consume(ctx)
		}
		check("create isolated Neo4j database: %v", createErr)
		defer func() {
			if dropErr := dropNeo4jDatabase(ctx, neoDriver, neoDatabase); dropErr != nil {
				fmt.Fprintf(os.Stderr, "cleanup DROP DATABASE %s: %v\n", neoDatabase, dropErr)
			}
		}()
		check("close system session: %v", system.Close(ctx))
	}
	gqlDriver, err := neo4j.NewDriverWithContext("bolt://"+listener.Addr().String(), neo4j.BasicAuth("neo4j", password, ""))
	check("connect to single-file GrafQLite: %v", err)
	defer gqlDriver.Close(ctx)

	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	person, root, companion, target := "IA_Person_"+suffix, "IA_Root_"+suffix, "IA_Companion_"+suffix, "IA_Target_"+suffix
	typeS, typeM, typeR := "IA_S_"+suffix, "IA_M_"+suffix, "IA_R_"+suffix
	sink, typeSink := "IA_Sink_"+suffix, "IA_SinkEdge_"+suffix
	few, many, repeated := "IA_RangeFew_"+suffix, "IA_RangeMany_"+suffix, "IA_RangeRepeated_"+suffix
	partialTopUnique := "IA_PartialTopUnique_" + suffix
	partialTopUniqueIndex := "ia_partial_top_unique_" + suffix
	repeatedGroupValues := 10
	if configured := envOr("INTERIOR_REPEATED_GROUP_VALUES", ""); configured != "" {
		repeatedGroupValues, err = strconv.Atoi(configured)
		check("parse INTERIOR_REPEATED_GROUP_VALUES %q: %v", configured, err)
		if repeatedGroupValues < 1 || repeatedGroupValues > 1000 {
			panic("INTERIOR_REPEATED_GROUP_VALUES must be between 1 and 1000")
		}
	}
	repeatedFixture := fmt.Sprintf("UNWIND range(1, 1000) AS i CREATE (n:%%s {value: i %%%% %d, ordinal: 1001 - i})", repeatedGroupValues)
	if configured := envOr("INTERIOR_REPEATED_GROUP_SIZES", ""); configured != "" {
		if envOr("INTERIOR_REPEATED_GROUP_VALUES", "") != "" {
			panic("set only one of INTERIOR_REPEATED_GROUP_VALUES and INTERIOR_REPEATED_GROUP_SIZES")
		}
		var groupSizes []int
		for _, raw := range strings.Split(configured, ",") {
			size, parseErr := strconv.Atoi(strings.TrimSpace(raw))
			check("parse INTERIOR_REPEATED_GROUP_SIZES item %q: %v", raw, parseErr)
			if size < 1 || size > 1000 {
				panic("INTERIOR_REPEATED_GROUP_SIZES values must be between 1 and 1000")
			}
			groupSizes = append(groupSizes, size)
		}
		total := 0
		var cases []string
		for value, size := range groupSizes {
			total += size
			if value < len(groupSizes)-1 {
				cases = append(cases, fmt.Sprintf("WHEN i <= %d THEN %d", total, value))
			}
		}
		if total != 1000 {
			panic("INTERIOR_REPEATED_GROUP_SIZES must sum to 1000")
		}
		valueExpr := "0"
		if len(groupSizes) > 1 {
			valueExpr = "CASE " + strings.Join(cases, " ") + fmt.Sprintf(" ELSE %d END", len(groupSizes)-1)
		}
		repeatedFixture = fmt.Sprintf("UNWIND range(1, 1000) AS i CREATE (n:%%s {value: %s, ordinal: 1001 - i})", valueExpr)
	}
	qppPerson, qppEdge := "IA_QPPPerson_"+suffix, "IA_QPPEdge_"+suffix
	qppSparsePerson, qppSparseEdge := "IA_QPPSparsePerson_"+suffix, "IA_QPPSparseEdge_"+suffix
	tail, typeTail := "IA_Tail_"+suffix, "IA_TailEdge_"+suffix
	background := "IA_Background_" + suffix
	statsNode, statsStart, statsEnd, statsRelType := "IA_StatsNode_"+suffix, "IA_StatsStart_"+suffix, "IA_StatsEnd_"+suffix, "IA_StatsRel_"+suffix
	fixtureLabels := plannerFixtureLabels{
		person: person, root: root, companion: companion, target: target, sink: sink,
		few: few, many: many, repeated: repeated, partialTopUnique: partialTopUnique,
		tail: tail, qppPerson: qppPerson, qppSparsePerson: qppSparsePerson,
		background: background, statsNode: statsNode, statsStart: statsStart, statsEnd: statsEnd,
	}
	statsNodeIndex, statsRelIndex := "ia_stats_node_"+suffix, "ia_stats_rel_"+suffix
	indexes := []string{"ia_person_age_" + suffix, "ia_range_few_" + suffix, "ia_range_many_" + suffix, "ia_range_repeated_" + suffix, statsNodeIndex, statsRelIndex, partialTopUniqueIndex}
	populationSizes := []int{5, 8, 10, 11, 12, 15, 16, 19, 20, 50}
	populationLabels := make([]string, 0, len(populationSizes))
	const rangePopulationFixtureStart = 18
	fixtures := []string{
		fmt.Sprintf("CREATE RANGE INDEX %s FOR (n:%s) ON (n.age)", indexes[0], person),
		fmt.Sprintf("CREATE RANGE INDEX %s FOR (n:%s) ON (n.value)", indexes[1], few),
		fmt.Sprintf("CREATE RANGE INDEX %s FOR (n:%s) ON (n.value)", indexes[2], many),
		fmt.Sprintf("CREATE RANGE INDEX %s FOR (n:%s) ON (n.value)", indexes[3], repeated),
		fmt.Sprintf("CREATE (root:%s {interiorAnchor: true}), (:%s {age: 40}), (:%s {age: 20}), (:%s {age: 30}), (:%s {age: 25})", root, person, person, person, person),
		fmt.Sprintf("CREATE (:%s {value: 1}), (:%s {value: 1}), (:%s {value: 3}), (:%s {value: 3})", few, few, few, few),
		fmt.Sprintf("UNWIND range(1, 100) AS i CREATE (n:%s {value: i})", many),
		fmt.Sprintf(repeatedFixture, repeated),
		fmt.Sprintf("MATCH (root:%s), (a:%s) WHERE a.age IN [20, 30, 40] CREATE (root)-[:%s]->(a)", root, person, typeS),
		fmt.Sprintf("MATCH (a:%s) WHERE a.age < 100 CREATE (a)-[:%s]->(b:%s)", person, typeM, companion),
		fmt.Sprintf("MATCH (a:%s)-[:%s]->(b:%s) WHERE a.age IN [20, 30, 40] CREATE (b)-[:%s]->(:%s), (b)-[:%s]->(:%s)", person, typeM, companion, typeR, target, typeR, target),
		fmt.Sprintf("MATCH (target:%s) CREATE (target)-[:%s]->(:%s)", target, typeSink, sink),
		fmt.Sprintf("UNWIND range(0, 3) AS id CREATE (:%s {id: id})", qppPerson),
		fmt.Sprintf("MATCH (a:%s {id: 0}), (b:%s {id: 1}), (c:%s {id: 2}), (d:%s {id: 3}) CREATE (a)-[:%s]->(b), (a)-[:%s]->(c), (b)-[:%s]->(d), (c)-[:%s]->(d)", qppPerson, qppPerson, qppPerson, qppPerson, qppEdge, qppEdge, qppEdge, qppEdge),
		fmt.Sprintf("UNWIND range(0, 7) AS id CREATE (:%s {id: id})", qppSparsePerson),
		fmt.Sprintf("MATCH (a:%s {id: 0}) CREATE (a)-[:%s]->(a)", qppSparsePerson, qppSparseEdge),
		fmt.Sprintf("MATCH (a:%s {id: 1}), (b:%s {id: 2}) CREATE (a)-[:%s]->(b)", qppSparsePerson, qppSparsePerson, qppSparseEdge),
		fmt.Sprintf("MATCH (n:%s) CREATE (n)-[:%s]->(:%s)", sink, typeTail, tail),
	}
	for _, size := range populationSizes {
		label := fmt.Sprintf("IA_RangePop%d_%s", size, suffix)
		populationLabels = append(populationLabels, label)
		indexes = append(indexes, fmt.Sprintf("ia_range_pop%d_%s", size, suffix))
		fixtures = append(fixtures,
			fmt.Sprintf("CREATE RANGE INDEX %s FOR (n:%s) ON (n.value)", indexes[len(indexes)-1], label),
			fmt.Sprintf("UNWIND range(1, %d) AS i CREATE (n:%s {value: i})", size, label),
		)
	}
	if envOr("INTERIOR_INDEX_REPEATED_ORDINAL", "") == "1" {
		ordinalIndex := fmt.Sprintf("ia_range_repeated_ordinal_%s", suffix)
		indexes = append(indexes, ordinalIndex)
		fixtures = append(fixtures, fmt.Sprintf("CREATE RANGE INDEX %s FOR (n:%s) ON (n.ordinal)", ordinalIndex, repeated))
	}
	fixtures = append(fixtures,
		fmt.Sprintf("CREATE RANGE INDEX %s FOR (n:%s) ON (n.value)", partialTopUniqueIndex, partialTopUnique),
		fmt.Sprintf("UNWIND range(1, 1000) AS i CREATE (n:%s {value: i, ordinal: 1001 - i})", partialTopUnique),
	)
	if envOr("INTERIOR_PRIOR_GROUP_AGE_25", "") == "1" {
		// Differential control: make the otherwise ungrouped age-25 source
		// carry the same earlier S relationship group as ages 20, 30, and 40.
		fixtures = append(fixtures, fmt.Sprintf(
			"MATCH (root:%s), (a:%s {age: 25}) CREATE (root)-[:%s]->(a)", root, person, typeS))
	}
	extraAgeNodes := 0
	if configured := envOr("INTERIOR_EXTRA_AGE_NODES", ""); configured != "" {
		extraAgeNodes, err = strconv.Atoi(configured)
		check("parse INTERIOR_EXTRA_AGE_NODES %q: %v", configured, err)
		if extraAgeNodes < 0 || extraAgeNodes > 200 {
			panic("INTERIOR_EXTRA_AGE_NODES must be between 0 and 200")
		}
	}
	if extraAgeNodes > 0 {
		var extraPeople []string
		for index := range extraAgeNodes {
			extraPeople = append(extraPeople, fmt.Sprintf("(:%s {age: %d})", person, 50+index))
		}
		fixtures[4] += ", " + strings.Join(extraPeople, ", ")
	}
	interiorEstimateOnly := envOr("INTERIOR_ESTIMATE_ONLY", "") == "1"
	skipLabelSelectivity := envOr("INTERIOR_SKIP_LABEL_SELECTIVITY", "") == "1"
	interiorDumpPlan := envOr("INTERIOR_DUMP_PLAN", "") == "1"
	if interiorEstimateOnly {
		// Keep the tiny graph used by the interior-anchor fixture by default.
		// Optional fixture groups let the live diagnostic add back unrelated
		// corpus state one family at a time when investigating PROFILE counters.
		allFixtures := append([]string(nil), fixtures...)
		// Keep the endpoint relationship fixtures with the multi-anchor probes.
		// Index 11 is Target-[:SinkEdge]->Sink, and index 17 is the terminal
		// Sink-[:TailEdge]->Tail arm. Omitting either changes their plan shape.
		selected := map[int]bool{0: true, 4: true, 8: true, 9: true, 10: true, 11: true, 17: true}
		for _, group := range strings.Split(envOr("INTERIOR_ESTIMATE_EXTRA_FIXTURES", ""), ",") {
			switch strings.TrimSpace(group) {
			case "":
			case "qpp":
				for index := 12; index < 17; index++ {
					selected[index] = true
				}
			case "range":
				for index := 1; index < 8; index++ {
					selected[index] = true
				}
			case "range-populations":
				for index := rangePopulationFixtureStart; index < len(allFixtures); index++ {
					selected[index] = true
				}
			default:
				panic("INTERIOR_ESTIMATE_EXTRA_FIXTURES accepts qpp, range, and range-populations")
			}
		}
		fixtures = fixtures[:0]
		for index, fixture := range allFixtures {
			if selected[index] {
				fixtures = append(fixtures, fixture)
			}
		}
	}
	if envOr("INTERIOR_M_BEFORE_S", "") == "1" {
		// Differential control: relationship type groups are created in token
		// order, so compare the same graph with M preceding S and vice versa.
		// Apply after estimate-only selection, whose fixture indices are stable.
		sIndex, mIndex := -1, -1
		for index, fixture := range fixtures {
			if strings.Contains(fixture, "[:"+typeS+"]->(a)") {
				sIndex = index
			}
			if strings.Contains(fixture, "[:"+typeM+"]->(b:") {
				mIndex = index
			}
		}
		if sIndex >= 0 && mIndex >= 0 && sIndex > mIndex {
			fixtures[sIndex], fixtures[mIndex] = fixtures[mIndex], fixtures[sIndex]
		}
	}
	backgroundNodes := 0
	if configured := envOr("INTERIOR_BACKGROUND_NODES", ""); configured != "" {
		backgroundNodes, err = strconv.Atoi(configured)
		check("parse INTERIOR_BACKGROUND_NODES %q: %v", configured, err)
		if backgroundNodes < 0 {
			panic("INTERIOR_BACKGROUND_NODES must not be negative")
		}
	}
	if backgroundNodes > 0 {
		fixtures = append(fixtures, fmt.Sprintf("UNWIND range(1, %d) AS i CREATE (n:%s)", backgroundNodes, background))
	}
	hasExtraEndpointNodes := false
	for _, population := range []struct {
		name  string
		label string
	}{
		{name: "INTERIOR_EXTRA_ROOT_NODES", label: root},
		{name: "INTERIOR_EXTRA_TARGET_NODES", label: target},
	} {
		extraNodes := 0
		if configured := envOr(population.name, ""); configured != "" {
			extraNodes, err = strconv.Atoi(configured)
			check("parse %s %q: %v", population.name, configured, err)
			if extraNodes < 0 {
				panic(population.name + " must not be negative")
			}
		}
		if extraNodes > 0 {
			hasExtraEndpointNodes = true
			fixtures = append(fixtures, fmt.Sprintf("UNWIND range(1, %d) AS i CREATE (n:%s)", extraNodes, population.label))
		}
	}
	extraSEdgeCopies := 0
	if configured := envOr("INTERIOR_EXTRA_S_EDGE_COPIES", ""); configured != "" {
		extraSEdgeCopies, err = strconv.Atoi(configured)
		check("parse INTERIOR_EXTRA_S_EDGE_COPIES %q: %v", configured, err)
		if extraSEdgeCopies < 0 {
			panic("INTERIOR_EXTRA_S_EDGE_COPIES must not be negative")
		}
	}
	sEdgeCopiesAnchorOnly := envOr("INTERIOR_S_EDGE_COPIES_ANCHOR_ONLY", "") == "1"
	for range extraSEdgeCopies {
		query := fmt.Sprintf("MATCH (root:%s), (a:%s) WHERE a.age IN [20, 30, 40] CREATE (root)-[:%s]->(a)", root, person, typeS)
		if sEdgeCopiesAnchorOnly {
			query = fmt.Sprintf("MATCH (root:%s {interiorAnchor: true}), (a:%s) WHERE a.age IN [20, 30, 40] CREATE (root)-[:%s]->(a)", root, person, typeS)
		}
		fixtures = append(fixtures, query)
	}
	extraMEdgeCopies := 0
	extraREdgeCopies := 0
	for _, extra := range []struct {
		name  string
		query string
	}{
		{
			name: "INTERIOR_EXTRA_M_EDGE_COPIES",
			query: fmt.Sprintf(
				"MATCH (a:%s)-[:%s]->(b:%s) WITH DISTINCT a, b CREATE (a)-[:%s]->(b)",
				person, typeM, companion, typeM,
			),
		},
		{
			name: "INTERIOR_EXTRA_R_EDGE_COPIES",
			query: fmt.Sprintf(
				"MATCH (b:%s)-[:%s]->(target:%s) WITH DISTINCT b, target CREATE (b)-[:%s]->(target)",
				companion, typeR, target, typeR,
			),
		},
	} {
		copies := 0
		if configured := envOr(extra.name, ""); configured != "" {
			copies, err = strconv.Atoi(configured)
			check("parse %s %q: %v", extra.name, configured, err)
			if copies < 0 {
				panic(extra.name + " must not be negative")
			}
		}
		if extra.name == "INTERIOR_EXTRA_M_EDGE_COPIES" {
			extraMEdgeCopies = copies
		} else if extra.name == "INTERIOR_EXTRA_R_EDGE_COPIES" {
			extraREdgeCopies = copies
		}
		for range copies {
			fixtures = append(fixtures, extra.query)
		}
	}
	skewedREdgeCopies := 0
	if configured := envOr("INTERIOR_SKEW_R_EDGE_COPIES", ""); configured != "" {
		skewedREdgeCopies, err = strconv.Atoi(configured)
		check("parse INTERIOR_SKEW_R_EDGE_COPIES %q: %v", configured, err)
		if skewedREdgeCopies < 0 {
			panic("INTERIOR_SKEW_R_EDGE_COPIES must not be negative")
		}
	}
	for range skewedREdgeCopies {
		fixtures = append(fixtures, fmt.Sprintf(
			"MATCH (a:%s {age: 20})-[:%s]->(b:%s)-[:%s]->(target:%s) "+
				"WITH DISTINCT b, target ORDER BY id(target) LIMIT 1 CREATE (b)-[:%s]->(target)",
			person, typeM, companion, typeR, target, typeR,
		))
	}
	baselineRowDistribution := backgroundNodes == 0 && !hasExtraEndpointNodes && extraSEdgeCopies == 0 &&
		extraMEdgeCopies == 0 && extraREdgeCopies == 0 && skewedREdgeCopies == 0 && extraAgeNodes == 0
	threeNodeWith := envOr("INTERIOR_THREE_NODE_WITH", "a,b,c,r")
	threeNodeOrderBy := envOr("INTERIOR_THREE_NODE_ORDER_BY", "a.age, id(a), id(b), id(c), id(r)")
	queries := []struct {
		name                  string
		query                 string
		nonUniqueOrderedLimit bool
		resultOnly            bool
	}{
		{
			name: "MATCH / range-seek PartialTop without expansion",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age >= 20 WITH a ORDER BY a.age, id(a) LIMIT 100 "+
				"RETURN a.age ORDER BY a.age", person),
		},
		{
			name: "MATCH / indexed PartialTop without expansion",
			query: fmt.Sprintf("MATCH (n:%s) WHERE n.value >= 1 WITH n ORDER BY n.value, id(n) LIMIT 100 "+
				"RETURN n.value ORDER BY n.value", many),
		},
		{
			name: "MATCH / repeated indexed PartialTop without expansion",
			query: fmt.Sprintf("MATCH (n:%s) USING RANGE INDEX n:%s(value) WHERE n.value >= 0 WITH n ORDER BY n.value, id(n) LIMIT 100 "+
				"RETURN n.value ORDER BY n.value", repeated, repeated),
		},
		{
			name:       "MATCH / repeated indexed PartialTop selected node identities",
			query:      fmt.Sprintf("MATCH (n:%s) USING RANGE INDEX n:%s(value) WHERE n.value >= 0 WITH n ORDER BY n.value, id(n) LIMIT 100 RETURN n.ordinal", repeated, repeated),
			resultOnly: true,
		},
		{
			name:  "MATCH / repeated indexed PartialTop direct RETURN",
			query: fmt.Sprintf("MATCH (n:%s) USING RANGE INDEX n:%s(value) WHERE n.value >= 0 RETURN n.ordinal ORDER BY n.value, n.ordinal LIMIT 100", repeated, repeated),
		},
		{
			name: "MATCH / unique-key indexed PartialTop without expansion",
			query: fmt.Sprintf("MATCH (n:%s) USING RANGE INDEX n:%s(value) WHERE n.value >= 0 WITH n ORDER BY n.value, id(n) LIMIT 100 "+
				"RETURN n.value ORDER BY n.value", partialTopUnique, partialTopUnique),
		},
		{
			name: "MATCH / unique-key indexed PartialTop with SKIP",
			query: fmt.Sprintf("MATCH (n:%s) USING RANGE INDEX n:%s(value) WHERE n.value >= 0 WITH n ORDER BY n.value, id(n) SKIP 25 LIMIT 100 "+
				"RETURN n.value ORDER BY n.value", partialTopUnique, partialTopUnique),
		},
		{
			name:  "MATCH / unique-key indexed PartialTop direct RETURN",
			query: fmt.Sprintf("MATCH (n:%s) USING RANGE INDEX n:%s(value) WHERE n.value >= 0 RETURN n.ordinal ORDER BY n.value, n.ordinal LIMIT 100", partialTopUnique, partialTopUnique),
		},
		{
			name:  "MATCH / unique-key indexed PartialTop direct RETURN LIMIT 127",
			query: fmt.Sprintf("MATCH (n:%s) USING RANGE INDEX n:%s(value) WHERE n.value >= 0 RETURN n.ordinal ORDER BY n.value, n.ordinal LIMIT 127", partialTopUnique, partialTopUnique),
		},
		{
			name:  "MATCH / unique-key indexed PartialTop direct RETURN LIMIT 128",
			query: fmt.Sprintf("MATCH (n:%s) USING RANGE INDEX n:%s(value) WHERE n.value >= 0 RETURN n.ordinal ORDER BY n.value, n.ordinal LIMIT 128", partialTopUnique, partialTopUnique),
		},
		{
			name:  "MATCH / unique-key indexed PartialTop direct RETURN LIMIT 129",
			query: fmt.Sprintf("MATCH (n:%s) USING RANGE INDEX n:%s(value) WHERE n.value >= 0 RETURN n.ordinal ORDER BY n.value, n.ordinal LIMIT 129", partialTopUnique, partialTopUnique),
		},
		{
			name:       "MATCH / repeated indexed PartialTop selected node identities with SKIP",
			query:      fmt.Sprintf("MATCH (n:%s) USING RANGE INDEX n:%s(value) WHERE n.value >= 0 WITH n ORDER BY n.value, id(n) SKIP 25 LIMIT 100 RETURN n.ordinal", repeated, repeated),
			resultOnly: true,
		},
		{
			name: "MATCH / repeated indexed PartialTop with SKIP",
			query: fmt.Sprintf("MATCH (n:%s) USING RANGE INDEX n:%s(value) WHERE n.value >= 0 WITH n ORDER BY n.value, id(n) SKIP 25 LIMIT 100 "+
				"RETURN n.value ORDER BY n.value", repeated, repeated),
		},
		{
			name: "MATCH / two bound interior nodes",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age >= 20 MATCH (a)-[:%s]->(b) "+
				"WITH a,b ORDER BY a.age LIMIT 100 MATCH (:%s)-[:%s]->(a)-[:%s]->(b)-[:%s]->(:%s) RETURN a.age ORDER BY a.age", person, typeM, root, typeS, typeM, typeR, target),
		},
		{
			name: "MATCH / ExpandInto repeated bound pair once",
			query: fmt.Sprintf("MATCH (a:%s)-[:%s]->(b:%s) WITH a,b,[1] AS copies UNWIND copies AS copy "+
				"MATCH (a)-[:%s]->(b) RETURN a.age, copy ORDER BY a.age, copy", person, typeM, companion, typeM),
		},
		{
			name: "MATCH / ExpandInto repeated bound pair twice",
			query: fmt.Sprintf("MATCH (a:%s)-[:%s]->(b:%s) WITH a,b,[1,2] AS copies UNWIND copies AS copy "+
				"MATCH (a)-[:%s]->(b) RETURN a.age, copy ORDER BY a.age, copy", person, typeM, companion, typeM),
		},
		{
			name: "MATCH / ExpandInto repeated bound pair thrice",
			query: fmt.Sprintf("MATCH (a:%s)-[:%s]->(b:%s) WITH a,b,[1,2,3] AS copies UNWIND copies AS copy "+
				"MATCH (a)-[:%s]->(b) RETURN a.age, copy ORDER BY a.age, copy", person, typeM, companion, typeM),
		},
		{
			name: "MATCH / ExpandInto one pair from index seek",
			query: fmt.Sprintf("MATCH (a:%s)-[:%s]->(b:%s) WHERE a.age IN [20] "+
				"WITH a,b,[1,2] AS copies UNWIND copies AS copy MATCH (a)-[:%s]->(b) "+
				"RETURN a.age, copy ORDER BY a.age, copy", person, typeM, companion, typeM),
		},
		{
			name: "MATCH / ExpandInto two pairs from index seek",
			query: fmt.Sprintf("MATCH (a:%s)-[:%s]->(b:%s) WHERE a.age IN [20,25] "+
				"WITH a,b,[1,2] AS copies UNWIND copies AS copy MATCH (a)-[:%s]->(b) "+
				"RETURN a.age, copy ORDER BY a.age, copy", person, typeM, companion, typeM),
		},
		{
			name: "MATCH / ExpandInto three pairs from index seek",
			query: fmt.Sprintf("MATCH (a:%s)-[:%s]->(b:%s) WHERE a.age IN [20,25,30] "+
				"WITH a,b,[1,2] AS copies UNWIND copies AS copy MATCH (a)-[:%s]->(b) "+
				"RETURN a.age, copy ORDER BY a.age, copy", person, typeM, companion, typeM),
		},
		{
			name: "MATCH / ExpandInto four pairs from index seek",
			query: fmt.Sprintf("MATCH (a:%s)-[:%s]->(b:%s) WHERE a.age IN [20,25,30,40] "+
				"WITH a,b,[1,2] AS copies UNWIND copies AS copy MATCH (a)-[:%s]->(b) "+
				"RETURN a.age, copy ORDER BY a.age, copy", person, typeM, companion, typeM),
		},
		{
			name: "MATCH / ExpandInto one distinct pair",
			query: fmt.Sprintf("MATCH (a:%s)-[:%s]->(b:%s) WHERE a.age = 20 WITH a,b,[1,2] AS copies UNWIND copies AS copy "+
				"MATCH (a)-[:%s]->(b) RETURN a.age, copy ORDER BY a.age, copy", person, typeM, companion, typeM),
		},
		{
			name: "MATCH / ExpandInto two distinct pairs",
			query: fmt.Sprintf("MATCH (a:%s)-[:%s]->(b:%s) WHERE a.age IN [20,30] WITH a,b,[1,2] AS copies UNWIND copies AS copy "+
				"MATCH (a)-[:%s]->(b) RETURN a.age, copy ORDER BY a.age, copy", person, typeM, companion, typeM),
		},
		{
			name: "MATCH / ExpandInto three distinct pairs",
			query: fmt.Sprintf("MATCH (a:%s)-[:%s]->(b:%s) WHERE a.age IN [20,30,40] WITH a,b,[1,2] AS copies UNWIND copies AS copy "+
				"MATCH (a)-[:%s]->(b) RETURN a.age, copy ORDER BY a.age, copy", person, typeM, companion, typeM),
		},
		{
			name: "OPTIONAL MATCH / two bound interior nodes",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age >= 20 MATCH (a)-[:%s]->(b) "+
				"WITH a,b ORDER BY a.age LIMIT 100 OPTIONAL MATCH (:%s)-[:%s]->(a)-[:%s]->(b)-[:%s]->(:%s) RETURN a.age ORDER BY a.age", person, typeM, root, typeS, typeM, typeR, target),
		},
		{
			name: "OPTIONAL MATCH / named path with two bound interior nodes",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age >= 20 MATCH (a)-[:%s]->(b) "+
				"WITH a,b ORDER BY a.age LIMIT 100 OPTIONAL MATCH path=(:%s)-[:%s]->(a)-[:%s]->(b)-[:%s]->(:%s) "+
				"RETURN a.age, length(path) ORDER BY a.age", person, typeM, root, typeS, typeM, typeR, target),
		},
		{
			name: "MATCH / range-seek bound M one source",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age >= 40 MATCH (a)-[:%s]->(b) "+
				"RETURN a.age ORDER BY a.age", person, typeM),
		},
		{
			name: "MATCH / range-seek bound M two sources",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age >= 30 MATCH (a)-[:%s]->(b) "+
				"RETURN a.age ORDER BY a.age", person, typeM),
		},
		{
			name: "MATCH / range-seek bound M three sources",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age >= 25 MATCH (a)-[:%s]->(b) "+
				"RETURN a.age ORDER BY a.age", person, typeM),
		},
		{
			name: "MATCH / range-seek bound M four sources",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age >= 20 MATCH (a)-[:%s]->(b) "+
				"RETURN a.age ORDER BY a.age", person, typeM),
		},
		{
			name: "MATCH / range-seek bound M additional sources",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age >= 50 MATCH (a)-[:%s]->(b) "+
				"RETURN a.age ORDER BY a.age", person, typeM),
		},
		{
			name: "MATCH / membership-seek bound M one source",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age = 20 MATCH (a)-[:%s]->(b) "+
				"RETURN a.age ORDER BY a.age", person, typeM),
		},
		{
			name: "MATCH / membership-seek bound M two sources",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age IN [20,30] MATCH (a)-[:%s]->(b) "+
				"RETURN a.age ORDER BY a.age", person, typeM),
		},
		{
			name: "MATCH / descending membership-seek bound M two sources",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age IN [30,20] MATCH (a)-[:%s]->(b) "+
				"RETURN a.age ORDER BY a.age DESC", person, typeM),
		},
		{
			name: "MATCH / membership-seek bound M three sources",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age IN [20,30,40] MATCH (a)-[:%s]->(b) "+
				"RETURN a.age ORDER BY a.age", person, typeM),
		},
		{
			name: "MATCH / membership-seek bound M missing value",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age IN [20,30,999] MATCH (a)-[:%s]->(b) "+
				"RETURN a.age ORDER BY a.age", person, typeM),
		},
		{
			name: "MATCH / membership-seek bound M duplicate value",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age IN [20,20,30] MATCH (a)-[:%s]->(b) "+
				"RETURN a.age ORDER BY a.age", person, typeM),
		},
		{
			name: "MATCH / range-seek bound R expansion before LIMIT",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age >= 20 MATCH (a)-[:%s]->(b) "+
				"MATCH (b)-[:%s]->(c:%s) WITH a,b,c ORDER BY a.age LIMIT 100 "+
				"RETURN a.age ORDER BY a.age", person, typeM, typeR, target),
		},
		{
			name: "MATCH / three bound interior nodes",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age >= 20 MATCH (a)-[:%s]->(b) "+
				"MATCH (b)-[:%s]->(c:%s) WITH a,b,c ORDER BY a.age LIMIT 100 "+
				"MATCH (:%s)-[:%s]->(a)-[:%s]->(b)-[:%s]->(c)-[:%s]->(:%s) "+
				"RETURN a.age ORDER BY a.age", person, typeM, typeR, target, root, typeS, typeM, typeR, typeSink, sink),
		},
		{
			name: "MATCH / three bound interior nodes deterministic LIMIT",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age >= 20 MATCH (a)-[:%s]->(b) "+
				"MATCH (b)-[r:%s]->(c:%s) WITH %s ORDER BY %s LIMIT 100 "+
				"MATCH (:%s)-[:%s]->(a)-[:%s]->(b)-[:%s]->(c)-[:%s]->(:%s) "+
				"RETURN a.age ORDER BY a.age", person, typeM, typeR, target, threeNodeWith, threeNodeOrderBy, root, typeS, typeM, typeR, typeSink, sink),
		},
		{
			name: "MATCH / four bound interior nodes",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age >= 20 MATCH (a)-[:%s]->(b) "+
				"MATCH (b)-[:%s]->(c:%s) MATCH (c)-[:%s]->(d:%s) WITH a,b,c,d ORDER BY a.age LIMIT 100 "+
				"MATCH (:%s)-[:%s]->(a)-[:%s]->(b)-[:%s]->(c)-[:%s]->(d)-[:%s]->(:%s) "+
				"RETURN a.age ORDER BY a.age", person, typeM, typeR, target, typeSink, sink, root, typeS, typeM, typeR, typeSink, typeTail, tail),
			nonUniqueOrderedLimit: true,
		},
		{
			name: "MATCH / four bound interior nodes deterministic LIMIT",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age >= 20 MATCH (a)-[:%s]->(b) "+
				"MATCH (b)-[:%s]->(c:%s) MATCH (c)-[:%s]->(d:%s) "+
				"WITH a,b,c,d ORDER BY a.age, id(a), id(b), id(c), id(d) LIMIT 100 "+
				"MATCH (:%s)-[:%s]->(a)-[:%s]->(b)-[:%s]->(c)-[:%s]->(d)-[:%s]->(:%s) "+
				"RETURN a.age ORDER BY a.age", person, typeM, typeR, target, typeSink, sink, root, typeS, typeM, typeR, typeSink, typeTail, tail),
		},
	}
	for _, subset := range []struct {
		name string
		ages string
	}{
		{name: "20 40", ages: "20,40"},
		{name: "25 30", ages: "25,30"},
		{name: "25 40", ages: "25,40"},
		{name: "30 40", ages: "30,40"},
		{name: "25 20 reversed", ages: "25,20"},
		{name: "20 25 40", ages: "20,25,40"},
		{name: "25 30 40", ages: "25,30,40"},
		{name: "30 25 20 reversed", ages: "30,25,20"},
	} {
		queries = append(queries, struct {
			name                  string
			query                 string
			nonUniqueOrderedLimit bool
			resultOnly            bool
		}{
			name: "MATCH / indexed ExpandInto subset ages " + subset.name,
			query: fmt.Sprintf("MATCH (a:%s)-[:%s]->(b:%s) WHERE a.age IN [%s] "+
				"WITH a,b,[1,2] AS copies UNWIND copies AS copy MATCH (a)-[:%s]->(b) "+
				"RETURN a.age, copy ORDER BY a.age, copy", person, typeM, companion, subset.ages, typeM),
		})
	}
	for index, size := range populationSizes {
		queries = append(queries, struct {
			name                  string
			query                 string
			nonUniqueOrderedLimit bool
			resultOnly            bool
		}{
			name: fmt.Sprintf("MATCH / indexed PartialTop population %d without expansion", size),
			query: fmt.Sprintf("MATCH (n:%s) WHERE n.value >= 1 WITH n ORDER BY n.value, id(n) LIMIT 100 "+
				"RETURN n.value ORDER BY n.value", populationLabels[index]),
		})
	}
	repeatedTieBreaker := envOr("INTERIOR_REPEATED_TIE_BREAKER", "id(n)")
	if repeatedTieBreaker != "id(n)" && repeatedTieBreaker != "n.ordinal" {
		panic("INTERIOR_REPEATED_TIE_BREAKER must be id(n) or n.ordinal")
	}
	if repeatedTieBreaker != "id(n)" {
		for index := range queries {
			if strings.Contains(queries[index].name, "repeated indexed PartialTop") {
				queries[index].query = strings.ReplaceAll(queries[index].query, "ORDER BY n.value, id(n)",
					"ORDER BY n.value, "+repeatedTieBreaker)
			}
		}
	}
	configuredLimit := envOr("INTERIOR_LIMIT", "")
	configuredLimits := envOr("INTERIOR_LIMITS", "")
	if configuredLimit != "" && configuredLimits != "" {
		panic("set only one of INTERIOR_LIMIT or INTERIOR_LIMITS")
	}
	if configuredLimits != "" {
		limitQueries := strings.Split(envOr("INTERIOR_LIMIT_QUERY", "MATCH / three bound interior nodes deterministic LIMIT"), ",")
		for _, configuredQuery := range limitQueries {
			limitQuery := strings.TrimSpace(configuredQuery)
			queryIndex := -1
			for index, query := range queries {
				if query.name == limitQuery {
					queryIndex = index
					break
				}
			}
			if queryIndex < 0 {
				panic(fmt.Sprintf("INTERIOR_LIMIT_QUERY %q is not registered", limitQuery))
			}
			base := queries[queryIndex]
			for index, configured := range strings.Split(configuredLimits, ",") {
				value := strings.TrimSpace(configured)
				limit, parseErr := strconv.Atoi(value)
				check("parse INTERIOR_LIMITS item %q: %v", value, parseErr)
				if limit < 1 {
					panic("INTERIOR_LIMITS values must be positive")
				}
				variant := base
				variant.query = strings.Replace(base.query, "LIMIT 100", fmt.Sprintf("LIMIT %d", limit), 1)
				if index == 0 {
					queries[queryIndex] = variant
				} else {
					queries = append(queries, variant)
				}
			}
		}
	} else if configuredLimit != "" {
		limit, parseErr := strconv.Atoi(configuredLimit)
		check("parse INTERIOR_LIMIT %q: %v", configuredLimit, parseErr)
		if limit < 1 {
			panic("INTERIOR_LIMIT must be positive")
		}
		for index := range queries {
			queries[index].query = strings.ReplaceAll(queries[index].query, "LIMIT 100", fmt.Sprintf("LIMIT %d", limit))
		}
	}
	if configuredSkip := envOr("INTERIOR_SKIP", ""); configuredSkip != "" {
		skip, parseErr := strconv.Atoi(configuredSkip)
		check("parse INTERIOR_SKIP %q: %v", configuredSkip, parseErr)
		if skip < 0 {
			panic("INTERIOR_SKIP must not be negative")
		}
		for index := range queries {
			queries[index].query = strings.ReplaceAll(queries[index].query, "SKIP 25", fmt.Sprintf("SKIP %d", skip))
		}
	}
	queryOnly := strings.TrimSpace(envOr("INTERIOR_QUERY_ONLY", ""))
	selectedQueryOnly := queryOnly != ""
	if selectedQueryOnly {
		selected := make(map[string]struct{})
		for _, name := range strings.Split(queryOnly, ",") {
			selected[strings.TrimSpace(name)] = struct{}{}
		}
		filtered := queries[:0]
		for _, query := range queries {
			if _, ok := selected[query.name]; ok {
				filtered = append(filtered, query)
			}
		}
		if len(filtered) == 0 {
			panic(fmt.Sprintf("INTERIOR_QUERY_ONLY %q does not match a registered interior query", queryOnly))
		}
		queries = filtered
	}
	interiorTerminalProbes := []struct {
		name  string
		query string
	}{
		{
			name: "bound pair then terminal R expansion",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age >= 20 MATCH (a)-[:%s]->(b) "+
				"WITH a,b ORDER BY a.age LIMIT 100 MATCH (b)-[:%s]->(:%s) RETURN a.age",
				person, typeM, typeR, target),
		},
		{
			name: "root-to-bound-pair then terminal R expansion",
			query: fmt.Sprintf("MATCH (a:%s) WHERE a.age >= 20 MATCH (a)-[:%s]->(b) "+
				"WITH a,b ORDER BY a.age LIMIT 100 MATCH (:%s)-[:%s]->(a)-[:%s]->(b)-[:%s]->(:%s) RETURN a.age",
				person, typeM, root, typeS, typeM, typeR, target),
		},
	}
	interiorTerminalDiagnostics := envOr("INTERIOR_TERMINAL_DIAGNOSTICS", "") == "1"
	requireProfileHitParity := interiorProfileHitsRequired(envOr("INTERIOR_REQUIRE_PROFILE_HITS", ""))
	var terminalProfileHitsDiffered bool
	var resultOnlyProbeRan bool
	plannerExpansionProbes := []plannerExpansionProbe{
		{
			name:  "bound outgoing to unlabelled target",
			query: fmt.Sprintf("MATCH (a:%s) MATCH (a)-[:%s]->(b) RETURN b", person, typeM),
		},
		{
			name:  "bound outgoing to labelled target",
			query: fmt.Sprintf("MATCH (b:%s) MATCH (b)-[:%s]->(:%s) RETURN b", companion, typeR, target),
		},
		{
			name:  "bound outgoing to named labelled target",
			query: fmt.Sprintf("MATCH (b:%s) MATCH (b)-[:%s]->(c:%s) RETURN c", companion, typeR, target),
		},
		{
			name: "dependent MATCH after bound labelled source",
			query: fmt.Sprintf("MATCH (a:%s) MATCH (a)-[:%s]->(b:%s) WITH a,b MATCH (b)-[:%s]->(c:%s) RETURN c",
				person, typeM, companion, typeR, target),
		},
		{
			name:  "bound incoming to labelled target",
			query: fmt.Sprintf("MATCH (a:%s) MATCH (a)<-[:%s]-(:%s) RETURN a", person, typeS, root),
		},
	}
	labelSelectivityProbes := []struct {
		name  string
		query string
	}{
		{name: "root label scan", query: fmt.Sprintf("MATCH (n:%s) RETURN n", root)},
		{name: "target label scan", query: fmt.Sprintf("MATCH (n:%s) RETURN n", target)},
		{name: "bounded S endpoint", query: fmt.Sprintf("MATCH (a:%s) WITH a ORDER BY id(a) LIMIT 100 MATCH (a)<-[:%s]-(n:%s) RETURN n", person, typeS, root)},
		{name: "bounded R endpoint", query: fmt.Sprintf("MATCH (b:%s) WITH b ORDER BY id(b) LIMIT 100 MATCH (b)-[:%s]->(n:%s) RETURN n", companion, typeR, target)},
	}
	quantifiedEstimateProbes := []quantifiedEstimateProbe{
		{
			name:  "directed quantified path",
			query: fmt.Sprintf("MATCH ((a:%s)-[:%s]->(b:%s)){1,2} RETURN 1 AS matched", qppPerson, qppEdge, qppPerson),
		},
		{
			name:  "undirected quantified path",
			query: fmt.Sprintf("MATCH ((a:%s)-[:%s]-(b:%s)){1,2} RETURN 1 AS matched", qppPerson, qppEdge, qppPerson),
		},
		{
			name:  "directed sparse path with self-loop fixture",
			query: fmt.Sprintf("MATCH ((a:%s)-[:%s]->(b:%s)){1} RETURN 1 AS matched", qppSparsePerson, qppSparseEdge, qppSparsePerson),
		},
		{
			name:  "undirected sparse path counts self-loop once",
			query: fmt.Sprintf("MATCH ((a:%s)-[:%s]-(b:%s)){1} RETURN 1 AS matched", qppSparsePerson, qppSparseEdge, qppSparsePerson),
		},
	}
	quantifiedEstimates := [][]quantifiedEstimateResult{
		make([]quantifiedEstimateResult, len(quantifiedEstimateProbes)),
		make([]quantifiedEstimateResult, len(quantifiedEstimateProbes)),
	}
	rangeQueries := []struct {
		name  string
		query string
	}{
		{name: "four unique / inclusive", query: fmt.Sprintf("MATCH (n:%s) WHERE n.age >= 30 RETURN n.age", person)},
		{name: "four unique / strict", query: fmt.Sprintf("MATCH (n:%s) WHERE n.age > 30 RETURN n.age", person)},
		{name: "four values in duplicate pairs / inclusive", query: fmt.Sprintf("MATCH (n:%s) WHERE n.value >= 2 RETURN n.value", few)},
		{name: "100 unique / inclusive", query: fmt.Sprintf("MATCH (n:%s) WHERE n.value >= 50 RETURN n.value", many)},
		{name: "1000 values / ten distinct / inclusive", query: fmt.Sprintf("MATCH (n:%s) WHERE n.value >= 5 RETURN n.value", repeated)},
	}
	for index, size := range populationSizes {
		threshold := (size + 1) / 2
		probe := struct {
			name  string
			query string
		}{
			name:  fmt.Sprintf("%d unique / inclusive", size),
			query: fmt.Sprintf("MATCH (n:%s) WHERE n.value >= %d RETURN n.value", populationLabels[index], threshold),
		}
		rangeQueries = append(rangeQueries, probe)
		rangeQueries = append(rangeQueries, struct {
			name  string
			query string
		}{
			name:  fmt.Sprintf("%d unique / strict", size),
			query: fmt.Sprintf("MATCH (n:%s) WHERE n.value > %d RETURN n.value", populationLabels[index], threshold),
		})
		upperThreshold := size / 2
		rangeQueries = append(rangeQueries, struct {
			name  string
			query string
		}{
			name:  fmt.Sprintf("%d unique / upper inclusive", size),
			query: fmt.Sprintf("MATCH (n:%s) WHERE n.value <= %d RETURN n.value", populationLabels[index], upperThreshold),
		})
		rangeQueries = append(rangeQueries, struct {
			name  string
			query string
		}{
			name:  fmt.Sprintf("%d unique / upper strict", size),
			query: fmt.Sprintf("MATCH (n:%s) WHERE n.value < %d RETURN n.value", populationLabels[index], upperThreshold),
		})
		if size == 5 || size == 10 || size == 11 || size == 20 {
			rangeQueries = append(rangeQueries, struct {
				name  string
				query string
			}{
				name:  fmt.Sprintf("%d unique / two strict bounds", size),
				query: fmt.Sprintf("MATCH (n:%s) WHERE n.value > 1 AND n.value < %d RETURN n.value", populationLabels[index], size),
			})
			rangeQueries = append(rangeQueries, struct {
				name  string
				query string
			}{
				name:  fmt.Sprintf("%d unique / mixed inclusive bounds", size),
				query: fmt.Sprintf("MATCH (n:%s) WHERE n.value >= 1 AND n.value < %d RETURN n.value", populationLabels[index], size),
			})
		}
	}

	engines := []struct {
		name     string
		driver   neo4j.DriverWithContext
		database string
	}{
		{name: "Neo4j", driver: neoDriver, database: neoDatabase},
		{name: "GrafQLite (.gqlite)", driver: gqlDriver, database: "gql"},
	}
	results := make([][][]any, len(engines))
	plans := make([][][]planMetric, len(engines))
	graphCountData := make([]map[string]any, len(engines))
	labelSelectivityPlans := make([][][]planMetric, len(engines))
	plannerExpansionPlans := make([][][]planMetric, len(engines))
	plannerExpansionRows := make([][]int64, len(engines))
	rangeEstimates := make([]rangeEstimate, len(rangeQueries))
	for engineIndex := range engines {
		labelSelectivityPlans[engineIndex] = make([][]planMetric, len(labelSelectivityProbes))
		plannerExpansionPlans[engineIndex] = make([][]planMetric, len(plannerExpansionProbes))
		plannerExpansionRows[engineIndex] = make([]int64, len(plannerExpansionProbes))
	}
	for i, test := range rangeQueries {
		rangeEstimates[i] = rangeEstimate{name: test.name}
	}
	for engineIndex, engine := range engines {
		session := engine.driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: engine.database, AccessMode: neo4j.AccessModeWrite})
		defer func(engine struct {
			name     string
			driver   neo4j.DriverWithContext
			database string
		}, session neo4j.SessionWithContext) {
			cleanup := engine.driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: engine.database, AccessMode: neo4j.AccessModeWrite})
			result, cleanupErr := cleanup.Run(ctx,
				"MATCH (n) WHERE any(label IN labels(n) WHERE label IN $labels) DETACH DELETE n",
				map[string]any{"labels": fixtureLabels.cleanupLabels(populationLabels)},
			)
			if cleanupErr == nil {
				_, cleanupErr = result.Consume(ctx)
			}
			if cleanupErr == nil {
				for _, index := range indexes {
					result, cleanupErr = cleanup.Run(ctx, "DROP INDEX "+index+" IF EXISTS", nil)
					if cleanupErr == nil {
						_, cleanupErr = result.Consume(ctx)
					}
					if cleanupErr != nil {
						break
					}
				}
			}
			_ = cleanup.Close(ctx)
			if cleanupErr != nil {
				fmt.Fprintf(os.Stderr, "cleanup %s fixture: %v\n", engine.name, cleanupErr)
				panic(cleanupErr)
			}
			_ = session.Close(ctx)
		}(engine, session)
		for _, statement := range fixtures {
			result, runErr := session.Run(ctx, statement, nil)
			if runErr == nil {
				_, runErr = result.Consume(ctx)
			}
			check("%s fixture %q: %v", engine.name, statement, runErr)
		}
		result, err := session.Run(ctx, "CALL db.awaitIndexes(30000)", nil)
		if err == nil {
			_, err = result.Consume(ctx)
		}
		check("%s wait for range index: %v", engine.name, err)
		if engine.name == "Neo4j" {
			result, err = session.Run(ctx, "CALL db.resampleOutdatedIndexes()", nil)
			if err == nil {
				_, err = result.Consume(ctx)
			}
			check("%s resample indexes before planner probes: %v", engine.name, err)
			result, err = session.Run(ctx, "CALL db.awaitIndexes(30000)", nil)
			if err == nil {
				_, err = result.Consume(ctx)
			}
			check("%s wait for resampled indexes: %v", engine.name, err)
			result, err = session.Run(ctx, "CALL db.prepareForReplanning()", nil)
			if err == nil {
				_, err = result.Consume(ctx)
			}
			check("%s prepare graph/index statistics for replanning: %v", engine.name, err)
		}
		results[engineIndex] = make([][]any, len(queries))
		plans[engineIndex] = make([][]planMetric, len(queries))
		for queryIndex, test := range queries {
			result, err := session.Run(ctx, interiorProfileStatement(test.query), nil)
			check("%s PROFILE %s: %v", engine.name, test.name, err)
			for result.Next(ctx) {
				results[engineIndex][queryIndex] = append(results[engineIndex][queryIndex], append([]any(nil), result.Record().Values...))
			}
			check("%s consume %s: %v", engine.name, test.name, result.Err())
			summary, err := result.Consume(ctx)
			check("%s summary %s: %v", engine.name, test.name, err)
			if interiorDumpPlan {
				fmt.Printf("PLAN ROOT ARGS %s / %s: %#v\n", engine.name, test.name, summary.Profile().Arguments())
				dumpPlanOperatorArguments(engine.name, test.name, summary.Profile())
			}
			if envOr("INTERIOR_DUMP_INPUT_GROUPS", "") == "1" && strings.HasPrefix(test.name, "MATCH / four bound interior nodes") {
				prefixAndOrder := strings.SplitN(test.query, "WITH a,b,c,d ORDER BY ", 2)
				if len(prefixAndOrder) != 2 {
					panic("four-anchor group diagnostic query has no ordered LIMIT boundary")
				}
				prefixAndLimit := strings.SplitN(prefixAndOrder[1], " MATCH ", 2)
				if len(prefixAndLimit) != 2 {
					panic("four-anchor group diagnostic query has no post-LIMIT MATCH")
				}
				orderAndLimit := strings.SplitN(prefixAndLimit[0], " LIMIT ", 2)
				if len(orderAndLimit) != 2 {
					panic("four-anchor group diagnostic query has no LIMIT value")
				}
				collectGroups := func(groupQuery string) [][]any {
					groupResult, groupErr := session.Run(ctx, groupQuery, nil)
					check("%s read four-anchor input group cardinalities: %v", engine.name, groupErr)
					var groups [][]any
					for groupResult.Next(ctx) {
						groups = append(groups, append([]any(nil), groupResult.Record().Values...))
					}
					check("%s consume four-anchor input group cardinalities: %v", engine.name, groupResult.Err())
					return groups
				}
				prefix := prefixAndOrder[0]
				beforeLimit := collectGroups(prefix + "RETURN a.age, id(c), count(*) ORDER BY a.age, id(c)")
				limitedPrefix := prefix + "WITH a,b,c,d ORDER BY " + orderAndLimit[0] + " LIMIT " + strings.Fields(orderAndLimit[1])[0]
				afterLimit := collectGroups(limitedPrefix + " RETURN a.age, id(c), count(*) ORDER BY a.age, id(c)")
				fmt.Printf("FOUR-ANCHOR INPUT GROUPS %s / %s: before-limit=%v after-limit=%v\n", engine.name, test.name, beforeLimit, afterLimit)
				beforeLeadingKey := collectGroups(prefix + "RETURN a.age, count(*) ORDER BY a.age")
				afterLeadingKey := collectGroups(limitedPrefix + " RETURN a.age, count(*) ORDER BY a.age")
				fmt.Printf("FOUR-ANCHOR LEADING-KEY GROUPS %s / %s: before-limit=%v after-limit=%v\n",
					engine.name, test.name, beforeLeadingKey, afterLeadingKey)
			}
			if envOr("INTERIOR_DUMP_INPUT_GROUPS", "") == "1" &&
				test.name == "MATCH / three bound interior nodes deterministic LIMIT" {
				prefixAndOrder := strings.SplitN(test.query, "WITH a,b,c,r ORDER BY ", 2)
				if len(prefixAndOrder) != 2 {
					panic("three-anchor group diagnostic query has no ordered LIMIT boundary")
				}
				prefixAndLimit := strings.SplitN(prefixAndOrder[1], " MATCH ", 2)
				if len(prefixAndLimit) != 2 {
					panic("three-anchor group diagnostic query has no post-LIMIT MATCH")
				}
				orderAndLimit := strings.SplitN(prefixAndLimit[0], " LIMIT ", 2)
				if len(orderAndLimit) != 2 {
					panic("three-anchor group diagnostic query has no LIMIT value")
				}
				collectGroups := func(groupQuery string) [][]any {
					groupResult, groupErr := session.Run(ctx, groupQuery, nil)
					check("%s read three-anchor source-group cardinalities: %v", engine.name, groupErr)
					var groups [][]any
					for groupResult.Next(ctx) {
						groups = append(groups, append([]any(nil), groupResult.Record().Values...))
					}
					check("%s consume three-anchor source-group cardinalities: %v", engine.name, groupResult.Err())
					return groups
				}
				prefix := prefixAndOrder[0]
				limitedPrefix := prefix + "WITH a,b,c,r ORDER BY " + orderAndLimit[0] + " LIMIT " + strings.Fields(orderAndLimit[1])[0]
				for _, grouping := range []struct {
					name, keys string
				}{
					{name: "age/entity", keys: "a.age, id(a)"},
					{name: "age/pair", keys: "a.age, id(a), id(b)"},
					{name: "age/path", keys: "a.age, id(a), id(b), id(c), id(r)"},
				} {
					before := collectGroups(prefix + "RETURN " + grouping.keys + ", count(*) ORDER BY " + grouping.keys)
					after := collectGroups(limitedPrefix + " RETURN " + grouping.keys + ", count(*) ORDER BY " + grouping.keys)
					fmt.Printf("THREE-ANCHOR SOURCE GROUPS %s / %s / %s: before-limit=%v after-limit=%v\n",
						engine.name, test.name, grouping.name, before, after)
				}
			}
			collectPlan(summary.Profile(), &plans[engineIndex][queryIndex], 0)
			if envOr("INTERIOR_DUMP_PLAN", "") == "1" {
				fmt.Printf("PLAN METRICS %s / %s: %+v\n", engine.name, test.name, plans[engineIndex][queryIndex])
				if engine.name == "GrafQLite (.gqlite)" {
					profiled, profileErr := database.Query(interiorProfileStatement(test.query))
					check("read local raw PROFILE for %s: %v", test.name, profileErr)
					fmt.Printf("LOCAL RAW PROFILE %s: %#v\n", test.name, profiled.Profile)
					if envOr("INTERIOR_DUMP_MEASUREMENTS", "") == "1" {
						fmt.Printf("LOCAL OPERATOR MEASUREMENTS %s: %#v\n", test.name, profiled.OperatorMeasurements)
					}
				}
			}
			if envOr("INTERIOR_DUMP_MEASUREMENTS", "") == "1" &&
				(strings.Contains(test.name, "PartialTop without expansion") ||
					strings.Contains(test.name, "PartialTop population") ||
					test.name == "MATCH / three bound interior nodes deterministic LIMIT" ||
					test.name == "MATCH / four bound interior nodes deterministic LIMIT") {
				fmt.Printf("ORDERED LIMIT PROFILE ROWS %s / %s query=%q (extraAge=%d extraR=%d skewR=%d): Projection=%v PartialTop=%v Expand(All)=%v NodeIndexSeekByRange=%v\n",
					engine.name, test.name, test.query, extraAgeNodes, extraREdgeCopies, skewedREdgeCopies,
					operatorRowCounts(plans[engineIndex][queryIndex], "Projection"),
					operatorRowCounts(plans[engineIndex][queryIndex], "PartialTop"),
					operatorRowCounts(plans[engineIndex][queryIndex], "Expand(All)"),
					operatorRowCounts(plans[engineIndex][queryIndex], "NodeIndexSeekByRange"))
			}
		}
		if envOr("INTERIOR_DUMP_MEASUREMENTS", "") == "1" && engine.name == "GrafQLite (.gqlite)" {
			for _, test := range queries {
				profiled, profileErr := database.Query(interiorProfileStatement(test.query))
				check("read local match measurements for %s: %v", test.name, profileErr)
				for operatorIndex, measurement := range profiled.OperatorMeasurements {
					for patternIndex, pattern := range measurement.MatchPatternHits {
						for relationshipIndex, expansion := range pattern.RelationshipExpansions {
							fmt.Printf("MATCH MEASUREMENT %s operator=%d stage-rows=%d pattern-rows=%d projection-rows=%d ordered-limit=%d read-ahead=%d probe-hits=%d probe-rel=%d node-rows=%d node-scan=%d pattern=%d relationship=%d: rows=%d candidates=%d input=%d consumed=%d distinct=%d bound=%d pairs-prior-groups=%d matched=%d hits=%d endpoint-record=%d endpoint-label=%d\n", test.name, operatorIndex, measurement.Rows, pattern.MatchedRows, measurement.ProjectionRows, measurement.OrderedOutputLimit, measurement.OrderedOutputLimitReadAhead, pattern.OrderedOutputLimitProbeHits, expansion.OrderedOutputLimitProbeHits, pattern.NodeRows, pattern.NodeScan, patternIndex, relationshipIndex, expansion.Rows, expansion.CandidateRelationships, expansion.InputRows, expansion.InputRowsConsumed, expansion.DistinctInputNodes, expansion.BoundInputRows, expansion.DistinctBoundPairsWithPriorRelationshipGroups, expansion.MatchedInputRows, expansion.DBHits, expansion.EndpointNodeRecordHits, expansion.EndpointLabelHits)
						}
					}
				}
			}
		}
		if selectedQueryOnly {
			check("close %s selected-query session: %v", engine.name, session.Close(ctx))
			continue
		}
		if interiorTerminalDiagnostics {
			for _, probe := range interiorTerminalProbes {
				result, err := session.Run(ctx, interiorProfileStatement(probe.query), nil)
				check("%s PROFILE terminal-expansion probe %s: %v", engine.name, probe.name, err)
				for result.Next(ctx) {
				}
				check("%s consume terminal-expansion probe %s: %v", engine.name, probe.name, result.Err())
				summary, err := result.Consume(ctx)
				check("%s summary terminal-expansion probe %s: %v", engine.name, probe.name, err)
				var metrics []planMetric
				collectPlan(summary.Profile(), &metrics, 0)
				metric := findPlanMetricWithDetail(metrics, "Expand(All)", ":"+typeR)
				fmt.Printf("TERMINAL R DIAGNOSTIC %s / %s: %v plan=%v\n", engine.name, probe.name, metric, metrics)
			}
		}
		for probeIndex, probe := range labelSelectivityProbes {
			result, err := session.Run(ctx, "PROFILE "+probe.query, nil)
			check("%s PROFILE label-selectivity probe %s: %v", engine.name, probe.name, err)
			var rows int64
			for result.Next(ctx) {
				rows++
			}
			check("%s consume label-selectivity probe %s: %v", engine.name, probe.name, result.Err())
			summary, err := result.Consume(ctx)
			check("%s summary label-selectivity probe %s: %v", engine.name, probe.name, err)
			var metrics []planMetric
			collectPlan(summary.Profile(), &metrics, 0)
			labelSelectivityPlans[engineIndex][probeIndex] = metrics
			fmt.Printf("LABEL SELECTIVITY %s / %s: rows=%d plan=%v\n", engine.name, probe.name, rows, metrics)
			if engine.name == "GrafQLite (.gqlite)" && envOr("INTERIOR_DUMP_LABEL_MEASUREMENTS", "") == "1" {
				profiled, profileErr := database.Query(interiorProfileStatement(probe.query))
				check("read local label-selectivity measurements for %s: %v", probe.name, profileErr)
				fmt.Printf("LABEL SELECTIVITY MEASUREMENTS %s: %#v\n", probe.name, profiled.OperatorMeasurements)
			}
		}
		if interiorEstimateOnly {
			check("close %s isolated interior-estimate session: %v", engine.name, session.Close(ctx))
			continue
		}
		for queryIndex, test := range rangeQueries {
			result, err := session.Run(ctx, "PROFILE "+test.query, nil)
			check("%s PROFILE range-estimate probe %s: %v", engine.name, test.name, err)
			rowCount := 0
			for result.Next(ctx) {
				rowCount++
			}
			check("%s consume range-estimate probe %s: %v", engine.name, test.name, result.Err())
			summary, err := result.Consume(ctx)
			check("%s summary range-estimate probe %s: %v", engine.name, test.name, err)
			var metrics []planMetric
			collectPlan(summary.Profile(), &metrics, 0)
			var estimate any
			var details string
			for _, metric := range metrics {
				if strings.Contains(metric.operator, "NodeIndexSeekByRange") {
					estimate = metric.estimatedRows
					details = metric.details
					break
				}
			}
			if estimate == nil {
				fail("%s range-estimate probe %s has no NodeIndexSeekByRange; plan=%v", engine.name, test.name, metrics)
			}
			if engineIndex == 0 {
				rangeEstimates[queryIndex].neoEstimate = estimate
				rangeEstimates[queryIndex].neoDetails = details
				rangeEstimates[queryIndex].neoRows = rowCount
			} else {
				rangeEstimates[queryIndex].gqlEstimate = estimate
				rangeEstimates[queryIndex].gqlDetails = details
				rangeEstimates[queryIndex].gqlRows = rowCount
			}
		}
		for probeIndex, probe := range plannerExpansionProbes {
			result, err := session.Run(ctx, "PROFILE "+probe.query, nil)
			check("%s PROFILE planner-expansion probe %s: %v", engine.name, probe.name, err)
			var rowCount int64
			for result.Next(ctx) {
				rowCount++
			}
			check("%s consume planner-expansion probe %s: %v", engine.name, probe.name, result.Err())
			summary, err := result.Consume(ctx)
			check("%s summary planner-expansion probe %s: %v", engine.name, probe.name, err)
			var metrics []planMetric
			collectPlan(summary.Profile(), &metrics, 0)
			fmt.Printf("PLANNER EXPANSION PROBE %s / %s: %v\n", engine.name, probe.name, metrics)
			if engine.name == "GrafQLite (.gqlite)" && envOr("INTERIOR_DUMP_MEASUREMENTS", "") == "1" {
				profiled, profileErr := database.Query(interiorProfileStatement(probe.query))
				check("read local planner-expansion measurements for %s: %v", probe.name, profileErr)
				fmt.Printf("PLANNER EXPANSION MATCH MEASUREMENTS %s: %#v\n", probe.name, profiled.OperatorMeasurements)
				if interiorDumpPlan {
					fmt.Printf("PLANNER EXPANSION RAW PROFILE %s: %#v\n", probe.name, profiled.Profile)
				}
			}
			plannerExpansionPlans[engineIndex][probeIndex] = metrics
			plannerExpansionRows[engineIndex][probeIndex] = rowCount
		}
		for probeIndex, probe := range quantifiedEstimateProbes {
			profiled, err := session.Run(ctx, "PROFILE "+probe.query, nil)
			check("%s PROFILE quantified-estimate probe %s: %v", engine.name, probe.name, err)
			var rows int64
			for profiled.Next(ctx) {
				rows++
			}
			check("%s consume quantified-estimate results %s: %v", engine.name, probe.name, profiled.Err())
			summary, err := profiled.Consume(ctx)
			check("%s summary quantified-estimate probe %s: %v", engine.name, probe.name, err)
			var metrics []planMetric
			collectPlan(summary.Profile(), &metrics, 0)
			if len(metrics) == 0 {
				fail("%s quantified-estimate probe %s has no PROFILE metrics", engine.name, probe.name)
				continue
			}
			estimate, ok := metrics[0].estimatedRows.(float64)
			if !ok {
				fail("%s quantified-estimate probe %s root estimate has type %T; plan=%v", engine.name, probe.name, metrics[0].estimatedRows, metrics)
				continue
			}
			quantifiedEstimates[engineIndex][probeIndex] = quantifiedEstimateResult{estimate: estimate, rows: rows}
			fmt.Printf("QUANTIFIED ESTIMATE %s / %s: rows=%d estimatedRows=%.12g\n", engine.name, probe.name, rows, estimate)
		}
		check("close %s session: %v", engine.name, session.Close(ctx))
	}
	if selectedQueryOnly {
		for queryIndex, test := range queries {
			failureCount := len(differentialFailures)
			if !reflect.DeepEqual(results[0][queryIndex], results[1][queryIndex]) {
				fail("selected-query result rows differ for %s", test.name)
				continue
			}
			if test.resultOnly {
				fmt.Printf("SELECTED QUERY %s: result parity PASS (%d rows; PROFILE not asserted)\n",
					test.name, len(results[0][queryIndex]))
				continue
			}
			if difference := profileOperatorRowsDifference(plans[0][queryIndex], plans[1][queryIndex]); difference != "" {
				fail("selected-query PROFILE operator/row counters differ for %s: %s", test.name, difference)
			}
			if differences := profileDBHitDifferences(plans[0][queryIndex], plans[1][queryIndex]); len(differences) > 0 {
				fail("selected-query PROFILE dbHits differ for %s: %v; pipeline totals: %v", test.name, differences,
					profilePipelineDBHitTotals(plans[0][queryIndex], plans[1][queryIndex]))
			}
			if len(differentialFailures) == failureCount {
				fmt.Printf("SELECTED QUERY ROW/PROFILE PASS %s: rows=%d; Neo4j %s; GrafQLite %s\n",
					test.name, len(results[0][queryIndex]), expansionProfileSummary(plans[0][queryIndex]),
					expansionProfileSummary(plans[1][queryIndex]))
			}
		}
		if len(differentialFailures) > 0 {
			panic(strings.Join(differentialFailures, "\n"))
		}
		fmt.Println("SELECTED QUERY ROW/PROFILE CHECK: PASS")
		return
	}
	if !interiorEstimateOnly {
		for probeIndex, probe := range plannerExpansionProbes {
			neoMetrics := plannerExpansionPlans[0][probeIndex]
			gqlMetrics := plannerExpansionPlans[1][probeIndex]
			if probe.name == "dependent MATCH after bound labelled source" {
				neoMetric := findPlanMetricWithDetail(neoMetrics, "Expand(All)", ":"+typeR)
				gqlMetric := findPlanMetricWithDetail(gqlMetrics, "Expand(All)", ":"+typeR)
				if neoMetric == nil || gqlMetric == nil || plannerExpansionRows[0][probeIndex] != plannerExpansionRows[1][probeIndex] ||
					neoMetric.rows != gqlMetric.rows {
					fail("planner-expansion probe %s differs on result rows/Expand(All): Neo4j=%v resultRows=%d GrafQLite=%v resultRows=%d",
						probe.name, neoMetric, plannerExpansionRows[0][probeIndex], gqlMetric, plannerExpansionRows[1][probeIndex])
				} else if neoMetric.hits != gqlMetric.hits {
					fail("planner-expansion probe %s PROFILE dbHits differ: Neo4j=%d GrafQLite=%d",
						probe.name, neoMetric.hits, gqlMetric.hits)
				} else {
					fmt.Printf("PLANNER EXPANSION PROFILE %s: rows/dbHits PASS (%d/%d)\n",
						probe.name, neoMetric.rows, neoMetric.hits)
				}
				continue
			}
			neoScan := findPlanMetric(neoMetrics, "DirectedRelationshipTypeScan")
			gqlScan := findPlanMetric(gqlMetrics, "DirectedRelationshipTypeScan")
			if (neoScan == nil) != (gqlScan == nil) {
				fail("planner-expansion probe %s operator choice differs: Neo4j=%v GrafQLite=%v", probe.name, neoScan, gqlScan)
				continue
			}
			operator := "DirectedRelationshipTypeScan"
			neoMetric, gqlMetric := neoScan, gqlScan
			if neoMetric == nil {
				operator = "Expand(All)"
				if findPlanMetric(neoMetrics, "Expand(Into)") != nil {
					operator = "Expand(Into)"
				}
				neoMetric = findPlanMetric(neoMetrics, operator)
				gqlMetric = findPlanMetric(gqlMetrics, operator)
			}
			if neoMetric == nil || gqlMetric == nil || !reflect.DeepEqual(neoMetric.estimatedRows, gqlMetric.estimatedRows) ||
				neoMetric.rows != gqlMetric.rows || neoMetric.hits != gqlMetric.hits || plannerExpansionRows[0][probeIndex] != plannerExpansionRows[1][probeIndex] {
				fail("planner-expansion probe %s differs on %s: Neo4j=%v resultRows=%d GrafQLite=%v resultRows=%d",
					probe.name, operator, neoMetric, plannerExpansionRows[0][probeIndex], gqlMetric, plannerExpansionRows[1][probeIndex])
			}
		}
	}
	if interiorEstimateOnly {
		// The degree-summary read warms relationship/index state and changes
		// subsequent PROFILE diagnostics on Neo4j. Keep it after the measurements
		// so this mode remains usable for isolating dbHits.
		for _, engine := range engines {
			session := engine.driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: engine.database, AccessMode: neo4j.AccessModeRead})
			retrieveInteriorREdgeDegreeSummary(ctx, session, engine.name, companion, typeR, target,
				int64(6), int64(1+extraREdgeCopies), int64(1+extraREdgeCopies+skewedREdgeCopies))
			check("close %s post-profile degree-summary session: %v", engine.name, session.Close(ctx))
		}
	}
	if !skipLabelSelectivity {
		for probeIndex, probe := range labelSelectivityProbes {
			operator := "Expand(All)"
			if strings.HasSuffix(probe.name, "label scan") {
				operator = "NodeByLabelScan"
			} else if neo := findPlanMetric(labelSelectivityPlans[0][probeIndex], "Expand(Into)"); neo != nil {
				operator = "Expand(Into)"
			}
			neoMetric := findPlanMetric(labelSelectivityPlans[0][probeIndex], operator)
			gqlMetric := findPlanMetric(labelSelectivityPlans[1][probeIndex], operator)
			if neoMetric == nil || gqlMetric == nil {
				fail("label-selectivity probe %s is missing %s: Neo4j=%v GrafQLite=%v", probe.name, operator, neoMetric, gqlMetric)
				continue
			}
			if !reflect.DeepEqual(neoMetric.estimatedRows, gqlMetric.estimatedRows) || neoMetric.rows != gqlMetric.rows {
				fail("label-selectivity probe %s differs: Neo4j estimate/rows=%v/%d GrafQLite=%v/%d", probe.name,
					neoMetric.estimatedRows, neoMetric.rows, gqlMetric.estimatedRows, gqlMetric.rows)
			}
			if neoMetric.hits != gqlMetric.hits {
				fail("label-selectivity probe %s PROFILE dbHits differ: Neo4j=%d GrafQLite=%d", probe.name,
					neoMetric.hits, gqlMetric.hits)
			}
		}
	}
	if len(differentialFailures) == 0 {
		fmt.Println("LABEL-SCAN/BOUND-EXPANSION ESTIMATE CHECK: PASS")
	}
	if envOr("INTERIOR_LABEL_SELECTIVITY_ONLY", "") == "1" {
		if skipLabelSelectivity {
			fail("INTERIOR_LABEL_SELECTIVITY_ONLY cannot be combined with INTERIOR_SKIP_LABEL_SELECTIVITY")
		}
		if len(differentialFailures) > 0 {
			panic(strings.Join(differentialFailures, "\n"))
		}
		fmt.Println("BOUNDED ENDPOINT LABEL-SELECTIVITY CHECK: PASS")
		return
	}
	if interiorEstimateOnly && envOr("INTERIOR_DUMP_GRAPH_COUNTS", "") == "1" {
		// The isolated-estimate branch returns before the broader range/index
		// corpus below, so dump the graph statistics here rather than relying on
		// the later composite-index diagnostics (which are intentionally skipped).
		for _, engine := range engines {
			statsSession := engine.driver.NewSession(ctx, neo4j.SessionConfig{
				DatabaseName: engine.database,
				AccessMode:   neo4j.AccessModeRead,
			})
			retrieveGraphCountData(ctx, statsSession, engine.name)
			check("close %s isolated graph-count session: %v", engine.name, statsSession.Close(ctx))
		}
	}
	if interiorEstimateOnly {
		for queryIndex, test := range queries {
			interiorAnchorQuery := strings.Contains(test.name, "bound interior nodes")
			fmt.Printf("ISOLATED %s\n", test.name)
			if interiorAnchorQuery {
				printInteriorBranchEstimates(engines[0].name, plans[0][queryIndex])
				printInteriorBranchEstimates(engines[1].name, plans[1][queryIndex])
				neoBranchOrder := interiorEndpointBranchOrder(plans[0][queryIndex])
				gqlBranchOrder := interiorEndpointBranchOrder(plans[1][queryIndex])
				fmt.Printf("  endpoint branch order: Neo4j=%v GrafQLite=%v\n", neoBranchOrder, gqlBranchOrder)
				if !reflect.DeepEqual(neoBranchOrder, gqlBranchOrder) {
					fail("endpoint branch order differs for %s: Neo4j=%v GrafQLite=%v", test.name, neoBranchOrder, gqlBranchOrder)
				}
				if !interiorPlannerEstimatesMatch(plans[0][queryIndex], plans[1][queryIndex]) {
					fail("interior planner estimates differ for %s: Neo4j filters/Expand(Into)=%v/%v GrafQLite=%v/%v",
						test.name, interiorFilterEstimates(plans[0][queryIndex]), interiorExpandIntoEstimate(plans[0][queryIndex]),
						interiorFilterEstimates(plans[1][queryIndex]), interiorExpandIntoEstimate(plans[1][queryIndex]))
				}
			}
			if !test.nonUniqueOrderedLimit && !test.resultOnly {
				if differences := profileDBHitDifferences(plans[0][queryIndex], plans[1][queryIndex]); len(differences) > 0 {
					fail("isolated PROFILE dbHits differ for %s: %v; pipeline totals: %v", test.name, differences,
						profilePipelineDBHitTotals(plans[0][queryIndex], plans[1][queryIndex]))
				} else {
					fmt.Println("  isolated PROFILE dbHits: PASS")
				}
				if difference := profileOperatorRowsDifference(plans[0][queryIndex], plans[1][queryIndex]); difference != "" {
					fail("isolated PROFILE operator/row shape differs for %s: %s", test.name, difference)
				}
				if interiorAnchorQuery {
					if difference := profileExpandIntoDBHitDifference(plans[0][queryIndex], plans[1][queryIndex]); difference != "" {
						fail("isolated Expand(Into) PROFILE dbHits differ for %s: %s", test.name, difference)
					}
					if difference := profileExpandAllTypeDBHitDifference(plans[0][queryIndex], plans[1][queryIndex], typeR); difference != "" {
						terminalProfileHitsDiffered = true
						fmt.Printf("  terminal Expand(All) %s PROFILE dbHits: DIFFER: %s\n", typeR, difference)
						if requireProfileHitParity {
							fail("terminal Expand(All) %s PROFILE dbHits differ for %s: %s", typeR, test.name, difference)
						}
					} else {
						fmt.Printf("  terminal Expand(All) %s PROFILE dbHits: PASS\n", typeR)
					}
				}
			}
			if interiorDumpPlan {
				fmt.Printf("PLAN METRICS Neo4j/GrafQLite / %s\n", test.name)
				printPlanMetrics(engines[0].name, plans[0][queryIndex])
				printPlanMetrics(engines[1].name, plans[1][queryIndex])
			}
			if !reflect.DeepEqual(results[0][queryIndex], results[1][queryIndex]) {
				fail("isolated result rows differ for %s", test.name)
			} else if test.resultOnly {
				resultOnlyProbeRan = true
				fmt.Printf("  result-only differential: PASS (%d selected node ordinals); PROFILE parity intentionally not asserted\n", len(results[0][queryIndex]))
			}
			if strings.Contains(test.name, "bound interior nodes") &&
				(!containsOperator(plans[0][queryIndex], "Expand(Into)") || !containsOperator(plans[1][queryIndex], "Expand(Into)")) {
				fail("isolated Expand(Into) missing for %s", test.name)
			}
		}
		if len(differentialFailures) > 0 {
			panic(strings.Join(differentialFailures, "\n"))
		}
		if terminalProfileHitsDiffered {
			fmt.Println("ISOLATED INTERIOR-ANCHOR DIAGNOSTIC COMPLETE: terminal PROFILE dbHits differ (explicitly not gated)")
		} else if resultOnlyProbeRan {
			fmt.Println("ISOLATED RESULT CHECK: selected node ordinals match; PROFILE parity was not asserted for the result-only probe")
		} else {
			fmt.Println("ISOLATED INTERIOR-ANCHOR CHECK: PASS; branch order, estimates, PROFILE rows, and dbHits match")
		}
		return
	}
	for probeIndex, probe := range quantifiedEstimateProbes {
		neo, gql := quantifiedEstimates[0][probeIndex], quantifiedEstimates[1][probeIndex]
		if neo.rows != gql.rows || math.Abs(neo.estimate-gql.estimate) > 1e-9 {
			fail("quantified-estimate probe %s differs: Neo4j rows/estimate=%d/%.12g GrafQLite=%d/%.12g", probe.name, neo.rows, neo.estimate, gql.rows, gql.estimate)
		}
	}
	for _, estimate := range rangeEstimates {
		fmt.Printf("RANGE ESTIMATE %s: Neo4j=%v (%d rows), GrafQLite=%v (%d rows)\n", estimate.name, estimate.neoEstimate, estimate.neoRows, estimate.gqlEstimate, estimate.gqlRows)
		neoDetails, gqlDetails := normalizeRangeSeekDetails(estimate.neoDetails), normalizeRangeSeekDetails(estimate.gqlDetails)
		if neoDetails != gqlDetails {
			fail("range seek details differ for %s: Neo4j=%q GrafQLite=%q", estimate.name, neoDetails, gqlDetails)
		}
		if estimate.neoRows != estimate.gqlRows {
			fail("range-estimate probe result counts differ for %s: Neo4j=%d GrafQLite=%d", estimate.name, estimate.neoRows, estimate.gqlRows)
		}
		neoEstimate, neoOK := estimate.neoEstimate.(float64)
		gqlEstimate, gqlOK := estimate.gqlEstimate.(float64)
		if !neoOK || !gqlOK || math.Abs(neoEstimate-gqlEstimate) > 1e-9 {
			fail("range-seek EstimatedRows differ for %s: Neo4j=%v GrafQLite=%v", estimate.name, estimate.neoEstimate, estimate.gqlEstimate)
		}
	}
	if envOr("RANGE_ESTIMATE_ONLY", "") == "1" {
		if len(differentialFailures) > 0 {
			panic(strings.Join(differentialFailures, "\n"))
		}
		fmt.Println("RANGE ESTIMATE POPULATION PROBE: PASS (row counts and EstimatedRows equal)")
		return
	}

	skippedAmbiguousFourAnchor := false
	for queryIndex, test := range queries {
		if skewedREdgeCopies > 0 && test.name == "MATCH / four bound interior nodes" {
			skippedAmbiguousFourAnchor = true
			fmt.Println("SKIP strict four-anchor comparison: ORDER BY a.age leaves tied rows before LIMIT; group dump is diagnostic only")
			continue
		}
		fmt.Printf("%s\n  Neo4j rows:    %v\n  GrafQLite rows: %v\n", test.name, results[0][queryIndex], results[1][queryIndex])
		fmt.Printf("  Neo4j plan:    %v\n  GrafQLite plan: %v\n", plans[0][queryIndex], plans[1][queryIndex])
		if !reflect.DeepEqual(results[0][queryIndex], results[1][queryIndex]) {
			fail("result rows differ for %s", test.name)
		}
		if test.resultOnly {
			resultOnlyProbeRan = true
			fmt.Printf("  result-only differential: PASS (%d selected node ordinals); PROFILE parity intentionally not asserted\n", len(results[0][queryIndex]))
			continue
		}
		if containsSort(plans[0][queryIndex]) != containsSort(plans[1][queryIndex]) {
			fail("Sort presence differs for %s", test.name)
		}
		if strings.Contains(test.name, "bound interior nodes") &&
			(!containsOperator(plans[0][queryIndex], "Expand(Into)") || !containsOperator(plans[1][queryIndex], "Expand(Into)")) {
			fail("Expand(Into) missing from one engine for %s", test.name)
		}
		for engineIndex, engine := range engines {
			if containsProjectionDetails(plans[engineIndex][queryIndex], "a, b") {
				fail("redundant identity Projection(a, b) remains in %s plan for %s", engine.name, test.name)
			}
		}
		if strings.HasPrefix(test.name, "OPTIONAL") &&
			(!containsOperator(plans[0][queryIndex], "Apply") || !containsOperator(plans[1][queryIndex], "Apply") ||
				!containsOperator(plans[0][queryIndex], "Argument") || !containsOperator(plans[1][queryIndex], "Argument")) {
			fail("correlated OPTIONAL MATCH is missing Apply/Argument in one engine for %s", test.name)
		}
		if strings.HasPrefix(test.name, "OPTIONAL") {
			for engineIndex, engine := range engines {
				for _, operator := range []string{"Optional", "Argument"} {
					metric := findPlanMetric(plans[engineIndex][queryIndex], operator)
					got := "<missing>"
					if metric != nil {
						got = metric.details
					}
					if got != "a, b" {
						fail("%s %s Details for correlated OPTIONAL MATCH = %q, want %q", engine.name, operator, got, "a, b")
					}
				}
			}
		}
		if !test.nonUniqueOrderedLimit && !test.resultOnly {
			if difference := profileOperatorRowsDifference(plans[0][queryIndex], plans[1][queryIndex]); difference != "" {
				fail("PROFILE operator/row counters differ for %s query=%q: %s", test.name, test.query, difference)
			}
			if containsOperator(plans[0][queryIndex], "Expand(Into)") || containsOperator(plans[1][queryIndex], "Expand(Into)") {
				if difference := profileExpandIntoDBHitDifference(plans[0][queryIndex], plans[1][queryIndex]); difference != "" {
					fail("PROFILE Expand(Into) dbHits differ for %s: %s", test.name, difference)
				}
			}
		}
		if test.name == "MATCH / two bound interior nodes" {
			if difference := profileExpandAllTypeDBHitDifference(plans[0][queryIndex], plans[1][queryIndex], typeS); difference != "" {
				fail("PROFILE Expand(All) dbHits differ for %s / %s: %s", test.name, typeS, difference)
			}
		}
		if !test.nonUniqueOrderedLimit && !test.resultOnly {
			if difference := profileAnonymousFilterLabelDifference(plans[0][queryIndex], plans[1][queryIndex]); difference != "" {
				fail("PROFILE endpoint-arm order differs for %s: %s", test.name, difference)
			}
			if difference := profileIntoRelationshipDetailsDifference(plans[0][queryIndex], plans[1][queryIndex]); difference != "" {
				fail("PROFILE Expand(Into) pattern direction differs for %s: %s", test.name, difference)
			}
			if differences := profileDBHitDifferences(plans[0][queryIndex], plans[1][queryIndex]); len(differences) > 0 {
				fail("PROFILE dbHits differ for %s: %v; pipeline totals: %v", test.name, differences,
					profilePipelineDBHitTotals(plans[0][queryIndex], plans[1][queryIndex]))
			}
		}
		if baselineRowDistribution && strings.Contains(test.name, "bound interior nodes") &&
			!strings.HasPrefix(test.name, "MATCH / four bound interior nodes") {
			// The default fixture has one 4-row source expansion and three
			// six-row interior expansions. The 612-row fanout is a stress shape
			// produced by configured extra Roots/edges, not the baseline. Stress
			// fixtures are checked against one another above rather than against
			// a single hard-coded population.
			wantExpansionRows := map[int64]int{4: 1, 6: 3}
			wantEndpointFilterRows := map[int64]int{6: 2}
			if test.name == "MATCH / three bound interior nodes" ||
				test.name == "MATCH / three bound interior nodes deterministic LIMIT" {
				// This query first binds a third interior node, then matches the
				// root and sink arms around all three anchors.
				wantExpansionRows = map[int64]int{4: 1, 6: 5}
				wantEndpointFilterRows = map[int64]int{6: 3}
			}
			for engineIndex, engine := range engines {
				if got := operatorRowCounts(plans[engineIndex][queryIndex], "Expand(All)", "Expand(Into)"); !reflect.DeepEqual(got, wantExpansionRows) {
					fail("%s expansion PROFILE rows for %s = %v, want %v", engine.name, test.name, got, wantExpansionRows)
				}
				if got := operatorRowCounts(plans[engineIndex][queryIndex], "Filter"); !reflect.DeepEqual(got, wantEndpointFilterRows) {
					fail("%s endpoint-filter PROFILE rows for %s = %v, want %v", engine.name, test.name, got, wantEndpointFilterRows)
				}
			}
		}
		if test.name == "MATCH / two bound interior nodes" {
			neoEstimate, neoOK := sourceExpansionEstimate(plans[0][queryIndex])
			gqlEstimate, gqlOK := sourceExpansionEstimate(plans[1][queryIndex])
			if !neoOK || !gqlOK || math.Abs(neoEstimate-gqlEstimate) > 1e-9 {
				fail("source-label-conditioned M expansion estimates differ: Neo4j=%v GrafQLite=%v", neoEstimate, gqlEstimate)
			}
		}
		if test.name == "MATCH / three bound interior nodes" && !hasExtraEndpointNodes &&
			extraSEdgeCopies == 0 && extraMEdgeCopies == 0 && extraREdgeCopies == 0 && skewedREdgeCopies == 0 {
			neoEstimate, neoOK := boundTargetExpansionEstimate(plans[0][queryIndex], typeR)
			gqlEstimate, gqlOK := boundTargetExpansionEstimate(plans[1][queryIndex], typeR)
			if !neoOK || !gqlOK || math.Abs(neoEstimate-gqlEstimate) > 1e-9 {
				fail("bound-source R-to-Target expansion estimates differ: Neo4j=%v GrafQLite=%v", neoEstimate, gqlEstimate)
			}
			fmt.Printf("BOUND-SOURCE R-TO-TARGET ESTIMATE PARITY: PASS (%.12g)\n", neoEstimate)
		}
	}
	diagnoseExpansionProfile(ctx, database, engines, []struct{ name, query string }{
		{name: "R fanout baseline", query: fmt.Sprintf("MATCH (b:%s)-[:%s]->(:%s) RETURN b", companion, typeR, target)},
		{name: "R single input rows via UNWIND", query: fmt.Sprintf("MATCH (b:%s) WITH b, [1] AS copies UNWIND copies AS copy MATCH (b)-[:%s]->(:%s) RETURN b, copy", companion, typeR, target)},
		{name: "R duplicate input rows", query: fmt.Sprintf("MATCH (b:%s) WITH b, [1, 2] AS copies UNWIND copies AS copy MATCH (b)-[:%s]->(:%s) RETURN b, copy", companion, typeR, target)},
		{name: "R triplicate input rows", query: fmt.Sprintf("MATCH (b:%s) WITH b, [1, 2, 3] AS copies UNWIND copies AS copy MATCH (b)-[:%s]->(:%s) RETURN b, copy", companion, typeR, target)},
		{name: "S duplicate input rows", query: fmt.Sprintf("MATCH (a:%s) WITH a, [1, 2] AS copies UNWIND copies AS copy MATCH (a)<-[:%s]-(:%s) RETURN a, copy", person, typeS, root)},
	}, interiorDumpPlan)
	if envOr("INTERIOR_DUMP_GRAPH_COUNTS", "") == "1" {
		for engineIndex, engine := range engines {
			statsSession := engine.driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: engine.database, AccessMode: neo4j.AccessModeWrite})
			statsFixtures := []string{
				fmt.Sprintf("CREATE RANGE INDEX %s FOR (n:%s) ON (n.key, n.rank)", statsNodeIndex, statsNode),
				fmt.Sprintf("CREATE RANGE INDEX %s FOR ()-[r:%s]-() ON (r.weight, r.kind)", statsRelIndex, statsRelType),
				fmt.Sprintf("CREATE (:%s {key: 'Ada', rank: 1}), (:%s {key: 'Ada', rank: 1}), (:%s {key: 'Bob', rank: 2}), (:%s {key: 'missing'})", statsNode, statsNode, statsNode, statsNode),
				fmt.Sprintf("CREATE (:%s)-[:%s {weight: 1, kind: 'reply'}]->(:%s), (:%s)-[:%s {weight: 1, kind: 'reply'}]->(:%s), (:%s)-[:%s {weight: 2}]->(:%s)", statsStart, statsRelType, statsEnd, statsStart, statsRelType, statsEnd, statsStart, statsRelType, statsEnd),
			}
			for _, statement := range statsFixtures {
				result, err := statsSession.Run(ctx, statement, nil)
				if err == nil {
					_, err = result.Consume(ctx)
				}
				check("%s create composite-index statistics fixture: %v", engine.name, err)
			}
			if engine.name == "Neo4j" {
				result, err := statsSession.Run(ctx, "CALL db.resampleOutdatedIndexes()", nil)
				if err == nil {
					_, err = result.Consume(ctx)
				}
				check("%s resample composite statistics indexes: %v", engine.name, err)
			}
			result, err := statsSession.Run(ctx, "CALL db.awaitIndexes(30000)", nil)
			if err == nil {
				_, err = result.Consume(ctx)
			}
			check("%s await composite statistics indexes: %v", engine.name, err)
			graphCountData[engineIndex] = retrieveGraphCountData(ctx, statsSession, engine.name)
			check("close %s statistics session: %v", engine.name, statsSession.Close(ctx))
		}
		for _, section := range []string{"nodes", "relationships"} {
			neoCounts := canonicalGraphCountRows(graphCountData[0], section)
			gqlCounts := canonicalGraphCountRows(graphCountData[1], section)
			if !reflect.DeepEqual(neoCounts, gqlCounts) {
				fail("GRAPH COUNTS %s differ: Neo4j=%v GrafQLite=%v", section, neoCounts, gqlCounts)
			}
		}
		pairKey, err := json.Marshal([]any{nil, statsRelType, statsStart, statsEnd})
		check("encode endpoint-label relationship count key: %v", err)
		for engineIndex, engine := range engines {
			if got := canonicalGraphCountRows(graphCountData[engineIndex], "relationships")[string(pairKey)]; got != 3 {
				fail("%s relationship count by type/start/end labels = %d, want 3", engine.name, got)
			}
		}
		neoIndexes := canonicalGraphCountIndexes(graphCountData[0])
		gqlIndexes := canonicalGraphCountIndexes(graphCountData[1])
		if !reflect.DeepEqual(neoIndexes, gqlIndexes) {
			fail("GRAPH COUNTS indexes differ: Neo4j=%v GrafQLite=%v", neoIndexes, gqlIndexes)
		}
		for _, expected := range []struct {
			entity any
			props  []any
			want   [2]int64
		}{
			{entity: []any{statsNode}, props: []any{"key", "rank"}, want: [2]int64{3, 2}},
			{entity: nil, props: []any{"weight", "kind"}, want: [2]int64{2, 1}},
		} {
			indexType := "RANGE"
			labels, relationshipTypes := expected.entity, any(nil)
			if expected.entity == nil {
				relationshipTypes = []any{statsRelType}
			}
			key, err := json.Marshal([]any{indexType, labels, relationshipTypes, expected.props})
			check("encode composite statistics index key: %v", err)
			for engineIndex, engine := range engines {
				got, ok := canonicalGraphCountIndexes(graphCountData[engineIndex])[string(key)]
				if !ok || got != expected.want {
					fail("%s composite GRAPH COUNTS index %s = %v, want %v (present=%t)", engine.name, key, got, expected.want, ok)
				}
			}
		}
		fmt.Println("GRAPH COUNTS NODE/RELATIONSHIP LABEL-PAIR AND INDEX CARDINALITY PARITY: PASS")
	}
	if envOr("INTERIOR_BOUND_SOURCE_LABEL_PROBE", "") == "1" {
		verifyBoundSourceLabelTargetScan(ctx, engines, suffix)
	}
	if len(differentialFailures) > 0 {
		panic(strings.Join(differentialFailures, "\n"))
	}
	if skippedAmbiguousFourAnchor {
		fmt.Println("INTERIOR-ANCHOR CHECK INCOMPLETE: strict four-anchor comparison skipped for non-unique LIMIT order")
	} else {
		fmt.Println("INTERIOR-ANCHOR ROW/APPLY/PROFILE-OPERATOR-AND-DBHITS CHECK: PASS")
	}
}

func verifyBoundSourceLabelTargetScan(ctx context.Context, engines []struct {
	name     string
	driver   neo4j.DriverWithContext
	database string
}, suffix string) {
	sourceLabel := "IA_BoundSource_" + suffix
	otherLabel := "IA_BoundOther_" + suffix
	targetLabel := "IA_BoundTarget_" + suffix
	relationshipType := "IA_BoundRel_" + suffix
	marker := "bound-source-label-" + suffix
	query := fmt.Sprintf(
		"MATCH (b) WHERE b.probe = $marker WITH b MATCH (b:%s)-[:%s]->(:%s) RETURN b.probe",
		sourceLabel, relationshipType, targetLabel,
	)
	var expected [][]any
	for engineIndex, engine := range engines {
		session := engine.driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: engine.database, AccessMode: neo4j.AccessModeWrite})
		fixtures := []struct {
			query  string
			params map[string]any
		}{
			{
				query:  fmt.Sprintf("CREATE (:%s {probe: $marker}), (:%s {probe: $marker}), (:%s)", sourceLabel, otherLabel, targetLabel),
				params: map[string]any{"marker": marker},
			},
			{
				query:  fmt.Sprintf("MATCH (b:%s {probe: $marker}), (t:%s) UNWIND range(1, 700) AS i CREATE (b)-[:%s]->(t)", sourceLabel, targetLabel, relationshipType),
				params: map[string]any{"marker": marker},
			},
			{
				query:  fmt.Sprintf("MATCH (b:%s {probe: $marker}), (t:%s) UNWIND range(1, 700) AS i CREATE (b)-[:%s]->(t)", otherLabel, targetLabel, relationshipType),
				params: map[string]any{"marker": marker},
			},
		}
		for _, fixture := range fixtures {
			result, err := session.Run(ctx, fixture.query, fixture.params)
			if err == nil {
				_, err = result.Consume(ctx)
			}
			check("%s create bound-source label probe fixture: %v", engine.name, err)
		}
		result, err := session.Run(ctx, "PROFILE "+query, map[string]any{"marker": marker})
		check("%s PROFILE bound-source label probe: %v", engine.name, err)
		rows := make([][]any, 0, 700)
		for result.Next(ctx) {
			rows = append(rows, result.Record().Values)
		}
		check("%s consume bound-source label probe: %v", engine.name, result.Err())
		summary, err := result.Consume(ctx)
		check("%s summarize bound-source label probe: %v", engine.name, err)
		var metrics []planMetric
		collectPlan(summary.Profile(), &metrics, 0)
		fmt.Printf("BOUND-SOURCE LABEL PROFILE %s: rows=%d plan=%v\n", engine.name, len(rows), metrics)
		if len(rows) != 700 {
			fail("%s bound-source label query returned %d rows, want 700", engine.name, len(rows))
		}
		for _, row := range rows {
			if len(row) != 1 || row[0] != marker {
				fail("%s bound-source label query returned unexpected row %v", engine.name, row)
			}
		}
		if engineIndex == 0 {
			expected = rows
		} else if !reflect.DeepEqual(rows, expected) {
			fail("bound-source label rows differ: Neo4j=%v GrafQLite=%v", expected, rows)
		}
		check("close %s bound-source label session: %v", engine.name, session.Close(ctx))
	}
	fmt.Println("BOUND-SOURCE LABEL FILTER/PROFILE PARITY: PASS")
}

func interiorProfileHitsRequired(configured string) bool {
	return strings.TrimSpace(configured) != "0"
}

func normalizeRangeSeekDetails(details string) string {
	return strings.TrimSpace(details)
}

func interiorFilterEstimates(metrics []planMetric) []float64 {
	var estimates []float64
	for _, metric := range metrics {
		if normalizedOperator(metric.operator) != "Filter" ||
			(!strings.Contains(metric.details, ":IA_Root_") && !strings.Contains(metric.details, ":IA_Target_")) {
			continue
		}
		estimate, ok := metric.estimatedRows.(float64)
		if !ok {
			return nil
		}
		estimates = append(estimates, estimate)
	}
	sort.Float64s(estimates)
	return estimates
}

func interiorExpandIntoEstimate(metrics []planMetric) float64 {
	metric := findPlanMetric(metrics, "Expand(Into)")
	if metric == nil {
		return 0
	}
	estimate, _ := metric.estimatedRows.(float64)
	return estimate
}

func interiorPlannerEstimatesMatch(neo, gql []planMetric) bool {
	neoFilters, gqlFilters := interiorFilterEstimates(neo), interiorFilterEstimates(gql)
	if len(neoFilters) != 2 || len(gqlFilters) != 2 {
		return false
	}
	for i := range neoFilters {
		if math.Abs(neoFilters[i]-gqlFilters[i]) > 1e-9 {
			return false
		}
	}
	if !containsOperator(neo, "Expand(Into)") || !containsOperator(gql, "Expand(Into)") {
		return false
	}
	return math.Abs(interiorExpandIntoEstimate(neo)-interiorExpandIntoEstimate(gql)) <= 1e-9
}

func printInteriorBranchEstimates(engine string, metrics []planMetric) {
	for _, metric := range metrics {
		operator := normalizedOperator(metric.operator)
		if operator != "Expand(Into)" && operator != "Filter" {
			continue
		}
		if operator == "Filter" && !strings.Contains(metric.details, ":IA_Root_") &&
			!strings.Contains(metric.details, ":IA_Target_") && !strings.Contains(metric.details, ":IA_Sink_") {
			continue
		}
		fmt.Printf("  %s %s details=%q estimate=%v\n", engine, operator, metric.details, metric.estimatedRows)
	}
}

func interiorEndpointBranchOrder(metrics []planMetric) []string {
	var order []string
	seen := map[string]bool{}
	for _, metric := range metrics {
		if normalizedOperator(metric.operator) != "Filter" {
			continue
		}
		for _, endpoint := range []struct{ label, name string }{
			{":IA_Root_", "Root"}, {":IA_Target_", "Target"}, {":IA_Sink_", "Sink"},
		} {
			if strings.Contains(metric.details, endpoint.label) && !seen[endpoint.name] {
				order = append(order, endpoint.name)
				seen[endpoint.name] = true
			}
		}
	}
	return order
}

func retrieveGraphCountData(ctx context.Context, session neo4j.SessionWithContext, engine string) map[string]any {
	result, err := session.Run(ctx, "CALL db.stats.retrieve('GRAPH COUNTS') YIELD data RETURN data", nil)
	check("%s retrieve graph-count statistics: %v", engine, err)
	if !result.Next(ctx) {
		check("%s return graph-count statistics: %v", engine, result.Err())
		panic(fmt.Sprintf("%s returned no graph-count statistics", engine))
	}
	data, ok := result.Record().Values[0].(map[string]any)
	if !ok {
		panic(fmt.Sprintf("%s graph-count data has unexpected type %T", engine, result.Record().Values[0]))
	}
	check("%s consume graph-count statistics: %v", engine, result.Err())
	if _, err := result.Consume(ctx); err != nil {
		check("%s finish graph-count statistics: %v", engine, err)
	}
	fmt.Printf("GRAPH COUNTS %s: %#v\n", engine, data)
	return data
}

func retrieveInteriorREdgeDegreeSummary(
	ctx context.Context,
	session neo4j.SessionWithContext,
	engine, companion, relationshipType, target string,
	wantPairs, wantMin, wantMax int64,
) {
	query := fmt.Sprintf(
		"MATCH (b:%s)-[r:%s]->(target:%s) WITH b, target, count(r) AS degree "+
			"RETURN count(*) AS pairs, min(degree) AS minDegree, max(degree) AS maxDegree",
		companion, relationshipType, target,
	)
	result, err := session.Run(ctx, query, nil)
	check("%s summarize R endpoint degrees: %v", engine, err)
	if !result.Next(ctx) {
		check("%s read R endpoint degree summary: %v", engine, result.Err())
		panic(fmt.Sprintf("%s returned no R endpoint degree summary", engine))
	}
	values := result.Record().Values
	if len(values) != 3 {
		panic(fmt.Sprintf("%s R endpoint degree summary has %d values, want 3", engine, len(values)))
	}
	pairs, pairsOK := boltInteger(values[0])
	minimum, minimumOK := boltInteger(values[1])
	maximum, maximumOK := boltInteger(values[2])
	if !pairsOK || !minimumOK || !maximumOK {
		panic(fmt.Sprintf("%s returned malformed R endpoint degree summary: %#v", engine, values))
	}
	if pairs != wantPairs || minimum != wantMin || maximum != wantMax {
		panic(fmt.Sprintf("%s R endpoint degree summary = %d/%d/%d, want %d/%d/%d",
			engine, pairs, minimum, maximum, wantPairs, wantMin, wantMax))
	}
	if _, err := result.Consume(ctx); err != nil {
		check("%s finish R endpoint degree summary: %v", engine, err)
	}
	fmt.Printf("R endpoint degree summary %s: pairs=%d min=%d max=%d\n", engine, pairs, minimum, maximum)
}

func boltInteger(value any) (int64, bool) {
	switch number := value.(type) {
	case int64:
		return number, true
	case int:
		return int64(number), true
	default:
		return 0, false
	}
}

func canonicalGraphCountRows(data map[string]any, section string) map[string]int64 {
	rows, ok := data[section].([]any)
	if !ok {
		panic(fmt.Sprintf("graph-count section %q has type %T", section, data[section]))
	}
	counts := make(map[string]int64, len(rows))
	for _, raw := range rows {
		row, ok := raw.(map[string]any)
		if !ok {
			panic(fmt.Sprintf("graph-count row in %q has type %T", section, raw))
		}
		key, err := json.Marshal([]any{row["label"], row["relationshipType"], row["startLabel"], row["endLabel"]})
		if err != nil {
			panic(fmt.Sprintf("encode graph-count key: %v", err))
		}
		count, ok := row["count"].(int64)
		if !ok {
			panic(fmt.Sprintf("graph-count row %s has non-integer count %T", key, row["count"]))
		}
		counts[string(key)] = count
	}
	return counts
}

func canonicalGraphCountIndexes(data map[string]any) map[string][2]int64 {
	rows, ok := data["indexes"].([]any)
	if !ok {
		panic(fmt.Sprintf("graph-count indexes have type %T", data["indexes"]))
	}
	indexes := make(map[string][2]int64, len(rows))
	for _, raw := range rows {
		row, ok := raw.(map[string]any)
		if !ok {
			panic(fmt.Sprintf("graph-count index row has type %T", raw))
		}
		key, err := json.Marshal([]any{row["indexType"], row["labels"], row["relationshipTypes"], row["properties"]})
		if err != nil {
			panic(fmt.Sprintf("encode graph-count index key: %v", err))
		}
		total, totalOK := row["totalSize"].(int64)
		unique, uniqueOK := row["estimatedUniqueSize"].(int64)
		if !totalOK || !uniqueOK {
			panic(fmt.Sprintf("graph-count index %s has non-integer sizes %T/%T", key, row["totalSize"], row["estimatedUniqueSize"]))
		}
		indexes[string(key)] = [2]int64{total, unique}
	}
	return indexes
}

func printPlanMetrics(engine string, metrics []planMetric) {
	for _, metric := range metrics {
		fmt.Printf("  PLAN %s depth=%d %s estimatedRows=%v rows=%d dbHits=%d details=%q\n",
			engine, metric.depth, normalizedOperator(metric.operator), metric.estimatedRows, metric.rows, metric.hits, metric.details)
	}
}

func dumpPlanOperatorArguments(engine, query string, plan neo4j.ProfiledPlan) {
	fmt.Printf("PLAN OPERATOR ARGS %s / %s: operator=%s arguments=%#v\n",
		engine, query, plan.Operator(), plan.Arguments())
	for _, child := range plan.Children() {
		dumpPlanOperatorArguments(engine, query, child)
	}
}

func diagnoseExpansionProfile(ctx context.Context, localDatabase *db.DB, engines []struct {
	name     string
	driver   neo4j.DriverWithContext
	database string
}, probes []struct{ name, query string }, dumpPlan bool) {
	for _, probe := range probes {
		fmt.Printf("EXPANSION PROFILE DIAGNOSTIC %s\n", probe.name)
		var rowCounts [2]int
		var expansionsByEngine [2][]planMetric
		for engineIndex, engine := range engines {
			session := engine.driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: engine.database, AccessMode: neo4j.AccessModeRead})
			result, err := session.Run(ctx, "PROFILE "+probe.query, nil)
			check("%s run %s: %v", engine.name, probe.name, err)
			for result.Next(ctx) {
				rowCounts[engineIndex]++
			}
			check("%s consume %s: %v", engine.name, probe.name, result.Err())
			summary, err := result.Consume(ctx)
			check("%s profile summary %s: %v", engine.name, probe.name, err)
			var plan []planMetric
			collectPlan(summary.Profile(), &plan, 0)
			if dumpPlan {
				printPlanMetrics(engine.name+" / "+probe.name, plan)
			}
			if engine.name == "GrafQLite (.gqlite)" && envOr("INTERIOR_DUMP_MEASUREMENTS", "") == "1" {
				profiled, profileErr := localDatabase.Query(interiorProfileStatement(probe.query))
				check("read local measurements for %s: %v", probe.name, profileErr)
				for operatorIndex, measurement := range profiled.OperatorMeasurements {
					for patternIndex, pattern := range measurement.MatchPatternHits {
						for relationshipIndex, expansion := range pattern.RelationshipExpansions {
							fmt.Printf("  LOCAL MEASUREMENT %s operator=%d pattern=%d relationship=%d rows=%d input=%d consumed=%d distinct=%d bound=%d pairs-prior-groups=%d matched-input=%d dbHits=%d endpoint-record=%d endpoint-label=%d\n",
								probe.name, operatorIndex, patternIndex, relationshipIndex, expansion.Rows, expansion.InputRows,
								expansion.InputRowsConsumed, expansion.DistinctInputNodes, expansion.BoundInputRows, expansion.DistinctBoundPairsWithPriorRelationshipGroups,
								expansion.MatchedInputRows, expansion.DBHits, expansion.EndpointNodeRecordHits, expansion.EndpointLabelHits)
						}
					}
				}
			}
			var expansions []string
			for _, metric := range plan {
				switch normalizedOperator(metric.operator) {
				case "Expand(All)", "Expand(Into)":
					expansionsByEngine[engineIndex] = append(expansionsByEngine[engineIndex], metric)
					expansions = append(expansions, fmt.Sprintf("%s rows=%d dbHits=%d details=%q", normalizedOperator(metric.operator), metric.rows, metric.hits, metric.details))
				}
			}
			check("%s close %s: %v", engine.name, probe.name, session.Close(ctx))
			fmt.Printf("  %s resultRows=%d Expand(All)=%v\n", engine.name, rowCounts[engineIndex], expansions)
		}
		if probe.name != "R fanout baseline" {
			if rowCounts[0] != rowCounts[1] {
				fail("PROFILE diagnostic %s result rows differ: Neo4j=%d GrafQLite=%d", probe.name, rowCounts[0], rowCounts[1])
			}
			if len(expansionsByEngine[0]) != 1 || len(expansionsByEngine[1]) != 1 {
				fail("PROFILE diagnostic %s relationship expansion counts differ: Neo4j=%d GrafQLite=%d", probe.name, len(expansionsByEngine[0]), len(expansionsByEngine[1]))
			} else {
				neo, gql := expansionsByEngine[0][0], expansionsByEngine[1][0]
				if neo.rows != gql.rows {
					fail("PROFILE diagnostic %s relationship expansion rows differ (%s vs %s): Neo4j=%d GrafQLite=%d", probe.name, normalizedOperator(neo.operator), normalizedOperator(gql.operator), neo.rows, gql.rows)
				} else if normalizedOperator(neo.operator) != normalizedOperator(gql.operator) {
					fmt.Printf("  PROFILE DBHITS COMPARISON NOT APPLICABLE %s: operator differs (%s dbHits=%d vs %s dbHits=%d); output rows match (%d)\n",
						probe.name, normalizedOperator(neo.operator), neo.hits, normalizedOperator(gql.operator), gql.hits, neo.rows)
				} else if neo.hits != gql.hits {
					fail("PROFILE diagnostic %s relationship expansion rows/dbHits differ (%s vs %s): Neo4j=%d/%d GrafQLite=%d/%d", probe.name, normalizedOperator(neo.operator), normalizedOperator(gql.operator), neo.rows, neo.hits, gql.rows, gql.hits)
				} else {
					fmt.Printf("  PROFILE ROW/DBHITS PARITY %s (%s vs %s): PASS (%d/%d)\n", probe.name, normalizedOperator(neo.operator), normalizedOperator(gql.operator), neo.rows, neo.hits)
				}
			}
		}
	}
}

func sourceExpansionEstimate(metrics []planMetric) (float64, bool) {
	for _, metric := range metrics {
		if normalizedOperator(metric.operator) != "Expand(All)" ||
			!strings.Contains(metric.details, ":IA_M_") || !strings.Contains(metric.details, "(a)") || !strings.Contains(metric.details, "(b)") {
			continue
		}
		estimate, ok := metric.estimatedRows.(float64)
		return estimate, ok
	}
	return 0, false
}

func boundTargetExpansionEstimate(metrics []planMetric, relationshipType string) (float64, bool) {
	for _, metric := range metrics {
		if normalizedOperator(metric.operator) != "Expand(All)" ||
			!strings.Contains(metric.details, relationshipType) ||
			!strings.Contains(metric.details, "(b)") || !strings.Contains(metric.details, "->(c)") {
			continue
		}
		estimate, ok := metric.estimatedRows.(float64)
		return estimate, ok
	}
	return 0, false
}

func findPlanMetric(metrics []planMetric, operator string) *planMetric {
	for index := range metrics {
		if normalizedOperator(metrics[index].operator) == operator {
			return &metrics[index]
		}
	}
	return nil
}

func findPlanMetricWithDetail(metrics []planMetric, operator, detail string) *planMetric {
	for index := range metrics {
		if normalizedOperator(metrics[index].operator) == operator && strings.Contains(metrics[index].details, detail) {
			return &metrics[index]
		}
	}
	return nil
}

func profileOperatorRowsDifference(neo, gql []planMetric) string {
	if len(neo) != len(gql) {
		return fmt.Sprintf("operator counts Neo4j=%d GrafQLite=%d", len(neo), len(gql))
	}
	for index := range neo {
		neoOperator, gqlOperator := normalizedOperator(neo[index].operator), normalizedOperator(gql[index].operator)
		if neoOperator != gqlOperator || neo[index].rows != gql[index].rows || neo[index].depth != gql[index].depth {
			return fmt.Sprintf("at %d Neo4j=(%s rows=%d depth=%d) GrafQLite=(%s rows=%d depth=%d)",
				index, neoOperator, neo[index].rows, neo[index].depth, gqlOperator, gql[index].rows, gql[index].depth)
		}
	}
	return ""
}

func profileExpandIntoDBHitDifference(neo, gql []planMetric) string {
	neoMetric := findPlanMetric(neo, "Expand(Into)")
	gqlMetric := findPlanMetric(gql, "Expand(Into)")
	if neoMetric == nil || gqlMetric == nil {
		return fmt.Sprintf("operator presence Neo4j=%t GrafQLite=%t", neoMetric != nil, gqlMetric != nil)
	}
	if neoMetric.hits != gqlMetric.hits {
		return fmt.Sprintf("Neo4j=%d GrafQLite=%d", neoMetric.hits, gqlMetric.hits)
	}
	return ""
}

func profileExpandAllTypeDBHitDifference(neo, gql []planMetric, relationshipType string) string {
	find := func(plan []planMetric) ([]int64, []int64) {
		var rows, hits []int64
		for _, metric := range plan {
			details := strings.ReplaceAll(metric.details, "`", "")
			hasType := strings.Contains(details, ":"+relationshipType+"]") || strings.Contains(details, ":"+relationshipType+"|")
			if normalizedOperator(metric.operator) == "Expand(All)" && hasType {
				rows = append(rows, metric.rows)
				hits = append(hits, metric.hits)
			}
		}
		return rows, hits
	}
	neoRows, neoHits := find(neo)
	gqlRows, gqlHits := find(gql)
	if len(neoHits) != 1 || len(gqlHits) != 1 {
		return fmt.Sprintf("operator counts Neo4j=%d GrafQLite=%d", len(neoHits), len(gqlHits))
	}
	if neoRows[0] != gqlRows[0] || neoHits[0] != gqlHits[0] {
		return fmt.Sprintf("Neo4j rows/dbHits=%d/%d GrafQLite=%d/%d", neoRows[0], neoHits[0], gqlRows[0], gqlHits[0])
	}
	return ""
}

func profileAnonymousFilterLabelDifference(neo, gql []planMetric) string {
	labels := func(plan []planMetric) []string {
		var result []string
		for _, operator := range plan {
			if normalizedOperator(operator.operator) != "Filter" || !strings.HasPrefix(operator.details, "anon") {
				continue
			}
			if _, label, ok := strings.Cut(operator.details, ":"); ok {
				result = append(result, label)
			}
		}
		return result
	}
	neoLabels, gqlLabels := labels(neo), labels(gql)
	if !reflect.DeepEqual(neoLabels, gqlLabels) {
		return fmt.Sprintf("Neo4j=%v GrafQLite=%v", neoLabels, gqlLabels)
	}
	return ""
}

func profileIntoRelationshipDetailsDifference(neo, gql []planMetric) string {
	intoDetails := func(plan []planMetric) []string {
		var result []string
		for _, operator := range plan {
			if normalizedOperator(operator.operator) == "Expand(Into)" {
				result = append(result, normalizeAnonymousRelationshipDetail(operator.details))
			}
		}
		return result
	}
	neoDetails, gqlDetails := intoDetails(neo), intoDetails(gql)
	if !reflect.DeepEqual(neoDetails, gqlDetails) {
		return fmt.Sprintf("Neo4j=%v GrafQLite=%v", neoDetails, gqlDetails)
	}
	return ""
}

func normalizeAnonymousRelationshipDetail(details string) string {
	open := strings.Index(details, "-[")
	if open < 0 {
		return details
	}
	closeOffset := strings.IndexByte(details[open+2:], ']')
	if closeOffset < 0 {
		return details
	}
	close := open + 2 + closeOffset
	relationship := details[open+2 : close]
	if !strings.HasPrefix(relationship, "anon_") {
		return details
	}
	colon := strings.IndexByte(relationship, ':')
	if colon < 0 {
		return details
	}
	return details[:open+2] + relationship[colon:] + details[close:]
}

func profileDBHitDifferences(neo, gql []planMetric) []string {
	if len(neo) != len(gql) {
		return []string{fmt.Sprintf("operator counts Neo4j=%d GrafQLite=%d", len(neo), len(gql))}
	}
	var differences []string
	for index := range neo {
		if neo[index].hits != gql[index].hits {
			differences = append(differences, fmt.Sprintf("%s Neo4j=%d pipeline=%q GrafQLite=%d pipeline=%q details=%q/%q",
				normalizedOperator(neo[index].operator), neo[index].hits, neo[index].pipeline, gql[index].hits, gql[index].pipeline,
				neo[index].details, gql[index].details))
		}
	}
	return differences
}

// profilePipelineDBHitTotals groups Neo4j's fused operators by reported
// PipelineInfo and sums the GrafQLite dbHits at the same plan positions. The
// local sum is comparable only when both trees have the same operator shape;
// GrafQLite does not currently expose equivalent pipeline metadata.
func profilePipelineDBHitTotals(neo, gql []planMetric) []string {
	if len(neo) != len(gql) {
		return []string{fmt.Sprintf("unavailable: operator counts Neo4j=%d GrafQLite=%d", len(neo), len(gql))}
	}
	for index := range neo {
		if normalizedOperator(neo[index].operator) != normalizedOperator(gql[index].operator) {
			return []string{fmt.Sprintf("unavailable: operator shape differs at plan position %d (%s/%s)",
				index, normalizedOperator(neo[index].operator), normalizedOperator(gql[index].operator))}
		}
	}
	type totals struct {
		neo int64
		gql int64
	}
	byPipeline := make(map[string]totals)
	var pipelineOrder []string
	for index, metric := range neo {
		pipeline := strings.TrimSpace(metric.pipeline)
		if pipeline == "" {
			continue
		}
		if _, exists := byPipeline[pipeline]; !exists {
			pipelineOrder = append(pipelineOrder, pipeline)
		}
		pipelineTotals := byPipeline[pipeline]
		pipelineTotals.neo += metric.hits
		pipelineTotals.gql += gql[index].hits
		byPipeline[pipeline] = pipelineTotals
	}
	if len(pipelineOrder) == 0 {
		return []string{"unavailable: Neo4j plan has no pipeline metadata"}
	}
	output := make([]string, 0, len(pipelineOrder))
	for _, pipeline := range pipelineOrder {
		pipelineTotals := byPipeline[pipeline]
		output = append(output, fmt.Sprintf("%s Neo4j=%d GrafQLite-at-same-positions=%d",
			pipeline, pipelineTotals.neo, pipelineTotals.gql))
	}
	return output
}

func collectPlan(plan neo4j.ProfiledPlan, output *[]planMetric, depth int) {
	if plan == nil {
		return
	}
	arguments := plan.Arguments()
	*output = append(*output, planMetric{
		operator: plan.Operator(), details: fmt.Sprint(arguments["Details"]), pipeline: profilePipelineArgument(arguments),
		estimatedRows: arguments["EstimatedRows"], rows: plan.Records(), hits: plan.DbHits(), depth: depth,
	})
	for _, child := range plan.Children() {
		collectPlan(child, output, depth+1)
	}
}

func expansionProfileSummary(metrics []planMetric) string {
	var expansions []string
	for _, metric := range metrics {
		if metric.operator != "Expand(All)" && metric.operator != "Expand(Into)" &&
			metric.operator != "Expand(All)@neo4j" && metric.operator != "Expand(Into)@neo4j" {
			continue
		}
		expansions = append(expansions, fmt.Sprintf("%s %s=%d/%d", metric.operator, metric.details, metric.rows, metric.hits))
	}
	if len(expansions) == 0 {
		return "no expansion operators"
	}
	return strings.Join(expansions, "; ")
}

func profilePipelineArgument(arguments map[string]any) string {
	for _, key := range []string{"PipelineInfo", "Pipeline"} {
		if pipeline, ok := arguments[key].(string); ok && strings.TrimSpace(pipeline) != "" {
			return pipeline
		}
	}
	return ""
}

func containsSort(plan []planMetric) bool {
	for _, metric := range plan {
		if strings.Contains(strings.ToLower(metric.operator), "sort") {
			return true
		}
	}
	return false
}

func normalizedOperator(operator string) string {
	if separator := strings.IndexByte(operator, '@'); separator >= 0 {
		return operator[:separator]
	}
	return operator
}

func containsOperator(plan []planMetric, operator string) bool {
	for _, metric := range plan {
		if normalizedOperator(metric.operator) == operator {
			return true
		}
	}
	return false
}

func containsProjectionDetails(plan []planMetric, details string) bool {
	for _, metric := range plan {
		if normalizedOperator(metric.operator) == "Projection" && metric.details == details {
			return true
		}
	}
	return false
}

func operatorRowCounts(plan []planMetric, operators ...string) map[int64]int {
	rows := make(map[int64]int)
	for _, metric := range plan {
		name := normalizedOperator(metric.operator)
		for _, operator := range operators {
			if name == operator {
				rows[metric.rows]++
				break
			}
		}
	}
	return rows
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func interiorProfileStatement(query string) string {
	if runtime := strings.TrimSpace(envOr("INTERIOR_RUNTIME", "")); runtime != "" {
		return "PROFILE CYPHER runtime=" + runtime + " " + query
	}
	return "PROFILE " + query
}

func dropNeo4jDatabase(ctx context.Context, driver neo4j.DriverWithContext, database string) error {
	system := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "system", AccessMode: neo4j.AccessModeWrite})
	defer system.Close(ctx)
	quoted := strings.ReplaceAll(database, "`", "``")
	result, err := system.Run(ctx, "DROP DATABASE `"+quoted+"` WAIT", nil)
	if err != nil {
		return err
	}
	_, err = result.Consume(ctx)
	return err
}

func check(format string, args ...any) {
	if err := args[len(args)-1]; err != nil {
		panic(fmt.Sprintf(format, args...))
	}
}

func fail(format string, args ...any) {
	differentialFailures = append(differentialFailures, fmt.Sprintf(format, args...))
}
