package metrics

import (
	"io"
	"net/http/httptest"
	"testing"
)

func TestPatterns(t *testing.T) {
	for _, test := range []struct {
		pattern, name string
		want          bool
	}{
		{"*", "a.b", true}, {"a.b", "a.b", true}, {"a.b", "a.bc", false}, {"a.?", "a.b", true}, {"a.?", "a.", false},
		{"*check_point.*", "neo4j.database.neo4j.check_point.events", true}, {"*a*b", "xaxbxb", true}, {"*a*b", "xaxbx", false},
		{"a**", "a", true}, {"", "a", false}, {"*.count", "count", false},
	} {
		if matches(test.pattern, test.name) != test.want {
			t.Errorf("%s matches %s: %v", test.pattern, test.name, !test.want)
		}
	}
}

func TestDistribution(t *testing.T) {
	var values Values
	if got := values.Distribution(); got != (Distribution{}) {
		t.Errorf("without values: %+v", got)
	}
	for i := range 3000 {
		values.Add(float64(i%100 + 1))
	}
	got := values.Distribution()
	if got.Count != 3000 || got.Sum != 30*5050 || got.Min != 1 || got.Max != 100 || got.Mean < 48 || got.Mean > 53 || got.StdDev < 28 || got.StdDev > 30 {
		t.Errorf("distribution: %+v", got)
	}
	if median, highest := got.Quantiles[0], got.Quantiles[5]; median < 48 || median > 53 || highest != 100 {
		t.Errorf("quantiles: %v", got.Quantiles)
	}
}

func TestPrometheus(t *testing.T) {
	source := Source{Prefix: "my", Only: []string{"*.a.*", "*.é", "*time"}, Not: []string{"*hidden"}, Collect: func() []Metric {
		var times Values
		times.Add(1.5)
		times.Add(2)
		return []Metric{
			{Name: "time", Kind: Histogram, Help: "Times.", Values: times.Distribution()},
			{Name: "a.count", Kind: Counter, Help: "Everything.", Value: 1e9},
			{Name: "a.hidden"}, {Name: "b.a"}, {Name: "é", Help: "one\nline", Value: 0.5},
			{Name: "a.time", Kind: Histogram, Help: "None."},
		}
	}}
	answer := httptest.NewRecorder()
	source.Prometheus().ServeHTTP(answer, httptest.NewRequest("GET", "/metrics", nil))
	got, _ := io.ReadAll(answer.Body)
	want := `# HELP my_a_count_total my.a.count: Everything.
# TYPE my_a_count_total counter
my_a_count_total 1000000000
# HELP my_a_time my.a.time: None.
# TYPE my_a_time summary
my_a_time_sum 0
my_a_time_count 0
# HELP my_time my.time: Times.
# TYPE my_time summary
my_time{quantile="0.5"} 1.5
my_time{quantile="0.75"} 2
my_time{quantile="0.95"} 2
my_time{quantile="0.98"} 2
my_time{quantile="0.99"} 2
my_time{quantile="0.999"} 2
my_time_sum 3.5
my_time_count 2
# HELP my__ my.é: one\nline
# TYPE my__ gauge
my__ 0.5
`
	if string(got) != want {
		t.Errorf("got %s", got)
	}
	answer = httptest.NewRecorder()
	source.Prometheus().ServeHTTP(answer, httptest.NewRequest("POST", "/metrics", nil))
	if answer.Code != 405 {
		t.Errorf("POST: %d", answer.Code)
	}
}

func TestProcess(t *testing.T) {
	var process Process
	values := map[string]float64{}
	for _, metric := range process.Metrics() {
		values[metric.Name] = metric.Value
	}
	for _, name := range []string{"heap.used", "heap.committed", "heap.max", "threads", "threads.virtual", "file.descriptors.count", "file.descriptors.maximum"} {
		if values["dbms.vm."+name] < 1 {
			t.Errorf("%s is %v", name, values["dbms.vm."+name])
		}
	}
	if load := values["dbms.vm.cpu_load.system"]; load <= 0 || load > 1 {
		t.Errorf("load of the system: %v", load)
	}
}
