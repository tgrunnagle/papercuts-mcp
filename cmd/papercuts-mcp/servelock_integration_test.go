//go:build integration

package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

// lockHolder is a session holding an advisory lock on the serve key.
type lockHolder struct {
	pid     int32
	mode    string // ShareLock or ExclusiveLock
	appName string
}

// connect opens a connection to url, closed when the test ends.
func connect(t *testing.T, url string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// serveLockHolders lists the sessions that hold the serve key, granted, in
// the database at url, other than the caller's.
func serveLockHolders(t *testing.T, url string) []lockHolder {
	t.Helper()
	conn := connect(t, url)
	// A bigint advisory key is split into classid (high half) and objid (low
	// half), with objsubid 1.
	rows, err := conn.Query(context.Background(), `
		SELECT l.pid, l.mode, coalesce(a.application_name, '')
		FROM pg_locks l LEFT JOIN pg_stat_activity a ON a.pid = l.pid
		WHERE l.locktype = 'advisory' AND l.granted AND l.objsubid = 1
		  AND l.database = (SELECT oid FROM pg_database WHERE datname = current_database())
		  AND l.classid = ($1::bigint >> 32)::oid AND l.objid = ($1::bigint & 4294967295)::oid
		  AND l.pid <> pg_backend_pid()
		ORDER BY l.pid`, store.ServeLockKey)
	if err != nil {
		t.Fatal(err)
	}
	hs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (lockHolder, error) {
		var h lockHolder
		return h, r.Scan(&h.pid, &h.mode, &h.appName)
	})
	if err != nil {
		t.Fatal(err)
	}
	return hs
}

// oneSharedHolder fails the test unless exactly one serve lock connection
// holds the key shared, and returns it.
func oneSharedHolder(t *testing.T, url string) lockHolder {
	t.Helper()
	hs := serveLockHolders(t, url)
	if len(hs) != 1 || hs[0].mode != "ShareLock" || hs[0].appName != serveLockAppName {
		t.Fatalf("serve key holders %+v; want one ShareLock held by %q", hs, serveLockAppName)
	}
	return hs[0]
}

// useServeLockTicks makes the serve lock ping on each value the test sends
// on the returned channel, instead of every serveLockPingInterval. A send
// returns once the lock's watcher has received the tick.
func useServeLockTicks(t *testing.T) chan<- time.Time {
	t.Helper()
	ticks := make(chan time.Time)
	old := serveLockTicker
	serveLockTicker = func() (<-chan time.Time, func()) { return ticks, func() {} }
	t.Cleanup(func() { serveLockTicker = old })
	return ticks
}

// terminate ends the backend pid and waits for it to exit.
func terminate(t *testing.T, url string, pid int32) {
	t.Helper()
	var ok bool
	if err := connect(t, url).QueryRow(context.Background(), "SELECT pg_terminate_backend($1, 10000)", pid).Scan(&ok); err != nil || !ok {
		t.Fatalf("terminate backend %d: %v, %v", pid, ok, err)
	}
}

// TestServeHoldsSharedSessionLock covers AC2.1.
func TestServeHoldsSharedSessionLock(t *testing.T) {
	r := startServe(t, 30*time.Second)
	h := oneSharedHolder(t, r.dbURL)
	// A connection of serve's own pool is a different backend, and it is not
	// the one named for the lock.
	c, err := r.pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var pid int32
	var app string
	err = c.QueryRow(context.Background(), "SELECT pg_backend_pid(), current_setting('application_name')").Scan(&pid, &app)
	c.Release()
	if err != nil {
		t.Fatal(err)
	}
	if pid == h.pid || app == serveLockAppName {
		t.Errorf("serve's pool connection (pid %d, application_name %q) is the lock holder (pid %d)", pid, app, h.pid)
	}
	if log := r.stderr.String(); strings.Count(log, "serve lock acquired") != 1 {
		t.Errorf("want one info line for the lock:\n%s", log)
	}
	r.signal()
	if code := r.wait(t); code != 0 {
		t.Errorf("serve exited %d: %s", code, r.stderr.String())
	}
}

// TestTwoServesShareLock covers AC2.2.
func TestTwoServesShareLock(t *testing.T) {
	url := testdb.EmptyURL(t)
	sigCtx, trigger := context.WithCancel(context.Background())
	addrs := make(chan net.Addr, 2)
	oldSignal, oldListen, oldListening, oldNew := shutdownSignal, listen, listening, newMCPServer
	t.Cleanup(func() {
		trigger()
		shutdownSignal, listen, listening, newMCPServer = oldSignal, oldListen, oldListening, oldNew
	})
	shutdownSignal = func(context.Context) (context.Context, context.CancelFunc) { return sigCtx, func() {} }
	listen = func(string, string) (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") }
	listening = func(a net.Addr) { addrs <- a }
	newMCPServer = func(v string, _ *config.Config, _ *pgxpool.Pool, _ *slog.Logger) (*mcp.Server, error) {
		return mcpserver.New(v, mcpserver.Options{}), nil
	}

	exits := make(chan int, 2)
	logs := [2]*syncBuffer{{}, {}}
	for i := range 2 {
		kv := map[string]string{"PAPERCUTS_DATABASE_URL": url, "EMBEDDING_ENABLED": "false"}
		go func() { exits <- run([]string{"serve"}, lookupOf(kv), io.Discard, logs[i]) }()
	}
	for range 2 {
		select {
		case <-addrs:
		case code := <-exits:
			t.Fatalf("a serve exited %d before listening:\n%s\n%s", code, logs[0], logs[1])
		case <-time.After(time.Minute):
			t.Fatal("the two serves did not both start listening")
		}
	}
	hs := serveLockHolders(t, url)
	if len(hs) != 2 || hs[0].pid == hs[1].pid || hs[0].mode != "ShareLock" || hs[1].mode != "ShareLock" {
		t.Errorf("serve key holders %+v; want two ShareLocks on distinct backends", hs)
	}
	trigger()
	for range 2 {
		if code := <-exits; code != 0 {
			t.Errorf("a serve exited %d:\n%s\n%s", code, logs[0], logs[1])
		}
	}
}

// TestServeReacquiresLock covers AC2.3.
func TestServeReacquiresLock(t *testing.T) {
	ticks := useServeLockTicks(t)
	r := startServe(t, 30*time.Second)
	old := oneSharedHolder(t, r.dbURL)
	terminate(t, r.dbURL, old.pid)
	ticks <- time.Now()

	deadline := time.Now().Add(30 * time.Second)
	for {
		hs := serveLockHolders(t, r.dbURL)
		if len(hs) == 1 && hs[0].pid != old.pid && hs[0].mode == "ShareLock" && hs[0].appName == serveLockAppName {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve did not take the lock again on a new backend: holders %+v\n%s", hs, r.stderr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The watcher takes the first tick only after it has logged the
	// re-acquire and looped back, and the second only after the ping on the
	// new connection has finished, so a failed ping would show below.
	ticks <- time.Now()
	ticks <- time.Now()
	select {
	case code := <-r.exitCode:
		t.Fatalf("serve exited %d after re-acquiring the lock: %s", code, r.stderr.String())
	default:
	}
	resp, err := http.Get("http://" + r.addr + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("/healthz after re-acquiring: %d", resp.StatusCode)
	}
	log := r.stderr.String()
	if strings.Count(log, "serve lock connection lost") != 1 || strings.Count(log, "serve lock re-acquired") != 1 {
		t.Errorf("want one warn line for the lost connection and one info line for the re-acquire:\n%s", log)
	}
	r.signal()
	if code := r.wait(t); code != 0 {
		t.Errorf("serve exited %d: %s", code, r.stderr.String())
	}
}

// TestServeExitsWhenLockTaken covers AC2.4.
func TestServeExitsWhenLockTaken(t *testing.T) {
	ticks := useServeLockTicks(t)
	r := startServe(t, 30*time.Second)
	h := oneSharedHolder(t, r.dbURL)
	terminate(t, r.dbURL, h.pid)
	var granted bool
	if err := connect(t, r.dbURL).QueryRow(context.Background(), "SELECT pg_try_advisory_lock($1)", store.ServeLockKey).Scan(&granted); err != nil || !granted {
		t.Fatalf("take the serve key exclusively: %v, %v", granted, err)
	}
	ticks <- time.Now()
	if code := r.wait(t); code == 0 {
		t.Fatalf("serve exited 0 after losing the serve lock: %s", r.stderr.String())
	}
	log := r.stderr.String()
	if !strings.Contains(log, "could not take the serve lock again") || !strings.Contains(log, "reembed or reindex is running") {
		t.Errorf("want the reason logged:\n%s", log)
	}
	// It left through the normal shutdown path.
	if !strings.Contains(log, "HTTP server drained") || !strings.Contains(log, "database pool closed") {
		t.Errorf("want the drain and the pool close:\n%s", log)
	}
}

// TestServeRefusesDuringMaintenance covers AC2.5.
func TestServeRefusesDuringMaintenance(t *testing.T) {
	url := testdb.EmptyURL(t)
	if _, err := connect(t, url).Exec(context.Background(), "SELECT pg_advisory_lock($1)", store.ServeLockKey); err != nil {
		t.Fatal(err)
	}
	code, stderr, listened := serveUntilListen(t, map[string]string{"PAPERCUTS_DATABASE_URL": url})
	if code == 0 || listened {
		t.Fatalf("serve exited %d, reached the listener %v; want a non-zero exit before listening: %s", code, listened, stderr)
	}
	if !strings.Contains(stderr, "reembed or reindex is running") {
		t.Errorf("stderr %q does not say reembed or reindex is running", stderr)
	}
}

// TestServeReleasesLockOnShutdown covers AC2.6.
func TestServeReleasesLockOnShutdown(t *testing.T) {
	r := startServe(t, 30*time.Second)
	oneSharedHolder(t, r.dbURL)
	r.signal()
	if code := r.wait(t); code != 0 {
		t.Fatalf("serve exited %d: %s", code, r.stderr.String())
	}
	if hs := serveLockHolders(t, r.dbURL); len(hs) != 0 {
		t.Errorf("serve key holders after shutdown: %+v", hs)
	}
	log := r.stderr.String()
	closed, released := strings.Index(log, "database pool closed"), strings.Index(log, "serve lock released")
	if closed < 0 || released < closed {
		t.Errorf("want the lock released after the pool closed:\n%s", log)
	}
}
