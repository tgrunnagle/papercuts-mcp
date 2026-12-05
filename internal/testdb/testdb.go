//go:build integration

// Package testdb gives integration tests a fresh Postgres database with
// pgvector and pg_trgm (docs/design/mvp.md § 11). It is compiled only with the
// integration build tag: run the suite with task test:integration.
//
// One container is started per test package, on first use, and each call
// creates its own database in it, so tests do not see each other's rows.
// testcontainers' reaper removes the container when the test binary exits.
// The image is the postgres service's in deploy/docker-compose.yml, the one
// production runs.
package testdb

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/tgrunnagle/papercuts-mcp/internal/deployfiles"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
)

const (
	user     = "papercuts"
	password = "papercuts"
	adminDB  = "postgres"
)

var (
	once     sync.Once
	image    string // the postgres service's image in deploy/docker-compose.yml
	adminURL *url.URL
	startErr error
	seq      atomic.Int64
)

// start runs the package's container once. testcontainers panics on some
// Docker discovery failures; that is reported like any other start error.
func start() {
	defer func() {
		if r := recover(); r != nil {
			startErr = fmt.Errorf("%v", r)
		}
	}()
	// The image production runs, read from the compose file, so a bump there
	// (by hand or by Dependabot) changes the image the tests run. There is no
	// fallback: without the file or the key the tests fail.
	img, err := deployfiles.PostgresImage()
	if err != nil {
		startErr = err
		return
	}
	image = img
	if err := defaultDockerHost(); err != nil {
		startErr = err
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	c, err := postgres.Run(ctx, image,
		postgres.WithDatabase(adminDB),
		postgres.WithUsername(user),
		postgres.WithPassword(password),
		postgres.BasicWaitStrategies(),
	)
	if err != nil {
		startErr = err
		return
	}
	s, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		startErr = err
		return
	}
	adminURL, startErr = url.Parse(s)
}

// windowsDockerHost is Docker's default named pipe on Windows, the host
// testcontainers finds on its own when the pipe is free.
const windowsDockerHost = "npipe:////./pipe/docker_engine"

// defaultDockerHost sets DOCKER_HOST to windowsDockerHost on Windows when it
// is unset. Without it, testcontainers-go finds the pipe with os.Stat, which
// fails while every pipe instance is busy, as it is when go test runs several
// packages at once. It then reports only its last fallback, "rootless Docker
// is not supported on Windows". With DOCKER_HOST set it connects through a
// Docker client, which waits for a free instance. A DOCKER_HOST the caller
// set is kept.
func defaultDockerHost() error {
	if runtime.GOOS != "windows" || os.Getenv("DOCKER_HOST") != "" {
		return nil
	}
	return os.Setenv("DOCKER_HOST", windowsDockerHost)
}

// EmptyURL creates a new, empty database and returns its connection URL. The
// database is dropped when the test ends. Without a reachable Docker daemon
// the test fails; it is never skipped.
func EmptyURL(t testing.TB) string {
	t.Helper()
	once.Do(start)
	if startErr != nil {
		if image == "" {
			t.Fatalf("testdb: cannot choose the postgres image: %v", startErr)
		}
		t.Fatalf("testdb: cannot start the %s container; integration tests need a reachable Docker daemon (DOCKER_HOST=%q): %v",
			image, os.Getenv("DOCKER_HOST"), startErr)
	}
	name := fmt.Sprintf("test_%d_%d", os.Getpid(), seq.Add(1))
	admin := func(stmt string) error {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		db, err := sql.Open("pgx", adminURL.String())
		if err != nil {
			return err
		}
		defer func() { _ = db.Close() }()
		_, err = db.ExecContext(ctx, stmt)
		return err
	}
	if err := admin("CREATE DATABASE " + name); err != nil {
		t.Fatalf("testdb: create database: %v", err)
	}
	t.Cleanup(func() {
		if err := admin("DROP DATABASE " + name + " WITH (FORCE)"); err != nil {
			t.Errorf("testdb: drop database %s: %v", name, err)
		}
	})
	u := *adminURL
	u.Path = "/" + name
	return u.String()
}

// Empty creates a new, empty database and returns a pool on it, closed when
// the test ends.
func Empty(t testing.TB) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), EmptyURL(t))
	if err != nil {
		t.Fatalf("testdb: open pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// New creates a new database, applies the production migrations with opts,
// and returns a pool on it, closed when the test ends. A zero
// EmbeddingDimensions defaults to 768, the EMBEDDING_DIMENSIONS default.
func New(t testing.TB, opts migrations.Options) *pgxpool.Pool {
	t.Helper()
	if opts.EmbeddingDimensions == 0 {
		opts.EmbeddingDimensions = 768
	}
	pool := Empty(t)
	db := stdlib.OpenDBFromPool(pool)
	defer func() { _ = db.Close() }()
	r, err := migrations.New(db, migrations.Embedded(), opts)
	if err != nil {
		t.Fatalf("testdb: %v", err)
	}
	if _, err := r.Up(context.Background()); err != nil {
		t.Fatalf("testdb: migrate: %v", err)
	}
	return pool
}
