package cypher

import (
	"math"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestFulltextAnalyzerCapabilityAndTokenMatching(t *testing.T) {
	for _, analyzer := range []string{"", "standard", "english", "german", "french", "italian", "spanish", "keyword", "whitespace", "unicode_whitespace"} {
		if !IsKnownFulltextAnalyzer(analyzer) {
			t.Fatalf("catalogued analyzer %q was rejected", analyzer)
		}
	}
	if IsKnownFulltextAnalyzer("not-a-real-analyzer") {
		t.Fatal("unknown analyzer was accepted")
	}
	for _, analyzer := range []string{"", "standard", "english", "german", "french", "italian", "spanish"} {
		if !fulltextUsesTokenMatching(analyzer) {
			t.Fatalf("token analyzer %q was not recognized", analyzer)
		}
	}
	for _, analyzer := range []string{"keyword", "whitespace", "unicode_whitespace", "not-a-real-analyzer"} {
		if fulltextUsesTokenMatching(analyzer) {
			t.Fatalf("non-token analyzer %q was incorrectly classified", analyzer)
		}
	}
}

func TestLocalizedLightStemmingBranches(t *testing.T) {
	cases := []struct {
		name string
		stem func(string) string
		in   string
		want string
	}{
		{"german ern", germanLightStem, "kindern", "kind"},
		{"german suffix", germanLightStem, "gutes", "gut"},
		{"german s", germanLightStem, "tags", "tag"},
		{"german final e", germanLightStem, "katze", "katz"},
		{"german est", germanLightStem, "kleinest", "klein"},
		{"german st", germanLightStem, "kunst", "kun"},
		{"german invalid s ending", germanLightStem, "haus", "haus"},
		{"french x", frenchLightStem, "chevaux", "cheval"},
		{"french short x", frenchLightStem, "prix", "pri"},
		{"french plural s", frenchLightStem, "amis", "ami"},
		{"french ement", frenchLightStem, "nationalement", "national"},
		{"french issant", frenchLightStem, "finissant", "fini"},
		{"french ation", frenchLightStem, "organisation", "organis"},
		{"french ition", frenchLightStem, "répétition", "répét"},
		{"french double", frenchLightStem, "fille", "fill"},
		{"italian ie", italianLightStem, "veloci", "veloc"},
		{"italian ai", italianLightStem, "parlai", "parla"},
		{"italian short", italianLightStem, "cane", "cane"},
		{"italian ie ending", italianLightStem, "figlie", "figl"},
		{"italian ordinary i", italianLightStem, "chiavi", "chiav"},
		{"italian ordinary a", italianLightStem, "ragazza", "ragazz"},
		{"italian ordinary o", italianLightStem, "buonissimo", "buonissim"},
		{"italian default", italianLightStem, "computer", "computer"},
		{"spanish eses", spanishLightStem, "meses", "mes"},
		{"spanish ces", spanishLightStem, "luces", "luz"},
		{"spanish vowel", spanishLightStem, "perros", "perr"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.stem(tc.in); got != tc.want {
				t.Fatalf("%s(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
			}
		})
	}
}

func TestFrenchLightNormalizationBranches(t *testing.T) {
	cases := map[string]string{
		"folie":   "fol",
		"hiver":   "hive",
		"route":   "rout",
		"matinee": "matin",
		"appell":  "appel",
	}
	for in, want := range cases {
		if got := frenchLightNorm(in); got != want {
			t.Fatalf("frenchLightNorm(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEnglishStemBranches(t *testing.T) {
	cases := map[string]string{
		"cat":     "cat",
		"stories": "story",
		"running": "run",
		"walking": "walk",
		"stopped": "stop",
		"walked":  "walk",
		"boxes":   "box",
		"dogs":    "dog",
		"play":    "play",
	}
	for in, want := range cases {
		if got := englishStem(in); got != want {
			t.Fatalf("englishStem(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFulltextMatchedTermsAnalyzerModes(t *testing.T) {
	if got := fulltextMatchedTerms("Graph Search", " graph search ", []string{"graph search"}, "keyword"); got != 1 {
		t.Fatalf("keyword exact match = %d, want 1", got)
	}
	if got := fulltextMatchedTerms("Graph Search", "other", []string{"other"}, "keyword"); got != 0 {
		t.Fatalf("keyword mismatch = %d, want 0", got)
	}
	if got := fulltextMatchedTerms("Graph Search", "graph", []string{"graph"}, "whitespace"); got != 1 {
		t.Fatalf("whitespace match = %d, want 1", got)
	}
	if got := fulltextMatchedTerms("running", "run", []string{"run"}, "english"); got != 1 {
		t.Fatalf("stemmed match = %d, want 1", got)
	}
	if got := fulltextMatchedTerms("Graphology", "graph", []string{"graph"}, "standard"); got != 0 {
		t.Fatalf("token-boundary mismatch = %d, want 0", got)
	}
	if got := fulltextMatchedTerms("Graphology", "graph", []string{"graph"}, "unknown"); got != 1 {
		t.Fatalf("fallback substring match = %d, want 1", got)
	}
}

func TestFulltextQueryNodesProcedure(t *testing.T) {
	ResetProcedures()
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.PutFulltext(graph.FulltextIndex{Name: "docs", Labels: []string{"Doc"}, Properties: []string{"title", "body"}})
	g.SetIndexCatalog(catalog)
	create, err := Parse(`CREATE (:Doc {title: "Graph databases", body: "fast graph search"}), (:Doc {title: "Other", body: "unrelated"})`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, create, nil); err != nil {
		t.Fatal(err)
	}
	query, err := Parse(`CALL db.index.fulltext.queryNodes("docs", "GRAPH search") YIELD node, score RETURN node.title AS title, score ORDER BY score DESC`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ExecParams(g, query, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 1 || res.Rows[0][0] != "Graph databases" {
		t.Fatalf("unexpected fulltext results: %+v", res.Rows)
	}
	if score, ok := res.Rows[0][1].(float64); !ok || score <= 0 {
		t.Fatalf("fulltext score should be a positive Lucene-compatible value: %#v", res.Rows[0][1])
	}
	limited, err := Parse(`CALL db.index.fulltext.queryNodes("docs", "GRAPH", {limit: 0}) YIELD node RETURN node.title AS title`)
	if err != nil {
		t.Fatal(err)
	}
	limitedRes, err := ExecParams(g, limited, nil)
	if err != nil || limitedRes.RowCount() != 0 {
		t.Fatalf("fulltext limit option mismatch: rows=%+v err=%v", limitedRes.Rows, err)
	}
}

func TestFulltextBM25RankingUsesTermFrequencyAndDocumentLength(t *testing.T) {
	corpus := []string{"graph graph search", "graph search", "unrelated text"}
	terms := []string{"graph", "search"}
	scores := []float64{
		fulltextBM25Score(corpus[0], terms, "standard", corpus),
		fulltextBM25Score(corpus[1], terms, "standard", corpus),
	}
	if scores[0] <= scores[1] || scores[1] <= 0 || scores[0] > 1 {
		t.Fatalf("unexpected normalized BM25 scores: %v", scores)
	}
}

func TestFulltextBM25MatchesLuceneDefaultScoreScale(t *testing.T) {
	corpus := []string{"cat cat cat", "cat cat dog", "cat dog dog dog", "dog bird", "cat"}
	terms := []string{"cat"}
	want := []float64{0.198929101228714, 0.1723441183567047, 0.10715951025485992, 0.1747601330280304}
	for i, text := range []string{"cat cat cat", "cat cat dog", "cat dog dog dog", "cat"} {
		if got := fulltextBM25Score(text, terms, "standard", corpus); math.Abs(got-want[i]) > 1e-7 {
			t.Fatalf("Lucene BM25 score for %q = %.9f, want %.9f", text, got, want[i])
		}
	}
}

func TestFulltextBM25ExcludesStopwordOnlyDocumentsFromFieldStats(t *testing.T) {
	withStopwordOnly := fulltextBM25Score("haus", []string{"haus"}, "german", []string{"haus", "häuser", "allem"})
	withoutStopwordOnly := fulltextBM25Score("haus", []string{"haus"}, "german", []string{"haus", "häuser"})
	if math.Abs(withStopwordOnly-withoutStopwordOnly) > 1e-7 {
		t.Fatalf("stopword-only document changed BM25 field statistics: with=%v without=%v", withStopwordOnly, withoutStopwordOnly)
	}
}

func TestLuceneFieldLengthNormQuantizationBoundaries(t *testing.T) {
	for _, length := range []int{-1, 0, 15, 16, 24, 100, 1 << 20} {
		norm := luceneBM25NormLength(length)
		if norm < 0 {
			t.Fatalf("negative quantized field length for %d: %d", length, norm)
		}
	}
	for _, value := range []int{0, 15, 16, 24, 128, 255} {
		encoded := luceneLongToInt4(value)
		decoded := luceneInt4ToLong(encoded)
		if encoded < 0 || decoded < 0 {
			t.Fatalf("invalid Lucene int4 conversion for %d: encoded=%d decoded=%d", value, encoded, decoded)
		}
	}
}

func TestFulltextKeywordAnalyzer(t *testing.T) {
	ResetProcedures()
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.PutFulltext(graph.FulltextIndex{Name: "keywords", Labels: []string{"Doc"}, Properties: []string{"title"}, Analyzer: "keyword"})
	g.SetIndexCatalog(catalog)
	create, err := Parse(`CREATE (:Doc {title: "Graph Search"}), (:Doc {title: "Graph"})`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, create, nil); err != nil {
		t.Fatal(err)
	}
	query, err := Parse(`CALL db.index.fulltext.queryNodes("keywords", "Graph Search") YIELD node RETURN node.title AS title`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ExecParams(g, query, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 1 || res.Rows[0][0] != "Graph Search" {
		t.Fatalf("unexpected keyword results: %+v", res.Rows)
	}
}

func TestFulltextWhitespaceAnalyzer(t *testing.T) {
	ResetProcedures()
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.PutFulltext(graph.FulltextIndex{Name: "whitespace", Labels: []string{"Doc"}, Properties: []string{"title"}, Analyzer: "whitespace"})
	g.SetIndexCatalog(catalog)
	create, err := Parse(`CREATE (:Doc {title: "Graph Search"}), (:Doc {title: "Graphology Search"})`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, create, nil); err != nil {
		t.Fatal(err)
	}
	query, err := Parse(`CALL db.index.fulltext.queryNodes("whitespace", "Graph") YIELD node RETURN node.title AS title`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ExecParams(g, query, nil)
	if err != nil || res.RowCount() != 1 || res.Rows[0][0] != "Graph Search" {
		t.Fatalf("unexpected whitespace results: %+v err=%v", res.Rows, err)
	}
}

func TestFulltextUnicodeWhitespaceAnalyzerPreservesPunctuationBoundaries(t *testing.T) {
	ResetProcedures()
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.PutFulltext(graph.FulltextIndex{Name: "unicode_whitespace", Labels: []string{"Doc"}, Properties: []string{"title"}, Analyzer: "unicode_whitespace"})
	g.SetIndexCatalog(catalog)
	create, err := Parse(`CREATE (:Doc {title: "Graph-Search"}), (:Doc {title: "Graph Search"})`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, create, nil); err != nil {
		t.Fatal(err)
	}
	query, err := Parse(`CALL db.index.fulltext.queryNodes("unicode_whitespace", "Graph") YIELD node RETURN node.title AS title`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ExecParams(g, query, nil)
	if err != nil || res.RowCount() != 1 || res.Rows[0][0] != "Graph Search" {
		t.Fatalf("unicode whitespace analyzer mismatch: rows=%+v err=%v", res.Rows, err)
	}
}

func TestFulltextEnglishAnalyzerFiltersStopWords(t *testing.T) {
	ResetProcedures()
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.PutFulltext(graph.FulltextIndex{Name: "english", Labels: []string{"Doc"}, Properties: []string{"title"}, Analyzer: "english"})
	g.SetIndexCatalog(catalog)
	create, err := Parse(`CREATE (:Doc {title: "the graph"}), (:Doc {title: "the"})`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, create, nil); err != nil {
		t.Fatal(err)
	}
	query, err := Parse(`CALL db.index.fulltext.queryNodes("english", "the graph") YIELD node RETURN node.title AS title`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ExecParams(g, query, nil)
	if err != nil || res.RowCount() != 1 || res.Rows[0][0] != "the graph" {
		t.Fatalf("english analyzer mismatch: rows=%+v err=%v", res.Rows, err)
	}
	catalogQuery, err := Parse(`CALL db.index.fulltext.listAvailableAnalyzers() YIELD analyzer, stopwords RETURN analyzer, stopwords`)
	if err != nil {
		t.Fatal(err)
	}
	catalogResult, err := ExecParams(g, catalogQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	var englishStopwords []any
	for _, row := range catalogResult.Rows {
		if row[0] == "english" {
			englishStopwords, _ = row[1].([]any)
		}
	}
	if len(englishStopwords) == 0 || !containsAny(englishStopwords, "the") || !containsAny(englishStopwords, "with") {
		t.Fatalf("english analyzer stopword catalog mismatch: %v", englishStopwords)
	}
}

func TestFulltextEnglishAnalyzerStemsInflections(t *testing.T) {
	ResetProcedures()
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.PutFulltext(graph.FulltextIndex{Name: "english_stem", Labels: []string{"Doc"}, Properties: []string{"title"}, Analyzer: "english"})
	g.SetIndexCatalog(catalog)
	create, err := Parse(`CREATE (:Doc {title: "running"}), (:Doc {title: "run"})`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, create, nil); err != nil {
		t.Fatal(err)
	}
	query, err := Parse(`CALL db.index.fulltext.queryNodes("english_stem", "run") YIELD node RETURN node.title AS title ORDER BY title`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ExecParams(g, query, nil)
	if err != nil || res.RowCount() != 2 || res.Rows[0][0] != "run" || res.Rows[1][0] != "running" {
		t.Fatalf("english stemming mismatch: rows=%+v err=%v", res.Rows, err)
	}
}

func TestFulltextLocalizedAnalyzersFilterStopWords(t *testing.T) {
	for _, tc := range []struct {
		analyzer string
		stopword string
	}{
		{"german", "der"},
		{"french", "le"},
		{"italian", "il"},
		{"spanish", "el"},
	} {
		t.Run(tc.analyzer, func(t *testing.T) {
			ResetProcedures()
			g := graph.New()
			catalog := graph.NewIndexCatalog()
			catalog.PutFulltext(graph.FulltextIndex{Name: tc.analyzer, Labels: []string{"Doc"}, Properties: []string{"title"}, Analyzer: tc.analyzer})
			g.SetIndexCatalog(catalog)
			create, err := Parse(`CREATE (:Doc {title: "` + tc.stopword + ` graph"}), (:Doc {title: "` + tc.stopword + `"})`)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ExecParams(g, create, nil); err != nil {
				t.Fatal(err)
			}
			query, err := Parse(`CALL db.index.fulltext.queryNodes("` + tc.analyzer + `", "` + tc.stopword + ` graph") YIELD node RETURN node.title AS title`)
			if err != nil {
				t.Fatal(err)
			}
			res, err := ExecParams(g, query, nil)
			if err != nil || res.RowCount() != 1 || res.Rows[0][0] != tc.stopword+" graph" {
				t.Fatalf("%s analyzer stopword mismatch: rows=%+v err=%v", tc.analyzer, res.Rows, err)
			}
			tokenQuery, err := Parse(`CALL db.index.fulltext.queryNodes("` + tc.analyzer + `", "graph") YIELD node RETURN node.title AS title`)
			if err != nil {
				t.Fatal(err)
			}
			tokenRes, err := ExecParams(g, tokenQuery, nil)
			if err != nil || tokenRes.RowCount() != 1 || tokenRes.Rows[0][0] != tc.stopword+" graph" {
				t.Fatalf("%s analyzer token-boundary mismatch: rows=%+v err=%v", tc.analyzer, tokenRes.Rows, err)
			}
		})
	}
}

func TestFulltextLocalizedAnalyzersStemLightInflections(t *testing.T) {
	for _, tc := range []struct {
		analyzer string
		query    string
		texts    string
		want     []string
	}{
		{"german", "haus", `CREATE (:Doc {title: "haus"}), (:Doc {title: "häuser"})`, []string{"haus", "häuser"}},
		{"french", "manger", `CREATE (:Doc {title: "manger"}), (:Doc {title: "mangé"})`, []string{"manger", "mangé"}},
		{"italian", "veloce", `CREATE (:Doc {title: "veloce"}), (:Doc {title: "veloci"})`, []string{"veloce", "veloci"}},
		{"spanish", "nacional", `CREATE (:Doc {title: "nacional"}), (:Doc {title: "nacionales"})`, []string{"nacional", "nacionales"}},
	} {
		t.Run(tc.analyzer, func(t *testing.T) {
			ResetProcedures()
			g := graph.New()
			catalog := graph.NewIndexCatalog()
			catalog.PutFulltext(graph.FulltextIndex{Name: tc.analyzer, Labels: []string{"Doc"}, Properties: []string{"title"}, Analyzer: tc.analyzer})
			g.SetIndexCatalog(catalog)
			create, err := Parse(tc.texts)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ExecParams(g, create, nil); err != nil {
				t.Fatal(err)
			}
			query, err := Parse(`CALL db.index.fulltext.queryNodes("` + tc.analyzer + `", "` + tc.query + `") YIELD node RETURN node.title AS title ORDER BY title`)
			if err != nil {
				t.Fatal(err)
			}
			res, err := ExecParams(g, query, nil)
			if err != nil {
				t.Fatal(err)
			}
			if res.RowCount() != len(tc.want) {
				t.Fatalf("%s light stemming row count: rows=%+v err=%v", tc.analyzer, res.Rows, err)
			}
			for i, want := range tc.want {
				if res.Rows[i][0] != want {
					t.Fatalf("%s light stemming row %d: got=%v want=%q", tc.analyzer, i, res.Rows[i][0], want)
				}
			}
		})
	}
}

func containsAny(values []any, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestFulltextTokenAnalyzersDoNotSubstringMatch(t *testing.T) {
	ResetProcedures()
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.PutFulltext(graph.FulltextIndex{Name: "standard", Labels: []string{"Doc"}, Properties: []string{"title"}, Analyzer: "standard"})
	g.SetIndexCatalog(catalog)
	create, err := Parse(`CREATE (:Doc {title: "graphology"}), (:Doc {title: "graph search"})`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, create, nil); err != nil {
		t.Fatal(err)
	}
	query, err := Parse(`CALL db.index.fulltext.queryNodes("standard", "graph") YIELD node RETURN node.title AS title`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ExecParams(g, query, nil)
	if err != nil || res.RowCount() != 1 || res.Rows[0][0] != "graph search" {
		t.Fatalf("token analyzer substring mismatch: rows=%+v err=%v", res.Rows, err)
	}
}

func TestFulltextClassicAndStopAnalyzersDoNotSubstringMatch(t *testing.T) {
	ResetProcedures()
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	for _, analyzer := range []string{"classic", "stop"} {
		catalog.PutFulltext(graph.FulltextIndex{Name: analyzer, Labels: []string{"Doc"}, Properties: []string{"title"}, Analyzer: analyzer})
	}
	g.SetIndexCatalog(catalog)
	create, err := Parse(`CREATE (:Doc {title: "graphology"}), (:Doc {title: "graph search"})`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, create, nil); err != nil {
		t.Fatal(err)
	}
	for _, analyzer := range []string{"classic", "stop"} {
		query, err := Parse(`CALL db.index.fulltext.queryNodes("` + analyzer + `", "graph") YIELD node RETURN node.title AS title`)
		if err != nil {
			t.Fatal(err)
		}
		res, err := ExecParams(g, query, nil)
		if err != nil || res.RowCount() != 1 || res.Rows[0][0] != "graph search" {
			t.Fatalf("%s analyzer substring mismatch: rows=%+v err=%v", analyzer, res.Rows, err)
		}
	}
}

func TestFulltextCatalogAnalyzersUseTokenBoundaries(t *testing.T) {
	ResetProcedures()
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	analyzers := []string{"arabic", "cjk", "dutch", "russian", "turkish", "url", "url_or_email"}
	for _, analyzer := range analyzers {
		catalog.PutFulltext(graph.FulltextIndex{Name: analyzer, Labels: []string{"Doc"}, Properties: []string{"title"}, Analyzer: analyzer})
	}
	g.SetIndexCatalog(catalog)
	create, err := Parse(`CREATE (:Doc {title: "graphology"}), (:Doc {title: "graph search"})`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, create, nil); err != nil {
		t.Fatal(err)
	}
	for _, analyzer := range analyzers {
		query, err := Parse(`CALL db.index.fulltext.queryNodes("` + analyzer + `", "graph") YIELD node RETURN node.title AS title`)
		if err != nil {
			t.Fatal(err)
		}
		res, err := ExecParams(g, query, nil)
		if err != nil || res.RowCount() != 1 || res.Rows[0][0] != "graph search" {
			t.Fatalf("%s analyzer token boundary mismatch: rows=%+v err=%v", analyzer, res.Rows, err)
		}
	}
}

func TestFulltextRelationshipQueryNodesProcedure(t *testing.T) {
	ResetProcedures()
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.PutFulltext(graph.FulltextIndex{Name: "rels", RelationshipTypes: []string{"KNOWS"}, Properties: []string{"note"}, EntityType: "RELATIONSHIP"})
	g.SetIndexCatalog(catalog)
	create, err := Parse(`CREATE (:Person)-[:KNOWS {note: "Graph link"}]->(:Person)`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, create, nil); err != nil {
		t.Fatal(err)
	}
	query, err := Parse(`CALL db.index.fulltext.queryRelationships("rels", "graph") YIELD relationship RETURN relationship.note AS note`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ExecParams(g, query, nil)
	if err != nil || res.RowCount() != 1 || res.Rows[0][0] != "Graph link" {
		t.Fatalf("unexpected relationship fulltext results: %+v err=%v", res.Rows, err)
	}
}

func TestFulltextRelationshipEnglishAnalyzerStemsInflections(t *testing.T) {
	ResetProcedures()
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.PutFulltext(graph.FulltextIndex{Name: "english_rels", RelationshipTypes: []string{"KNOWS"}, Properties: []string{"note"}, EntityType: "RELATIONSHIP", Analyzer: "english"})
	g.SetIndexCatalog(catalog)
	create, err := Parse(`CREATE (:Person)-[:KNOWS {note: "running"}]->(:Person), (:Person)-[:KNOWS {note: "run"}]->(:Person)`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, create, nil); err != nil {
		t.Fatal(err)
	}
	query, err := Parse(`CALL db.index.fulltext.queryRelationships("english_rels", "run") YIELD relationship RETURN relationship.note AS note ORDER BY note`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ExecParams(g, query, nil)
	if err != nil || res.RowCount() != 2 || res.Rows[0][0] != "run" || res.Rows[1][0] != "running" {
		t.Fatalf("relationship English stemming mismatch: rows=%+v err=%v", res.Rows, err)
	}
}
