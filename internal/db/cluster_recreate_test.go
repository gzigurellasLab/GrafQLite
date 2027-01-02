package db

import (
	"slices"
	"strings"
	"testing"
)

func TestServerWithTheNewestCopy(t *testing.T) {
	m := openManager(t, t.TempDir())
	m.topology.Servers = []ManagedServer{
		{ID: "a", Name: "one", State: "Enabled"}, {ID: "b", Name: "two", State: "Enabled"}, {ID: "c", Name: "three", State: "Cordoned"},
	}
	m.cluster = &clusterMember{}
	defer func() { m.cluster = nil }()
	database := &ClusterDatabase{Members: []ClusterMember{{Server: "a"}, {Server: "b"}, {Server: "c"}}}
	known := func(term, index uint64, leads bool) CopyEnd { return CopyEnd{true, leads, term, index} }
	for name, test := range map[string]struct {
		wanted []string
		ends   map[string]CopyEnd
		want   string
	}{
		"more entries":           {nil, map[string]CopyEnd{"a": known(2, 7, false), "b": known(2, 9, false), "c": known(3, 10, true)}, "b a"},
		"a later term":           {nil, map[string]CopyEnd{"a": known(3, 7, false), "b": known(2, 9, false)}, "a b"},
		"the leader goes on":     {nil, map[string]CopyEnd{"a": known(2, 7, true), "b": known(2, 9, false)}, "a b"},
		"a leader without group": {nil, map[string]CopyEnd{"a": known(1, 7, true), "b": known(2, 5, false)}, "b a"},
		"one that is named":      {[]string{"two", "b"}, map[string]CopyEnd{"a": known(3, 7, false), "b": known(2, 9, false)}, "b"},
		"one without a copy":     {[]string{"two"}, map[string]CopyEnd{"a": known(3, 7, false)}, "has no copy"},
		"one that is cordoned":   {[]string{"three"}, map[string]CopyEnd{"c": known(3, 7, false)}, "is not available"},
		"one that starts":        {nil, map[string]CopyEnd{"a": known(3, 7, false), "b": {}}, "has not read its copy"},
		"nobody":                 {nil, nil, ""},
	} {
		got, err := m.seedersLocked("films", database, test.wanted, test.ends)
		if err != nil {
			if test.want == "" || !strings.Contains(err.Error(), test.want) {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if slices.Compare(got, strings.Fields(test.want)) != 0 {
			t.Errorf("%s: got %v, want %s", name, got, test.want)
		}
	}
}
