package cypher

import (
	"slices"
	"strings"
	"time"
)

// Settings about HTTP requests. Those about the addresses are in
// clusterSettings.
const (
	AllowOriginSetting      = "dbms.security.http_access_control_allow_origin"
	StrictTransportSetting  = "dbms.security.http_strict_transport_security"
	HTTPModulesSetting      = "server.http_enabled_modules"
	HTTPTransportsSetting   = "server.http_enabled_transports"
	ForwardedSetting        = "server.http.x_forward.enabled"
	ForwardedHostsSetting   = "server.http.x_forward.allow_hosts"
	ForwardedProxiesSetting = "server.http.x_forward.allow_proxies"
	ForwardedPrivateSetting = "server.http.x_forward.private_ips_enabled"
	httpLogSetting          = "dbms.logs.http.enabled"
	olderAPIIdleSetting     = "server.http.transaction_idle_timeout"
	queryAPIIdleSetting     = "server.queryapi.transaction_idle_timeout"

	// Values of HTTPModulesSetting and HTTPTransportsSetting.
	QueryAPIModule = "QUERY_API_ENDPOINTS"
	OlderAPIModule = "TRANSACTIONAL_ENDPOINTS"
	ClusterModule  = "ENTERPRISE_MANAGEMENT_ENDPOINTS"
	HTTP1          = "HTTP1_1"
	HTTP2          = "HTTP2"
)

var httpSettings = []setting{
	{name: queryAPIIdleSetting, value: "1m", valid: aDuration("", 0), used: true,
		description: "How long a transaction of the Query API can be without requests before it ends."},
	{name: olderAPIIdleSetting, value: "30s", valid: aDuration("", 0), used: true,
		description: "The same for a transaction of the HTTP API before the Query API."},
	{name: HTTPModulesSetting, value: "TRANSACTIONAL_ENDPOINTS,UNMANAGED_EXTENSIONS,BROWSER,ENTERPRISE_MANAGEMENT_ENDPOINTS,QUERY_API_ENDPOINTS", used: true,
		valid:       setOf(OlderAPIModule, "UNMANAGED_EXTENSIONS", "BROWSER", ClusterModule, QueryAPIModule),
		description: "What the server answers over HTTP. QUERY_API_ENDPOINTS is the Query API, TRANSACTIONAL_ENDPOINTS the HTTP API before it, and ENTERPRISE_MANAGEMENT_ENDPOINTS the questions about a cluster. The others have no effect."},
	{name: HTTPTransportsSetting, value: "HTTP1_1,HTTP2", valid: setOf(HTTP1, HTTP2), used: true,
		description: "The versions of HTTP that the server takes."},
	{name: AllowOriginSetting, value: "*", valid: aText, used: true,
		description: "Which web site may use the answers in a browser. A server without users accepts only requests of the site that this names, and not those of all sites."},
	{name: StrictTransportSetting, valid: aText, nullable: true, used: true,
		description: "The header Strict-Transport-Security of answers over HTTPS, which tells browsers not to use HTTP. It is not sent without a value."},
	{name: ForwardedSetting, value: "true", valid: aBoolean, used: true,
		description: "Whether the addresses that the server returns are those of a proxy that sends X-Forwarded-Host and X-Forwarded-Proto."},
	{name: ForwardedHostsSetting, valid: someTexts, used: true,
		description: "The hosts that X-Forwarded-Host can name, separated by commas. Without a value, all."},
	{name: ForwardedProxiesSetting, valid: someTexts, used: true,
		description: "The IP addresses of the proxies that can send these headers. Without a value, all."},
	{name: ForwardedPrivateSetting, value: "false", valid: aBoolean, used: true,
		description: "Whether X-Forwarded-Host can name a private address."},
	{name: httpLogSetting, value: "false", valid: aBoolean, used: true,
		description: "Whether the server writes each HTTP request to http.log. Needs " + logDirectorySetting + "."},
}

// LogsRequests says whether http.log is wanted.
func LogsRequests() bool {
	return strings.EqualFold(settingNamed(httpLogSetting).current(), "true")
}

func setOf(values ...string) validValues {
	return validValues{"A comma-separated set where each element is one of [" + strings.Join(values, ", ") + "].", func(value string) bool {
		names := namesIn(value)
		return len(names) != 0 && !slices.ContainsFunc(names, func(name string) bool { return !containsFold(values, name) })
	}}
}

func containsFold(names []string, name string) bool {
	return slices.ContainsFunc(names, func(other string) bool { return strings.EqualFold(other, name) })
}

// SettingHas reports whether the list in a setting has a name.
func SettingHas(setting, name string) bool { return containsFold(SettingList(setting), name) }

// OlderAPIIdleTimeout is QueryAPIIdleTimeout for the HTTP API before the Query API.
func OlderAPIIdleTimeout() time.Duration { return durationSetting(olderAPIIdleSetting) }

// QueryAPIIdleTimeout returns when a transaction without requests ends.
func QueryAPIIdleTimeout() time.Duration { return durationSetting(queryAPIIdleSetting) }
