package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
)

// healthcheckTimeout bounds the whole GET /healthz, connect included. The
// image's HEALTHCHECK timeout is longer, so a slow server is reported by this
// command, with a message, rather than killed by Docker. A test seam.
var healthcheckTimeout = 3 * time.Second

// healthcheck sends GET /healthz to the local server and exits 0 on a 200
// (docs/design/mvp.md § 8.1, § 10). It is the image's HEALTHCHECK command,
// because the distroless runtime has no curl. It reads only
// PAPERCUTS_HTTP_ADDR, so a container whose other variables are invalid is
// still probed. It prints nothing on success and one line to stderr on
// failure; every failure exits exitError, never 2, which Docker reserves. A
// usage error (a stray argument, an unknown flag) is a failure too; -h exits 0.
func healthcheck(args []string, lookup env, stderr io.Writer) int {
	if code, ok := parseFlags(newFlagSet("healthcheck", stderr), args, 0); !ok {
		if code == exitUsage {
			return exitError
		}
		return code
	}
	addr, err := config.LoadHTTPAddr(lookup)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "papercuts-mcp: invalid configuration: %v\n", err)
		return exitError
	}
	u := healthzURL(addr)
	if err := getHealthz(u); err != nil {
		_, _ = fmt.Fprintf(stderr, "papercuts-mcp: healthcheck: GET %s: %v\n", u, err)
		return exitError
	}
	return exitOK
}

// healthzURL is the /healthz URL of a server bound to addr, a valid
// PAPERCUTS_HTTP_ADDR. An empty or unspecified host (":8080", "0.0.0.0",
// "[::]") binds every interface, loopback included, so the probe dials
// 127.0.0.1; any other host is dialed as given.
func healthzURL(addr string) string {
	host, port, _ := net.SplitHostPort(addr)
	if ip, err := netip.ParseAddr(host); host == "" || (err == nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return (&url.URL{Scheme: "http", Host: net.JoinHostPort(host, port), Path: "/healthz"}).String()
}

// getHealthz sends one GET to u within healthcheckTimeout and returns an error
// unless the response is 200. Proxy variables are ignored: the server is
// local.
func getHealthz(u string) error {
	ctx, cancel := context.WithTimeout(context.Background(), healthcheckTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		// url.Error repeats the method and URL the caller already prints.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("no response within %s", healthcheckTimeout)
		}
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d, want 200", resp.StatusCode)
	}
	return nil
}
