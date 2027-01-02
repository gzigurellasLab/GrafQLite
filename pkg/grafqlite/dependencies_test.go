package grafqlite

import (
	"os/exec"
	"strings"
	"testing"
)

// A program that embeds GrafQLite must not get the code of the cluster or of the
// import.
func TestNoClusterCodeInEmbeddedMode(t *testing.T) {
	output, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range strings.Fields(string(output)) {
		if strings.HasSuffix(name, "/internal/consensus") || strings.HasPrefix(name, "go.etcd.io/") || strings.Contains(name, "parquet") {
			t.Errorf("the SDK imports %s", name)
		}
	}
}
