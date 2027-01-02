package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/metrics"
)

// serveMetrics gives the metrics of the server to those whom the settings name.
func serveMetrics(srv *boltserver.Server) error {
	if !isTrue(cypher.MetricsSetting) {
		return nil
	}
	source := &metrics.Source{Collect: srv.Metrics}
	source.Prefix, source.Only, source.Not = cypher.MetricNames()
	if isTrue(cypher.PrometheusSetting) {
		return servePrometheus(source)
	}
	return nil
}

func servePrometheus(source *metrics.Source) error {
	listener, err := net.Listen("tcp", address(cypher.PrometheusAddress, cypher.DefaultListenSetting, "2004"))
	if err != nil {
		return fmt.Errorf("metrics for Prometheus (see the setting %s): %w", cypher.PrometheusAddress, err)
	}
	server := &http.Server{Handler: source.Prometheus(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := server.Serve(listener); err != nil {
			fmt.Fprintln(os.Stderr, "gql: metrics for Prometheus:", err)
		}
	}()
	return nil
}
