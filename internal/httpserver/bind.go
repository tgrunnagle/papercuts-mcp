package httpserver

import (
	"log/slog"
	"net"
	"net/netip"
	"strings"
)

// Notice is a startup message about the HTTP bind address.
type Notice struct {
	Level   slog.Level
	Message string
}

// BindNotice says whether serve should tell the operator about addr, the
// PAPERCUTS_HTTP_ADDR it binds, given publishHost, PAPERCUTS_PUBLISH_HOST (the
// zero Addr when unset), and whether auth is enabled. A non-loopback bind is
// reachable from other hosts unless the port is only published on loopback.
// Without auth anyone who reaches it can use it. With auth a bearer token
// still crosses plain HTTP in cleartext (RFC 6750 § 5.3), and the server does
// not terminate TLS, so the warning names a TLS-terminating proxy as the
// requirement.
//
// A bind is loopback only when its host is a loopback IP literal or
// "localhost". An empty host, an unspecified address, any other IP, and any
// other hostname are non-loopback. ok is false when there is nothing to say.
func BindNotice(addr string, publishHost netip.Addr, authEnabled bool) (n Notice, ok bool) {
	if isLoopbackHost(addr) {
		return Notice{}, false
	}
	if publishHost.IsValid() && publishHost.Unmap().IsLoopback() {
		return Notice{
			Level:   slog.LevelInfo,
			Message: "HTTP server binds a non-loopback address and relies on PAPERCUTS_PUBLISH_HOST publishing it on loopback only",
		}, true
	}
	if authEnabled {
		return Notice{
			Level: slog.LevelWarn,
			Message: "HTTP server binds a non-loopback address over plain HTTP; bearer tokens cross the network in cleartext " +
				"unless a TLS-terminating proxy fronts it, so put one in front of this port",
		}, true
	}
	return Notice{
		Level:   slog.LevelWarn,
		Message: "HTTP server binds a non-loopback address and has no authentication; it is reachable from other hosts",
	}, true
}

func isLoopbackHost(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}
