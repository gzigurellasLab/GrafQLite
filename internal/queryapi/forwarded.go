package queryapi

import (
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// Forwarding says which proxies can tell the address that their clients use.
// It has to do only with the addresses in answers.
type Forwarding struct {
	Enabled        bool
	Hosts, Proxies []string // all if empty
	PrivateHosts   bool     // such as 10.0.0.1 and localhost
}

// address returns the scheme and the host, with the port, at which the client
// has found the server.
func (f Forwarding) address(r *http.Request) (scheme, host string) {
	scheme, host = "http", r.Host
	if r.TLS != nil {
		scheme = "https"
	}
	sender, _, _ := net.SplitHostPort(r.RemoteAddr)
	if !f.Enabled || len(f.Proxies) != 0 && !slices.Contains(f.Proxies, sender) {
		return scheme, host
	}
	if proto := strings.ToLower(first(r.Header.Get("X-Forwarded-Proto"))); proto == "http" || proto == "https" {
		scheme = proto
	}
	given := first(r.Header.Get("X-Forwarded-Host"))
	name := hostOf(given)
	if !isHost(name) || len(f.Hosts) != 0 && !slices.Contains(f.Hosts, name) || !f.PrivateHosts && isPrivate(name) {
		return scheme, host
	}
	if _, port, err := net.SplitHostPort(given); err == nil {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return scheme, host
		}
		return scheme, given
	}
	if _, port, err := net.SplitHostPort(r.Host); err == nil {
		return scheme, net.JoinHostPort(name, port)
	}
	return scheme, given
}

// first returns the first value of a header, which the proxy next to the client
// has written.
func first(header string) string {
	value, _, _ := strings.Cut(header, ",")
	return strings.TrimSpace(value)
}

func isHost(name string) bool {
	if _, err := netip.ParseAddr(name); err == nil {
		return true
	}
	return name != "" && !strings.ContainsFunc(name, func(c rune) bool {
		return c != '.' && c != '-' && c != '_' && (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z')
	})
}

func isPrivate(name string) bool {
	if address, err := netip.ParseAddr(name); err == nil {
		address = address.Unmap()
		return address.IsPrivate() || address.IsLoopback() || address.IsLinkLocalUnicast() || address.IsUnspecified()
	}
	return strings.EqualFold(name, "localhost")
}
