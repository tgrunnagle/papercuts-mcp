package main

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
)

// closedPort returns a loopback port nothing listens on.
func closedPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

func TestUnreachableDatabaseError(t *testing.T) {
	const password = "hunter2-s3cret"
	urls := map[string]string{
		"url":           fmt.Sprintf("postgres://papercuts:%s@127.0.0.1:%d/papercuts", password, closedPort(t)),
		"keyword/value": fmt.Sprintf("host=127.0.0.1 port=%d user=papercuts password=%s dbname=papercuts", closedPort(t), password),
		"query":         fmt.Sprintf("postgres://papercuts@127.0.0.1:%d/papercuts?password=%s", closedPort(t), password),
	}
	for form, dbURL := range urls {
		for _, cmd := range []string{"migrate up", "migrate down", "migrate status", "reindex"} {
			code, stdout, stderr := runWith(strings.Fields(cmd), map[string]string{"PAPERCUTS_DATABASE_URL": dbURL})
			if code != 1 {
				t.Errorf("%s, %s: exit %d, want 1", form, cmd, code)
			}
			if !strings.Contains(stderr, cmd+": cannot connect to the database") || !strings.Contains(stderr, "127.0.0.1") {
				t.Errorf("%s, %s: stderr %q; want a connection failure naming the host", form, cmd, stderr)
			}
			if strings.Contains(stderr+stdout, password) {
				t.Errorf("%s, %s: output reveals the password: %q", form, cmd, stderr)
			}
		}
	}
}

func TestConnectErrorRedactsSecrets(t *testing.T) {
	err := connectError("postgres://u:xxxxx@h/db",
		errors.New("failed to connect to `user=u password=pw123 database=db`: dial error"), "pw123", "")
	got := err.Error()
	if strings.Contains(got, "pw123") {
		t.Errorf("error reveals the password: %q", got)
	}
	want := "cannot connect to the database at postgres://u:xxxxx@h/db: failed to connect to `user=u password=xxxxx database=db`: dial error"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
