package webserver

import (
	"fmt"
	"net"
	"net/http"
	"strings"
)

// ownContent lets a page load only what this server sends, and pictures that
// are a part of the page. React sets styles in the elements.
const ownContent = "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"

// localOnly refuses the requests that the pages of other sites make in the
// browser of the user. The editor has no login, so such a page could otherwise
// read and change the database:
//   - with a form or a script that sends a request to the loopback address,
//   - with a name of its own that it points to the loopback address, after
//     which the browser takes the editor for a part of that site,
//   - with a frame that shows the editor below something to click on.
func localOnly(editor http.Handler) http.Handler {
	origins := http.NewCrossOriginProtection()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", ownContent)
		if !isLoopback(r.Host) {
			writeError(w, http.StatusForbidden, fmt.Errorf("the web editor answers only to localhost and loopback addresses, not to %q", r.Host))
			return
		}
		if err := origins.Check(r); err != nil {
			writeError(w, http.StatusForbidden, fmt.Errorf("the web editor does not accept requests of other sites"))
			return
		}
		editor.ServeHTTP(w, r)
	})
}

// isLoopback reports whether a Host header, with or without a port, names this
// machine.
func isLoopback(host string) bool {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	address := net.ParseIP(strings.Trim(host, "[]"))
	return strings.EqualFold(host, "localhost") || address != nil && address.IsLoopback()
}
