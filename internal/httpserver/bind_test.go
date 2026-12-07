package httpserver

import (
	"log/slog"
	"net/netip"
	"strings"
	"testing"
)

func TestBindNotice(t *testing.T) {
	none, warn, info := "none", "warn", "info"
	unset := netip.Addr{}
	cases := []struct {
		addr    string
		publish netip.Addr
		want    string
	}{
		{"127.0.0.1:8080", unset, none},
		{"127.0.0.2:8080", unset, none},
		{"[::1]:8080", unset, none},
		{"localhost:8080", unset, none},
		{"LOCALHOST:8080", unset, none},
		{"127.0.0.1:8080", netip.MustParseAddr("0.0.0.0"), none},

		{"0.0.0.0:8080", unset, warn},
		{":8080", unset, warn},
		{"[::]:8080", unset, warn},
		{"192.168.1.5:8080", unset, warn},
		{"myhost:8080", unset, warn},
		{"0.0.0.0:8080", netip.MustParseAddr("0.0.0.0"), warn},
		{":8080", netip.MustParseAddr("0.0.0.0"), warn},
		{"[::]:8080", netip.MustParseAddr("0.0.0.0"), warn},
		{"192.168.1.5:8080", netip.MustParseAddr("0.0.0.0"), warn},
		{"myhost:8080", netip.MustParseAddr("0.0.0.0"), warn},
		{"0.0.0.0:8080", netip.MustParseAddr("192.168.1.5"), warn},
		// An address SplitHostPort rejects is not treated as loopback.
		{"8080", unset, warn},
		{"8080", netip.MustParseAddr("127.0.0.1"), info},

		{"0.0.0.0:8080", netip.MustParseAddr("127.0.0.1"), info},
		{"0.0.0.0:8080", netip.MustParseAddr("::1"), info},
		{"0.0.0.0:8080", netip.MustParseAddr("127.1.2.3"), info},
		{"[::]:8080", netip.MustParseAddr("127.0.0.1"), info},
	}
	for _, tc := range cases {
		n, ok := BindNotice(tc.addr, tc.publish, false)
		got := none
		if ok {
			switch n.Level {
			case slog.LevelWarn:
				got = warn
			case slog.LevelInfo:
				got = info
			default:
				got = n.Level.String()
			}
			if n.Message == "" {
				t.Errorf("BindNotice(%q, %v) has an empty message", tc.addr, tc.publish)
			}
		}
		if got != tc.want {
			t.Errorf("BindNotice(%q, publish %v) = %s, want %s", tc.addr, tc.publish, got, tc.want)
		}
	}
}

// TestBindNoticeAuth covers AC5.1: with auth enabled a non-loopback bind
// still warns, naming TLS termination, unless the port is published on
// loopback only, which keeps the info line.
func TestBindNoticeAuth(t *testing.T) {
	n, ok := BindNotice("0.0.0.0:8080", netip.Addr{}, true)
	if !ok || n.Level != slog.LevelWarn || !strings.Contains(n.Message, "TLS-terminating proxy") ||
		strings.Contains(n.Message, "no authentication") {
		t.Errorf("auth enabled, publish host unset: %+v, %v; want a warning naming TLS termination", n, ok)
	}
	loopback := netip.MustParseAddr("127.0.0.1")
	want, _ := BindNotice("0.0.0.0:8080", loopback, false)
	n, ok = BindNotice("0.0.0.0:8080", loopback, true)
	if !ok || n != want || n.Level != slog.LevelInfo {
		t.Errorf("auth enabled, published on loopback: %+v, %v; want the loopback info line %+v", n, ok, want)
	}
	if _, ok := BindNotice("127.0.0.1:8080", netip.Addr{}, true); ok {
		t.Error("auth enabled, loopback bind: got a notice, want none")
	}
}
