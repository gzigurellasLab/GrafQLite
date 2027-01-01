package db

import (
	"slices"
	"strings"
	"testing"
)

func TestServerTags(t *testing.T) {
	m := openManager(t, t.TempDir())
	if _, err := m.CreateServer("one", "127.0.0.1:1"); err != nil {
		t.Fatal(err)
	}
	if err := m.EnableServer("one", nil); err != nil {
		t.Fatal(err)
	}
	set := func(tags ...any) error { return m.AlterServer("one", map[string]any{"tags": tags}) }
	if err := set("EU-West", "eu", "gpu_a100", "ZÜRICH"); err != nil {
		t.Fatal(err)
	}
	if got, want := m.ServerTags("one"), []string{"eu", "eu-west", "gpu_a100", "zürich"}; !slices.Equal(got, want) {
		t.Errorf("tags %q, want %q", got, want)
	}
	if err := set("eu", "a", "EU"); err == nil || !strings.HasSuffix(err.Error(), "Server tags [eu, a, eu] should not have duplicates.") {
		t.Errorf("duplicates: %v", err)
	}
	for tag, deprecated := range map[string]bool{
		"gpu": false, "zürich": false, "a.b-c_d": false, strings.Repeat("ü", 63): false,
		"": true, strings.Repeat("u", 64): true, " eu": true, "eu west": true, "a\u00a0b": true, "a\u200bb": true, "a\tb": true,
		"it's": true, "a’b": true, "ʼn": true, `"a"`: true, "„a": true, "a`": true, "｀": true,
	} {
		if DeprecatedServerTag(tag) != deprecated {
			t.Errorf("%q: deprecated is %v", tag, !deprecated)
		}
	}
}
