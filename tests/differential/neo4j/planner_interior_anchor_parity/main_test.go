package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestProfilePipelineArgument(t *testing.T) {
	for _, test := range []struct {
		name      string
		arguments map[string]any
		want      string
	}{
		{name: "runtime pipeline info", arguments: map[string]any{"PipelineInfo": "Fused in Pipeline 3"}, want: "Fused in Pipeline 3"},
		{name: "pipeline fallback", arguments: map[string]any{"Pipeline": "Pipeline 2"}, want: "Pipeline 2"},
		{name: "empty info falls back", arguments: map[string]any{"PipelineInfo": " ", "Pipeline": "Pipeline 1"}, want: "Pipeline 1"},
		{name: "no pipeline metadata", arguments: map[string]any{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := profilePipelineArgument(test.arguments); got != test.want {
				t.Fatalf("profilePipelineArgument() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestExpansionProfileSummaryIncludesOperatorRowsAndHits(t *testing.T) {
	got := expansionProfileSummary([]planMetric{
		{operator: "Expand(All)@neo4j", details: "(a)-[:M]->(b)", rows: 2, hits: 6},
		{operator: "Expand(Into)", details: "(a)-[:M]->(b)", rows: 4, hits: 10},
	})
	want := "Expand(All)@neo4j (a)-[:M]->(b)=2/6; Expand(Into) (a)-[:M]->(b)=4/10"
	if got != want {
		t.Fatalf("expansionProfileSummary() = %q, want %q", got, want)
	}
}

func TestProfileDBHitDifferencesIncludePipelineContext(t *testing.T) {
	differences := profileDBHitDifferences(
		[]planMetric{{operator: "Filter@neo4j", details: "n:Person", pipeline: "Fused in Pipeline 1", hits: 12}},
		[]planMetric{{operator: "Filter", details: "n:Person", hits: 6}},
	)
	if len(differences) != 1 || !strings.Contains(differences[0], `pipeline="Fused in Pipeline 1"`) {
		t.Fatalf("PROFILE mismatch omitted pipeline metadata: %v", differences)
	}
}

func TestProfilePipelineDBHitTotalsUseNeo4jPipelineGroups(t *testing.T) {
	neo := []planMetric{
		{operator: "Projection@neo4j", pipeline: "Fused in Pipeline 0", hits: 0},
		{operator: "Expand(All)@neo4j", pipeline: "Fused in Pipeline 0", hits: 100},
		{operator: "PartialTop@neo4j", pipeline: "In Pipeline 1", hits: 0},
	}
	gql := []planMetric{
		{operator: "Projection", hits: 0},
		{operator: "Expand(All)", hits: 93},
		{operator: "PartialTop", hits: 0},
	}
	want := []string{
		"Fused in Pipeline 0 Neo4j=100 GrafQLite-at-same-positions=93",
		"In Pipeline 1 Neo4j=0 GrafQLite-at-same-positions=0",
	}
	if got := profilePipelineDBHitTotals(neo, gql); !reflect.DeepEqual(got, want) {
		t.Fatalf("profilePipelineDBHitTotals() = %v, want %v", got, want)
	}
}

func TestProfilePipelineDBHitTotalsRejectDifferentPlanShapes(t *testing.T) {
	got := profilePipelineDBHitTotals(
		[]planMetric{{operator: "Expand(All)@neo4j", pipeline: "Fused in Pipeline 0"}},
		[]planMetric{{operator: "NodeByLabelScan"}},
	)
	if len(got) != 1 || !strings.Contains(got[0], "unavailable: operator shape differs") {
		t.Fatalf("profilePipelineDBHitTotals() = %v, want an unavailable-shape diagnostic", got)
	}
}

func TestInteriorProfileHitParityIsRequiredByDefault(t *testing.T) {
	for _, test := range []struct {
		configured string
		want       bool
	}{
		{configured: "", want: true},
		{configured: "1", want: true},
		{configured: "0", want: false},
		{configured: "false", want: true},
	} {
		if got := interiorProfileHitsRequired(test.configured); got != test.want {
			t.Errorf("interiorProfileHitsRequired(%q) = %t, want %t", test.configured, got, test.want)
		}
	}
}

func TestPlannerFixtureCleanupIncludesEveryNamedPopulation(t *testing.T) {
	labels := plannerFixtureLabels{
		person: "Person", root: "Root", companion: "Companion", target: "Target", sink: "Sink",
		few: "RangeFew", many: "RangeMany", repeated: "RangeRepeated",
		partialTopUnique: "PartialTopUnique", tail: "Tail", qppPerson: "QPPPerson",
		qppSparsePerson: "QPPSparsePerson", background: "Background",
		statsNode: "StatsNode", statsStart: "StatsStart", statsEnd: "StatsEnd",
	}
	want := []string{
		"Person", "Root", "Companion", "Target", "Sink", "RangeFew", "RangeMany", "RangeRepeated",
		"PartialTopUnique", "Tail", "QPPPerson", "QPPSparsePerson", "Background", "StatsNode", "StatsStart", "StatsEnd",
		"RangePop5", "RangePop8",
	}
	if got := labels.cleanupLabels([]string{"RangePop5", "RangePop8"}); !reflect.DeepEqual(got, want) {
		t.Fatalf("planner fixture cleanup labels = %v, want %v", got, want)
	}
}

func TestInteriorEndpointBranchOrder(t *testing.T) {
	tests := []struct {
		name    string
		metrics []planMetric
		want    []string
	}{
		{
			name: "preserves cost-planner endpoint order",
			metrics: []planMetric{
				{operator: "Expand(Into)", details: "(a)-[:M]->(b)"},
				{operator: "Filter@neo4j", details: "anon_5:IA_Target_abcdef123456"},
				{operator: "Filter", details: "anon_1:IA_Root_abcdef123456"},
				{operator: "Filter", details: "a:Person"},
				{operator: "Filter", details: "anon_6:IA_Target_abcdef123456"},
			},
			want: []string{"Target", "Root"},
		},
		{
			name:    "returns empty order without endpoint filters",
			metrics: []planMetric{{operator: "Filter", details: "n:Person"}},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := interiorEndpointBranchOrder(test.metrics)
			if len(got) != len(test.want) {
				t.Fatalf("interiorEndpointBranchOrder() = %v, want %v", got, test.want)
			}
			for index := range test.want {
				if got[index] != test.want[index] {
					t.Fatalf("interiorEndpointBranchOrder() = %v, want %v", got, test.want)
				}
			}
		})
	}
}

func TestProfileAnonymousFilterLabelDifference(t *testing.T) {
	tests := []struct {
		name string
		neo  []planMetric
		gql  []planMetric
		want string
	}{
		{
			name: "normalizes generated variable names while preserving arm order",
			neo: []planMetric{
				{operator: "Filter@neo4j", details: "anon_1:Root"},
				{operator: "Filter@neo4j", details: "anon_5:Target"},
			},
			gql: []planMetric{
				{operator: "Filter", details: "anon:Root"},
				{operator: "Filter", details: "anon:Target"},
			},
		},
		{
			name: "reports endpoint arm order differences",
			neo:  []planMetric{{operator: "Filter@neo4j", details: "anon_1:Root"}, {operator: "Filter@neo4j", details: "anon_2:Target"}},
			gql:  []planMetric{{operator: "Filter", details: "anon:Target"}, {operator: "Filter", details: "anon:Root"}},
			want: "Neo4j=[Root Target] GrafQLite=[Target Root]",
		},
		{
			name: "ignores non-anonymous filters and non-filter operators",
			neo:  []planMetric{{operator: "Filter@neo4j", details: "n:Person"}, {operator: "Expand(All)@neo4j", details: "anon_1:Root"}},
			gql:  []planMetric{{operator: "Filter", details: "x:Person"}},
		},
		{
			name: "anonymous detail without label delimiter is ignored",
			neo:  []planMetric{{operator: "Filter@neo4j", details: "anonymous"}},
			gql:  []planMetric{{operator: "Filter", details: "anonymous"}},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := profileAnonymousFilterLabelDifference(test.neo, test.gql); got != test.want {
				t.Fatalf("profileAnonymousFilterLabelDifference() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestProfileIntoRelationshipDetailsDifference(t *testing.T) {
	if got := profileIntoRelationshipDetailsDifference(
		[]planMetric{{operator: "Expand(Into)@neo4j", details: "(a)-[anon_3:M]->(b)"}},
		[]planMetric{{operator: "Expand(Into)", details: "(a)-[:M]->(b)"}},
	); got != "" {
		t.Fatalf("anonymous relationship-name normalization produced difference %q", got)
	}
	if got := profileIntoRelationshipDetailsDifference(
		[]planMetric{{operator: "Expand(Into)@neo4j", details: "(a)-[anon_3:M]->(b)"}},
		[]planMetric{{operator: "Expand(Into)", details: "(b)<-[:M]-(a)"}},
	); got == "" {
		t.Fatal("opposite Expand(Into) pattern direction was not detected")
	}
	if got := normalizeAnonymousRelationshipDetail("not-a-relationship"); got != "not-a-relationship" {
		t.Fatalf("malformed relationship detail normalization = %q", got)
	}
	if got := normalizeAnonymousRelationshipDetail("(a)-[anon_2]->(b)"); got != "(a)-[anon_2]->(b)" {
		t.Fatalf("anonymous relationship without type normalization = %q", got)
	}
	if got := normalizeAnonymousRelationshipDetail("(a)-[anon_2:M-(b)"); got != "(a)-[anon_2:M-(b)" {
		t.Fatalf("malformed relationship without closing bracket normalization = %q", got)
	}
}

func TestProfileExpandAllTypeDBHitDifference(t *testing.T) {
	tests := []struct {
		name string
		neo  []planMetric
		gql  []planMetric
		want string
	}{
		{
			name: "matches the requested relationship type independent of operator order",
			neo: []planMetric{
				{operator: "Expand(All)@neo4j", details: "(a)-[:IA_S_abcdef123456]->(n)", rows: 3, hits: 3},
				{operator: "Expand(All)@neo4j", details: "(b)-[:IA_R_abcdef123456]->(n)", rows: 6, hits: 10},
			},
			gql: []planMetric{
				{operator: "Expand(All)", details: "(a)-[:IA_S_abcdef123456]->(n)", rows: 3, hits: 3},
				{operator: "Expand(All)", details: "(b)-[:IA_R_abcdef123456]->(n)", rows: 6, hits: 10},
			},
		},
		{
			name: "normalizes quoted relationship type and reports counter delta",
			neo:  []planMetric{{operator: "Expand(All)@neo4j", details: "(b)-[:`IA_R_abcdef123456`]->(n)", rows: 6, hits: 10}},
			gql:  []planMetric{{operator: "Expand(All)", details: "(b)-[:IA_R_abcdef123456]->(n)", rows: 6, hits: 9}},
			want: "Neo4j rows/dbHits=6/10 GrafQLite=6/9",
		},
		{
			name: "requires exactly one matching expansion per plan",
			neo: []planMetric{
				{operator: "Expand(All)@neo4j", details: "(b)-[:IA_R_abcdef123456]->(n)"},
				{operator: "Expand(All)@neo4j", details: "(c)-[:IA_R_abcdef123456]->(n)"},
			},
			gql:  []planMetric{{operator: "Expand(All)", details: "(b)-[:IA_R_abcdef123456]->(n)"}},
			want: "operator counts Neo4j=2 GrafQLite=1",
		},
		{
			name: "does not match a type that is only a prefix",
			neo:  []planMetric{{operator: "Expand(All)@neo4j", details: "(b)-[:IA_R_extra]->(n)"}},
			gql:  []planMetric{{operator: "Expand(All)", details: "(b)-[:IA_R_extra]->(n)"}},
			want: "operator counts Neo4j=0 GrafQLite=0",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := profileExpandAllTypeDBHitDifference(test.neo, test.gql, "IA_R_abcdef123456"); got != test.want {
				t.Fatalf("profileExpandAllTypeDBHitDifference() = %q, want %q", got, test.want)
			}
		})
	}
}
