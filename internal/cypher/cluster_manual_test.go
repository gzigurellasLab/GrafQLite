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
	want := manualRows(clusterSettings)
	for _, name := range []string{
		defaultRouterSetting, clientRoutingSetting, shuffleSetting, readsOnPrimariesSetting, readsOnWritersSetting, routingTimeSetting,
		bookmarkTimeoutSetting, seedProvidersSetting, seedDirectorySetting,
	} {
		want = append(want, manualRows([]setting{*settingNamed(name)})...)
	}
	if !slices.Equal(documented, want) {
		t.Errorf("docs/clustering.md needs this table of settings:\n%s", strings.Join(want, "\n"))
	}
}

// manualRows describes settings as the tables in the manual do.
func manualRows(settings []setting) []string {
	var rows []string
	for _, s := range settings {
		value := ""
		if s.value != "" {
			value = "`" + s.value + "`"
		}
		description := strings.ReplaceAll(strings.TrimSuffix(s.description, "."), "<", `\<`)
		rows = append(rows, "| `"+s.name+"` | "+value+" | "+strings.ToLower(description[:1])+description[1:]+" |")
	}
	return rows
}

func TestHTTPSettingsAreDocumented(t *testing.T) {
	manual, err := os.ReadFile("../../docs/serving.md")
	if err != nil {
		t.Fatal(err)
	}
	if table := strings.Join(manualRows(httpSettings), "\n") + "\n"; !strings.Contains(string(manual), table) {
		t.Errorf("docs/serving.md needs this table of settings:\n%s", table)
	}
}
