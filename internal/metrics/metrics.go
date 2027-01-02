// Package metrics gives the measurements of a server to tools that watch it.
// The names of the metrics are those of Neo4j.
package metrics

import (
	"math"
	"slices"
	"strings"
	"sync"
)

// Kind tells how to read the values of a metric.
type Kind int

const (
	Gauge     Kind = iota // the value now
	Counter               // a value that only grows while the server runs
	Histogram             // a distribution of values
)

// Metric is one measurement.
type Metric struct {
	Name   string
	Kind   Kind
	Help   string
	Value  float64      // not for a histogram
	Values Distribution // only for a histogram
}

// quantiles are those of a Distribution.
var quantiles = [...]float64{0.5, 0.75, 0.95, 0.98, 0.99, 0.999}

// Distribution describes many values. Everything apart from Count and Sum is
// about the last ones.
type Distribution struct {
	Count                  uint64
	Sum                    float64
	Min, Max, Mean, StdDev float64
	Quantiles              [len(quantiles)]float64
}

// Values collects the values of a histogram. The zero value is ready.
type Values struct {
	mu     sync.Mutex
	count  uint64
	sum    float64
	recent [1024]float64
}

// Add adds a value.
func (v *Values) Add(value float64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.recent[v.count%uint64(len(v.recent))] = value
	v.count++
	v.sum += value
}

// Distribution describes the values so far.
func (v *Values) Distribution() Distribution {
	v.mu.Lock()
	result := Distribution{Count: v.count, Sum: v.sum}
	recent := slices.Clone(v.recent[:min(v.count, uint64(len(v.recent)))])
	v.mu.Unlock()
	if len(recent) == 0 {
		return result
	}
	slices.Sort(recent)
	result.Min, result.Max = recent[0], recent[len(recent)-1]
	for _, value := range recent {
		result.Mean += value / float64(len(recent))
	}
	squares := 0.0
	for _, value := range recent {
		squares += (value - result.Mean) * (value - result.Mean)
	}
	if len(recent) > 1 {
		result.StdDev = math.Sqrt(squares / float64(len(recent)-1))
	}
	for i, quantile := range quantiles {
		result.Quantiles[i] = recent[max(int(math.Ceil(quantile*float64(len(recent)))), 1)-1]
	}
	return result
}

// Source gives the current metrics that have the name of a user of the server.
type Source struct {
	Prefix string // of all names
	// Only and Not are patterns with * and ?. A metric needs a name that
	// matches one of Only and none of Not.
	Only, Not []string
	Collect   func() []Metric
}

// Metrics returns the metrics in the order of their names.
func (s *Source) Metrics() []Metric {
	var selected []Metric
	for _, metric := range s.Collect() {
		if s.Prefix != "" {
			metric.Name = s.Prefix + "." + metric.Name
		}
		named := func(pattern string) bool { return matches(pattern, metric.Name) }
		if slices.ContainsFunc(s.Only, named) && !slices.ContainsFunc(s.Not, named) {
			selected = append(selected, metric)
		}
	}
	slices.SortFunc(selected, func(a, b Metric) int { return strings.Compare(a.Name, b.Name) })
	return selected
}

// matches compares a name with a pattern, in which * stands for any text and
// ? for one character.
func matches(pattern, name string) bool {
	star, retry := -1, 0
	p, n := 0, 0
	for n < len(name) {
		switch {
		case p < len(pattern) && pattern[p] == '*':
			star, retry = p, n
			p++
		case p < len(pattern) && (pattern[p] == '?' || pattern[p] == name[n]):
			p++
			n++
		case star >= 0: // the last * stands for one character more
			retry++
			p, n = star+1, retry
		default:
			return false
		}
	}
	return strings.Trim(pattern[p:], "*") == ""
}
