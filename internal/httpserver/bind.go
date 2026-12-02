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
// zero Addr when unset). v1 has no authentication, so a non-loopback bind is
// reachable from other hosts unless the port is only published on loopback.
//
// A bind is loopback only when its host is a loopback IP literal or
// "localhost". An empty host, an unspecified address, any other IP, and any
// other hostname are non-loopback. ok is false when there is nothing to say.
func BindNotice(addr string, publishHost netip.Addr) (n Notice, ok bool) {
	if isLoopbackHost(addr) {
		return Notice{}, false
	}
	if publishHost.IsValid() && publishHost.Unmap().IsLoopback() {
		return Notice{
			Level:   slog.LevelInfo,
			Message: "HTTP server binds a non-loopback address and relies on PAPERCUTS_PUBLISH_HOST publishing it on loopback only",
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
