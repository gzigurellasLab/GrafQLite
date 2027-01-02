package cypher

import (
	"math"
	"strings"
	"time"
)

const (
	metricsSettings       = "server.metrics."
	MetricsSetting        = metricsSettings + "enabled"
	PrometheusSetting     = metricsSettings + "prometheus.enabled"
	PrometheusAddress     = metricsSettings + "prometheus.endpoint"
	GraphiteSetting       = metricsSettings + "graphite.enabled"
	GraphiteAddress       = metricsSettings + "graphite.server"
	graphiteInterval      = metricsSettings + "graphite.interval"
	metricFilesDirectory  = "server.directories.metrics"
	metricFilesSetting    = metricsSettings + "csv.enabled"
	metricFilesInterval   = metricsSettings + "csv.interval"
	metricFilesSize       = metricsSettings + "csv.rotation.size"
	metricFilesKept       = metricsSettings + "csv.rotation.keep_number"
	metricFilesPacked     = metricsSettings + "csv.rotation.compression"
	metricsFilterSetting  = metricsSettings + "filter"
	metricsDenySetting    = metricsSettings + "deny_filter"
	metricsPrefixSetting  = metricsSettings + "prefix"
	defaultMetricsPattern = "*bolt.connections*,*bolt.messages_received*,*bolt.messages_started*,*dbms.pool.bolt.free,*dbms.pool.bolt.total_size,*dbms.pool.bolt.total_used,*dbms.pool.bolt.used_heap,*cluster.raft.is_leader,*cluster.raft.last_leader_message,*cluster.raft.replication_attempt,*cluster.raft.replication_fail,*cluster.raft.last_applied,*cluster.raft.last_appended,*cluster.raft.append_index,*cluster.raft.commit_index,*cluster.raft.applied_index,*check_point.*,*cypher.replan_events,*cypher.cache*,*ids_in_use*,*.neo4j.count.*,*pool.transaction.*.total_used,*pool.transaction.*.used_heap,*pool.transaction.*.used_native,*store.size*,*transaction.active_read,*transaction.active_write,*transaction.committed*,*transaction.last_committed_tx_id,*transaction.peak_concurrent,*transaction.rollbacks*,*page_cache.hit*,*page_cache.page_faults,*page_cache.usage_ratio,*vm.file.descriptors.count,*vm.gc.time.*,*vm.heap.used,*vm.memory.buffer.direct.used,*vm.memory.pool.g1_eden_space,*vm.memory.pool.g1_old_gen,*vm.pause_time,*vm.thread*,*db.query.execution*,*protocol*"
)

var patternsOfNames = validValues{"A comma-separated list of patterns, in which `*` stands for any text and `?` for one character.", func(string) bool { return true }}

var allMetricsSettings = []setting{
	{name: metricFilesDirectory, valid: aPath, nullable: true, used: true,
		description: "The directory of the CSV files with metrics. Without it, there are none."},
	{name: metricFilesSetting, value: "true", valid: aBoolean, used: true,
		description: "Whether the server writes metrics to CSV files. Needs server.directories.metrics."},
	{name: metricFilesInterval, value: "30s", valid: aDuration("1ms", time.Millisecond), used: true,
		description: "The time between two rows of a CSV file."},
	{name: metricFilesPacked, value: "ZIP", valid: oneOf("NONE", "ZIP", "GZ"), used: true,
		description: "How the server compresses a full CSV file."},
	{name: metricFilesKept, value: "7", valid: anInteger("1", 1), used: true,
		description: "The number of full files that the server keeps for each CSV file."},
	{name: metricFilesSize, value: "10.00MiB", valid: aByteSize("", 0), used: true,
		description: "The size at which a CSV file is full. 0 stands for no limit."},
	{name: metricsDenySetting, valid: patternsOfNames, used: true,
		description: "The metrics that nobody gets, also if server.metrics.filter has them."},
	{name: MetricsSetting, value: "true", valid: aBoolean, used: true,
		description: "Whether the server has metrics. Others of these settings say who gets them."},
	{name: metricsFilterSetting, value: defaultMetricsPattern, valid: patternsOfNames, used: true,
		description: "The metrics that the server has, such as *check_point*,neo4j.dbms.bolt.*"},
	{name: metricsPrefixSetting, value: "neo4j", valid: aText, used: true,
		description: "The beginning of the names of all metrics."},
	{name: GraphiteSetting, value: "false", valid: aBoolean, used: true,
		description: "Whether the server sends the metrics to Graphite."},
	{name: graphiteInterval, value: "30s", valid: aDuration("", 0), used: true,
		description: "The time after which it sends them again."},
	{name: GraphiteAddress, value: ":2003", valid: aSocketAddress, used: true,
		description: "The address of Graphite. It gets the metrics without encryption."},
	{name: PrometheusSetting, value: "false", valid: aBoolean, used: true,
		description: "Whether Prometheus can read the metrics at server.metrics.prometheus.endpoint."},
	{name: PrometheusAddress, value: "localhost:2004", valid: aSocketAddress, used: true,
		description: "The address for Prometheus. It asks for no password and does not encrypt."},
}

// MetricNames tells which metrics the server has: all names begin with a prefix,
// match a pattern of only, and none of not.
func MetricNames() (prefix string, only, not []string) {
	prefix = strings.TrimSuffix(settingNamed(metricsPrefixSetting).current(), ".")
	return prefix, namesIn(settingNamed(metricsFilterSetting).current()), namesIn(settingNamed(metricsDenySetting).current())
}

// GraphiteInterval is the time after which Graphite gets the metrics again.
func GraphiteInterval() time.Duration {
	return max(durationSetting(graphiteInterval), time.Millisecond)
}

// MetricFiles are the settings about CSV files with metrics.
type MetricFiles struct {
	Directory   string // "" for no files
	Interval    time.Duration
	Limit       int64
	Kept        int
	Compression string
}

// FilesForMetrics returns the settings about CSV files with metrics.
func FilesForMetrics() MetricFiles {
	if !strings.EqualFold(settingNamed(metricFilesSetting).current(), "true") {
		return MetricFiles{}
	}
	limit, _ := parseConfigByteSize(settingNamed(metricFilesSize).current())
	return MetricFiles{
		Directory: settingNamed(metricFilesDirectory).current(), Interval: durationSetting(metricFilesInterval),
		Limit: int64(min(limit, math.MaxInt64/2)), Kept: integerSetting(metricFilesKept),
		Compression: settingNamed(metricFilesPacked).current(),
	}
}
