package main

import (
	"context"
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
	if isTrue(cypher.GraphiteSetting) {
		graphite := metrics.Graphite{Address: address(cypher.GraphiteAddress, cypher.DefaultListenSetting, "2003")}
		go source.Every(context.Background(), cypher.GraphiteInterval(), graphite.Export, func(err error) {
			fmt.Fprintln(os.Stderr, "gql: metrics for Graphite:", err)
		})
	}
	if settings := cypher.FilesForMetrics(); settings.Directory != "" {
		files := &metrics.Files{Directory: settings.Directory, Limit: settings.Limit, Kept: settings.Kept, Compression: settings.Compression}
		if err := files.Export(context.Background(), nil, time.Now()); err != nil {
			return fmt.Errorf("directory for metrics: %w", err)
		}
		go source.Every(context.Background(), settings.Interval, files.Export, func(err error) {
			fmt.Fprintln(os.Stderr, "gql: files with metrics:", err)
		})
	}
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
