package cypher

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// The manual has each setting of a cluster, with its default.
func TestClusterSettingsAreDocumented(t *testing.T) {
	manual, err := os.ReadFile("../../docs/clustering.md")
	if err != nil {
		t.Fatal(err)
	}
	_, table, _ := strings.Cut(string(manual), "\n## Settings\n")
	documented := slices.DeleteFunc(strings.Split(table, "\n"), func(line string) bool { return !strings.HasPrefix(line, "| `") })
	var want []string
	add := func(s setting) {
		value := ""
		if s.value != "" {
			value = "`" + s.value + "`"
		}
		description := strings.ReplaceAll(strings.TrimSuffix(s.description, "."), "<", `\<`)
		want = append(want, "| `"+s.name+"` | "+value+" | "+strings.ToLower(description[:1])+description[1:]+" |")
	}
	for _, s := range clusterSettings {
		add(s)
	}
	for _, name := range []string{
		defaultRouterSetting, clientRoutingSetting, shuffleSetting, readsOnPrimariesSetting, readsOnWritersSetting, routingTimeSetting,
		bookmarkTimeoutSetting, seedProvidersSetting, seedDirectorySetting,
	} {
		add(*settingNamed(name))
	}
	if !slices.Equal(documented, want) {
		t.Errorf("docs/clustering.md needs this table of settings:\n%s", strings.Join(want, "\n"))
	}
}
