package httpserver

import (
	"log/slog"
	"net/netip"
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
		n, ok := BindNotice(tc.addr, tc.publish)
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
