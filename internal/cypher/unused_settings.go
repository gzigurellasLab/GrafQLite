package cypher

import (
	"fmt"
	"slices"
	"strings"
)

// unusedSettings are settings in the manual of Neo4j that a GrafQLite server can
// ignore: they are about the Java machine, its caches, files, and threads, or
// about parts of Neo4j that GrafQLite does not have. Settings that would change
// results, limits, or what users may do are not here, so that the server refuses
// them. New databases have only one format, and full-text indexes are always up
// to date, which is more than an eventually consistent one promises.
var unusedSettings = strings.Fields(`
db.checkpoint
db.checkpoint.interval.time
db.checkpoint.interval.tx
db.checkpoint.interval.volume
db.checkpoint.iops.limit
db.checkpoint.throughput.limit
db.filewatcher.enabled
db.format
db.index.fulltext.eventually_consistent
dbms.cypher.infer_schema_parts
server.bolt.connection_keep_alive
server.bolt.connection_keep_alive_for_requests
browser.allow_outgoing_connections
browser.credential_timeout
browser.post_connect_cmd
browser.remote_content_hostname_whitelist
browser.retain_connection_credentials
browser.retain_editor_history
client.allow_telemetry
db.cluster.raft.apply.buffer.max_bytes
db.cluster.raft.apply.buffer.max_entries
db.cluster.raft.in_queue.batch.max_bytes
db.cluster.raft.in_queue.max_bytes
db.cluster.raft.log.prune_strategy
db.cluster.raft.log_shipping.buffer.max_bytes
db.cluster.raft.log_shipping.buffer.max_entries
db.cluster.raft.so_keepalive_enabled
db.import.csv.buffer_size
db.index.fulltext.eventually_consistent_apply_parallelism
db.index.fulltext.eventually_consistent_index_update_queue_max_length
db.index.fulltext.eventually_consistent_refresh_interval
db.index.fulltext.eventually_consistent_refresh_parallelism
db.index_sampling.background_enabled
db.index_sampling.sample_size_limit
db.index_sampling.update_percentage
db.logs.query.annotation_data_format
db.logs.query.early_raw_logging_enabled
db.logs.query.obfuscate_literals_format
db.logs.query.plan_description_enabled
db.memory.pagecache.warmup.enable
db.memory.pagecache.warmup.order
db.memory.pagecache.warmup.preload
db.memory.pagecache.warmup.preload.allowlist
db.memory.pagecache.warmup.profile.interval
db.recovery.fail_on_missing_files
db.relationship_grouping_threshold
db.shutdown_transaction_end_timeout
db.store.files.preallocate
db.store.segment_size
db.track_query_cpu_time
db.transaction.monitor.check.interval
db.transaction.sampling.percentage
db.transaction.tracing.level
db.tx_log.buffer.size
db.tx_log.preallocate
dbms.admin_report.query_log_obfuscation_enabled
dbms.bolt.local_connector.object_transport_enabled
dbms.cluster.network.client_inactivity_timeout
dbms.cluster.network.connect_timeout
dbms.cluster.network.handshake_timeout
dbms.cluster.network.max_chunk_size
dbms.cluster.network.supported_compression_algos
dbms.cluster.raft.async_channel_acquisition_enabled
dbms.cluster.raft.binding_timeout
dbms.cluster.raft.client.max_channels
dbms.cluster.raft.election_failure_detection_window
dbms.cluster.raft.leader_failure_detection_window
dbms.cluster.raft.log.pruning_frequency
dbms.cluster.raft.log.reader_pool_size
dbms.cluster.raft.log.rotation_size
dbms.cluster.raft.membership.join_max_lag
dbms.cluster.raft.membership.join_timeout
dbms.cluster.store_copy.max_retry_time_per_request
dbms.cypher.min_replan_interval
dbms.cypher.planner
dbms.cypher.render_plan_description
dbms.cypher.statistics_divergence_threshold
dbms.db.timezone
dbms.fleet_manager.enabled
dbms.integrations.cloud_storage.gs.project_id
dbms.logs.http.enabled
dbms.memory.pagecache.prefetch_enabled
dbms.memory.tracking.enable
dbms.netty.ssl.provider
dbms.routing.driver.connection.max_lifetime
dbms.routing.driver.connection.pool.acquisition_timeout
dbms.routing.driver.connection.pool.idle_test
dbms.routing.driver.connection.pool.max_size
dbms.routing.driver.logging.level
dbms.security.allow_oidc_credential_forwarding_enabled
dbms.security.auth_cache_max_capacity
dbms.security.auth_cache_use_ttl
dbms.security.http_access_control_allow_origin
dbms.security.http_auth_allowlist
dbms.security.http_static_content_security_policy_header
dbms.security.http_strict_transport_security
dbms.security.logs.ldap.groups_at_debug_level_enabled
dbms.security.logs.oidc.jwt_claims_at_debug_level_enabled
dbms.security.tls_reload_enabled
dbms.usage_report.enabled
initial.dbms.default_property_shard_replica_count
server.backup.advertised_address
server.backup.enabled
server.backup.exec_connector.command
server.backup.exec_connector.scheme
server.backup.listen_address
server.backup.store_copy_max_retry_time_per_request
server.bolt.connection_keep_alive_probes
server.bolt.connection_keep_alive_streaming_scheduling_interval
server.bolt.enable_network_error_accounting
server.bolt.network_abort_clear_window_duration
server.bolt.network_abort_warn_threshold
server.bolt.network_abort_warn_window_duration
dbms.security.procedures.allowlist
dbms.security.procedures.unrestricted
server.bolt.ocsp_stapling_enabled
server.bolt.telemetry.enabled
server.bolt.thread_pool_keep_alive
server.bolt.thread_pool_max_size
server.bolt.thread_pool_min_size
server.bolt.thread_starvation_clear_window_duration
server.bolt.thread_starvation_warn_threshold
server.bolt.thread_starvation_warn_window_duration
server.bolt.traffic_accounting_check_period
server.bolt.traffic_accounting_clear_duration
server.bolt.traffic_accounting_incoming_threshold_mbps
server.bolt.traffic_accounting_outgoing_threshold_mbps
server.bolt.unix_socket_delete
server.bolt.unix_socket_path
server.bolt.unix_socket_permission_mask
server.bolt.unix_socket_thread_pool_keep_alive
server.bolt.unix_socket_thread_pool_max_size
server.bolt.unix_socket_thread_pool_min_size
server.bolt.unix_socket_use_dedicated_thread_pool
server.cluster.catchup.connect_randomly_to_server_tags
server.cluster.catchup.upstream_strategy
server.cluster.catchup.user_defined_upstream_strategy
server.cluster.network.native_transport_enabled
server.cypher.parallel.worker_limit
server.db.query_cache_size
server.directories.cluster_state
server.directories.configuration
server.directories.data
server.directories.dumps.root
server.directories.lib
server.directories.licenses
server.directories.plugins
server.directories.run
server.directories.script.root
server.fleet_discovery.broadcast_interval
server.fleet_discovery.broadcast_interval_jitter
server.fleet_discovery.enabled
server.fleet_discovery.port
server.http.transaction_idle_timeout
server.http.x_forward.allow_hosts
server.http.x_forward.allow_proxies
server.http.x_forward.enabled
server.http.x_forward.private_ips_enabled
server.http_enabled_modules
server.http_enabled_transports
server.jvm.additional
server.logs.config
server.logs.debug.enabled
server.logs.gc.enabled
server.logs.gc.options
server.logs.gc.rotation.keep_number
server.logs.gc.rotation.size
server.logs.user.config
server.memory.heap.initial_size
server.memory.heap.max_size
server.memory.pagecache.async
server.memory.pagecache.directio
server.memory.pagecache.flush.buffer.enabled
server.memory.pagecache.flush.buffer.size_in_pages
server.memory.pagecache.scan.prefetchers
server.memory.pagecache.size
server.memory.query_cache.per_db_cache_num_entries
server.memory.query_cache.shared_cache_num_entries
server.memory.query_cache.sharing_enabled
server.metrics.jmx.enabled
server.panic.shutdown_on_panic
server.queryapi.transaction_idle_timeout
server.split_archive.part_size
server.threads.worker_count
server.unmanaged_extension_classes
server.windows_service_name
`)

// unsupportedSettings are the other settings in the manual that do not work.
var unsupportedSettings = strings.Fields(`
db.memory.transaction.max
db.memory.transaction.total.max
dbms.memory.transaction.total.max
dbms.security.key.name
dbms.security.keystore.password
dbms.security.keystore.path
server.bolt.additional_listen_addresses
server.bolt.unix_socket_auth
server.bolt.unix_socket_enabled
`)

func unknownSetting(name string) string {
	if slices.ContainsFunc(unsupportedSettings, func(other string) bool { return strings.EqualFold(other, name) }) {
		return fmt.Sprintf("GrafQLite does not support the setting %q", name)
	}
	return fmt.Sprintf("Unknown configuration setting %q", name)
}

// KnownSetting reports whether a server has a setting.
func KnownSetting(name string) bool {
	addSetting(name)
	return settingNamed(name) != nil
}

// UnusedSetting reports whether a server can ignore a setting of Neo4j.
func UnusedSetting(name string) bool {
	return slices.ContainsFunc(unusedSettings, func(unused string) bool { return strings.EqualFold(unused, name) })
}
