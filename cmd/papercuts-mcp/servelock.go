package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

const (
	// serveLockPingInterval is how often serve pings the serve lock's
	// connection (docs/design/mvp.md § 6.4).
	serveLockPingInterval = 30 * time.Second
	// serveLockPingTimeout bounds one ping, so a connection that hangs
	// counts as lost.
	serveLockPingTimeout = 10 * time.Second
	// serveLockReleaseTimeout bounds the unlock and close at shutdown.
	serveLockReleaseTimeout = 5 * time.Second
	// serveLockAppName is the application_name of the serve lock's
	// connection.
	serveLockAppName = "papercuts-mcp serve lock"
)

// serveLockTicker returns the channel that times the serve lock's pings and
// the function that stops it. Tests replace it to send ticks themselves.
var serveLockTicker = func() (<-chan time.Time, func()) {
	t := time.NewTicker(serveLockPingInterval)
	return t.C, t.Stop
}

// errMaintenanceRunning is returned when the serve key is held exclusively.
var errMaintenanceRunning = errors.New("reembed or reindex is running against this database (it holds the serve lock exclusively); start serve again after it finishes")

// serveLock is serve's hold on the serve key (docs/design/mvp.md § 6.4): a
// shared session advisory lock on a dedicated connection outside the pool,
// pinged every serveLockPingInterval. When a ping fails it reconnects and
// takes the lock again; when that fails, Lost is closed and serve shuts
// down.
type serveLock struct {
	cfg *config.Config
	log *slog.Logger
	// ctx is cancelled by release, which stops watch.
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{} // closed when watch returns
	lost   chan struct{} // closed when the lock could not be taken again
	// conn is owned by watch until done is closed; it is nil after a failed
	// re-acquire. err is set before lost is closed.
	conn *pgx.Conn
	err  error
}

// acquireServeLock opens the dedicated connection, takes the serve key
// shared without waiting, and starts the pings. It returns an error wrapping
// errMaintenanceRunning when reembed or reindex holds the key.
func acquireServeLock(ctx context.Context, cfg *config.Config, log *slog.Logger) (*serveLock, error) {
	conn, err := takeServeLock(ctx, cfg)
	if err != nil {
		return nil, err
	}
	log.InfoContext(ctx, "serve lock acquired")
	lctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	l := &serveLock{
		cfg: cfg, log: log, ctx: lctx, cancel: cancel,
		done: make(chan struct{}), lost: make(chan struct{}), conn: conn,
	}
	tick, stopTick := serveLockTicker()
	go l.watch(tick, stopTick)
	return l, nil
}

// takeServeLock opens a dedicated connection and takes the serve key shared
// on it.
func takeServeLock(ctx context.Context, cfg *config.Config) (*pgx.Conn, error) {
	conn, err := openConn(ctx, cfg, serveLockAppName)
	if err != nil {
		return nil, err
	}
	ok, err := store.TryServeLockShared(ctx, conn)
	if err == nil && !ok {
		err = errMaintenanceRunning
	}
	if err != nil {
		_ = conn.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	return conn, nil
}

// watch pings the connection on every tick until release. On a failed ping
// it reconnects and takes the lock again; when it cannot, it closes lost and
// returns. It logs one warn line per lost connection and one info line per
// re-acquire, and nothing per ping.
func (l *serveLock) watch(tick <-chan time.Time, stopTick func()) {
	defer close(l.done)
	defer stopTick()
	for {
		select {
		case <-l.ctx.Done():
			return
		case <-tick:
		}
		pctx, cancel := context.WithTimeout(l.ctx, serveLockPingTimeout)
		err := l.conn.Ping(pctx)
		cancel()
		if err == nil {
			continue
		}
		if l.ctx.Err() != nil {
			return
		}
		l.log.WarnContext(l.ctx, "serve lock connection lost; reconnecting", slog.String("error", err.Error()))
		cctx, cancel := context.WithTimeout(l.ctx, serveLockReleaseTimeout)
		_ = l.conn.Close(cctx)
		cancel()
		conn, err := takeServeLock(l.ctx, l.cfg)
		if err != nil {
			l.conn = nil
			if l.ctx.Err() != nil {
				return
			}
			l.err = fmt.Errorf("lost the serve lock and could not take it again: %w", err)
			l.log.ErrorContext(l.ctx, "could not take the serve lock again; shutting down", slog.String("error", err.Error()))
			close(l.lost)
			return
		}
		l.conn = conn
		l.log.InfoContext(l.ctx, "serve lock re-acquired")
	}
}

// Lost is closed when the lock was lost and could not be taken again; Err
// then says why.
func (l *serveLock) Lost() <-chan struct{} { return l.lost }

// Err is the reason the lock was lost, once Lost is closed, or nil.
func (l *serveLock) Err() error {
	select {
	case <-l.lost:
		return l.err
	default:
		return nil
	}
}

// release stops the pings, frees the lock, and closes the connection. It is
// serve's last shutdown step.
func (l *serveLock) release(ctx context.Context) {
	l.cancel()
	<-l.done
	if l.conn == nil {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), serveLockReleaseTimeout)
	defer cancel()
	// Closing the connection frees the lock too; the explicit unlock makes
	// the release not depend on when the server notices the close.
	_, _ = l.conn.Exec(rctx, "SELECT pg_advisory_unlock_shared($1)", store.ServeLockKey)
	_ = l.conn.Close(rctx)
	l.log.InfoContext(ctx, "serve lock released")
}
