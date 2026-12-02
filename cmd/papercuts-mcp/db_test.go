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

func TestMigrateUnreachableDatabaseError(t *testing.T) {
	const password = "hunter2-s3cret"
	urls := map[string]string{
		"url":           fmt.Sprintf("postgres://papercuts:%s@127.0.0.1:%d/papercuts", password, closedPort(t)),
		"keyword/value": fmt.Sprintf("host=127.0.0.1 port=%d user=papercuts password=%s dbname=papercuts", closedPort(t), password),
		"query":         fmt.Sprintf("postgres://papercuts@127.0.0.1:%d/papercuts?password=%s", closedPort(t), password),
	}
	for form, dbURL := range urls {
		for _, dir := range []string{"up", "down", "status"} {
			code, stdout, stderr := runWith([]string{"migrate", dir}, map[string]string{"PAPERCUTS_DATABASE_URL": dbURL})
			if code != 1 {
				t.Errorf("%s, migrate %s: exit %d, want 1", form, dir, code)
			}
			if !strings.Contains(stderr, "migrate "+dir+": cannot connect to the database") || !strings.Contains(stderr, "127.0.0.1") {
				t.Errorf("%s, migrate %s: stderr %q; want a connection failure naming the host", form, dir, stderr)
			}
			if strings.Contains(stderr+stdout, password) {
				t.Errorf("%s, migrate %s: output reveals the password: %q", form, dir, stderr)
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
