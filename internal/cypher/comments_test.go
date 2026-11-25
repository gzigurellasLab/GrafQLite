package cypher

import (
	"strings"
	"testing"
)

func TestStripCommentsPreservesQuotedTextAndSeparatesTokens(t *testing.T) {
	input := "/*lead*/ CYPHER 25 // line\n SHOW/*middle*/INDEXES RETURN '//literal', `/*identifier*/`, `escaped``/identifier`, 'a\\'//still literal', \"/*double-quoted*/\", part/a, tail/"
	got, err := StripComments(input)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"CYPHER 25 SHOW INDEXES", "'//literal'", "`/*identifier*/`", "`escaped``/identifier`", `'a\'//still literal'`, `"/*double-quoted*/"`, "part/a", "tail/"} {
		if !strings.Contains(got, want) {
			t.Errorf("StripComments(%q) omitted %q: %q", input, want, got)
		}
	}
	if strings.Contains(got, "/*lead*/") || strings.Contains(got, "// line") || strings.Contains(got, "/*middle*/") {
		t.Fatalf("StripComments left comments in %q", got)
	}
}

func TestStripCommentsRejectsUnterminatedBlock(t *testing.T) {
	if _, err := StripComments("SHOW DATABASES /* unterminated"); err == nil || !strings.Contains(err.Error(), "unterminated block comment") {
		t.Fatalf("unterminated comment error = %v", err)
	}
}
