package admin

import (
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// privateSuffixes are the domains which nobody can register on the internet.
var privateSuffixes = []string{".localhost", ".local", ".internal", ".home.arpa", ".lan", ".svc"}

// checkHost refuses requests for a name which kapi does not know. A website can point its own domain at the address of
// kapi, and the browser of the admin then treats kapi as a part of this website (DNS rebinding).
func checkHost(adminHosts []string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if host := hostname(r.Host); !isPrivateHost(host) && !slices.Contains(adminHosts, host) {
			writeError(w, r, http.StatusForbidden, "unknown host name, add it to admin_hosts if it is yours")

			return
		}
		next.ServeHTTP(w, r)
	})
}

func hostname(hostport string) string {
	host, port, err := net.SplitHostPort(hostport)
	if _, portErr := strconv.ParseUint(port, 10, 16); err != nil || portErr != nil {
		host = strings.Trim(hostport, "[]")
	}

	return strings.TrimSuffix(strings.ToLower(host), ".")
}

func isPrivateHost(host string) bool {
	if addr, err := netip.ParseAddr(host); (err == nil && addr.Zone() == "") || !strings.Contains(host, ".") {
		return true
	}

	return slices.ContainsFunc(privateSuffixes, func(s string) bool { return strings.HasSuffix(host, s) })
}
