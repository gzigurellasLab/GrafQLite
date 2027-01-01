package metrics

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// Prometheus returns a handler that answers in the text format of Prometheus.
func (s *Source) Prometheus() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "use GET", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		writePrometheus(w, s.Metrics())
	})
}

func writePrometheus(to io.Writer, metrics []Metric) {
	w := bufio.NewWriter(to)
	defer w.Flush()
	for _, metric := range metrics {
		name, kind := prometheusName(metric.Name), "gauge"
		switch metric.Kind {
		case Counter:
			name, kind = name+"_total", "counter"
		case Histogram:
			kind = "summary"
		}
		help := strings.NewReplacer(`\`, `\\`, "\n", `\n`).Replace(metric.Name + ": " + metric.Help)
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
		if metric.Kind != Histogram {
			fmt.Fprintf(w, "%s %s\n", name, number(metric.Value))
			continue
		}
		if metric.Values.Count != 0 {
			for i, quantile := range quantiles {
				fmt.Fprintf(w, "%s{quantile=\"%s\"} %s\n", name, number(quantile), number(metric.Values.Quantiles[i]))
			}
		}
		fmt.Fprintf(w, "%s_sum %s\n%s_count %d\n", name, number(metric.Values.Sum), name, metric.Values.Count)
	}
}

func prometheusName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == ':' {
			return r
		}
		return '_'
	}, name)
	if name[0] >= '0' && name[0] <= '9' {
		return "_" + name
	}
	return name
}

func number(value float64) string { return strconv.FormatFloat(value, 'f', -1, 64) }
