package metrics

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/rotate"
)

// Every exports the metrics again and again, until the context ends. It reports
// the first error of several in a row.
func (s *Source) Every(ctx context.Context, interval time.Duration, export func(context.Context, []Metric, time.Time) error, report func(error)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	failed := false
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			err := export(ctx, s.Metrics(), now)
			if err != nil && !failed && ctx.Err() == nil {
				report(err)
			}
			failed = err != nil
		}
	}
}

// field is a part of a histogram.
type field struct {
	name  string
	value float64
}

func (d *Distribution) fields() []field {
	fields := []field{{"count", float64(d.Count)}, {"max", d.Max}, {"mean", d.Mean}, {"min", d.Min}, {"stddev", d.StdDev}}
	for i, name := range [len(quantiles)]string{"p50", "p75", "p95", "p98", "p99", "p999"} {
		fields = append(fields, field{name, d.Quantiles[i]})
	}
	return fields
}

// Graphite sends metrics to a server that understands the text protocol of
// Graphite.
type Graphite struct{ Address string }

func (g Graphite) Export(ctx context.Context, metrics []Metric, now time.Time) error {
	var lines bytes.Buffer
	add := func(name string, value float64) {
		fmt.Fprintf(&lines, "%s %s %d\n", strings.Join(strings.Fields(name), "-"), number(value), now.Unix())
	}
	for _, metric := range metrics {
		if metric.Kind != Histogram {
			add(metric.Name, metric.Value)
			continue
		}
		for _, field := range metric.Values.fields() {
			add(metric.Name+"."+field.name, field.value)
		}
	}
	const patience = 10 * time.Second
	connection, err := (&net.Dialer{Timeout: patience}).DialContext(ctx, "tcp", g.Address)
	if err != nil {
		return err
	}
	_ = connection.SetDeadline(time.Now().Add(patience))
	_, err = connection.Write(lines.Bytes())
	return errors.Join(err, connection.Close())
}

// Files writes a CSV file for each metric.
type Files struct {
	Directory   string
	Limit       int64 // in bytes of a file
	Kept        int   // full files
	Compression string

	files map[string]*rotate.File
}

func (f *Files) Export(_ context.Context, metrics []Metric, now time.Time) error {
	if err := os.MkdirAll(f.Directory, 0o700); err != nil {
		return err
	}
	if f.files == nil {
		f.files = map[string]*rotate.File{}
	}
	var failures []error
	for _, metric := range metrics {
		fields := []field{{"value", metric.Value}}
		switch metric.Kind {
		case Counter:
			fields[0].name = "count"
		case Histogram:
			fields = metric.Values.fields()
		}
		header, row := "t", fmt.Sprint(now.Unix())
		for _, field := range fields {
			header += "," + field.name
			row += "," + number(field.value)
		}
		file := f.files[metric.Name]
		if file == nil {
			name := strings.NewReplacer("/", "_", `\`, "_").Replace(metric.Name) + ".csv"
			file = &rotate.File{Path: filepath.Join(f.Directory, name), Limit: f.Limit, Kept: f.Kept, Compression: f.Compression, Header: header + "\n"}
			f.files[metric.Name] = file
		}
		_, err := file.Write([]byte(row + "\n"))
		if err = errors.Join(err, file.Close()); err != nil {
			failures = append(failures, err)
		}
	}
	if len(failures) > 1 { // most often for the same reason
		return fmt.Errorf("%w (and %d other files)", failures[0], len(failures)-1)
	}
	return errors.Join(failures...)
}
