package metrics

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func someMetrics() []Metric {
	var times Values
	times.Add(1)
	times.Add(3)
	return []Metric{
		{Name: "a.count", Kind: Counter, Value: 5}, {Name: "b/c d", Value: 0.25}, {Name: "time", Kind: Histogram, Values: times.Distribution()},
	}
}

func TestGraphite(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	received := make(chan string)
	go func() {
		connection, err := listener.Accept()
		if err != nil {
			return
		}
		text, _ := io.ReadAll(connection)
		received <- string(text)
	}()
	graphite := Graphite{Address: listener.Addr().String()}
	if err := graphite.Export(context.Background(), someMetrics(), time.Unix(1000, 0)); err != nil {
		t.Fatal(err)
	}
	want := `a.count 5 1000
b/c-d 0.25 1000
time.count 2 1000
time.max 3 1000
time.mean 2 1000
time.min 1 1000
time.stddev 1.4142135623730951 1000
time.p50 1 1000
time.p75 3 1000
time.p95 3 1000
time.p98 3 1000
time.p99 3 1000
time.p999 3 1000
`
	if got := <-received; got != want {
		t.Errorf("got %s", got)
	}
	_ = listener.Close()
	if err := graphite.Export(context.Background(), someMetrics(), time.Now()); err == nil {
		t.Error("no error without a server")
	}
}

func TestFiles(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "metrics")
	files := &Files{Directory: directory, Limit: 20, Kept: 2, Compression: "NONE"}
	for _, second := range []int64{1000, 1030, 1060} {
		if err := files.Export(context.Background(), someMetrics(), time.Unix(second, 0)); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string]string{
		"a.count.csv": "t,count;1060,5;", "a.count.csv.01": "t,count;1030,5;", "a.count.csv.02": "t,count;1000,5;",
		"b_c d.csv":   "t,value;1060,0.25;",
		"time.csv.02": "t,count,max,mean,min,stddev,p50,p75,p95,p98,p99,p999;1000,2,3,2,1,1.4142135623730951,1,3,3,3,3,3;",
	} {
		content, _ := os.ReadFile(filepath.Join(directory, name))
		if got := strings.ReplaceAll(string(content), "\n", ";"); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	blocked := &Files{Directory: filepath.Join(directory, "a.count.csv")}
	if err := blocked.Export(context.Background(), someMetrics(), time.Now()); err == nil {
		t.Error("no error without a directory")
	}
}

func TestEveryReportsNewErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	source := Source{Only: []string{"*"}, Collect: someMetrics}
	calls, reported := 0, 0
	source.Every(ctx, time.Millisecond, func(_ context.Context, metrics []Metric, _ time.Time) error {
		if calls++; calls == 6 {
			cancel()
		}
		if len(metrics) != 3 {
			t.Errorf("%d metrics", len(metrics))
		}
		if calls == 3 || calls == 6 {
			return nil
		}
		return errors.New("failed")
	}, func(error) { reported++ })
	if calls != 6 || reported != 2 {
		t.Errorf("%d calls, %d reports", calls, reported)
	}
}
