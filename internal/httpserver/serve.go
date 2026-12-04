package httpserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"
)

// ErrDrainTimeout is wrapped by Serve's error when requests were still in
// flight when the drain timeout ran out.
var ErrDrainTimeout = errors.New("in-flight requests did not finish before the drain timeout")

// readHeaderTimeout bounds how long a client may take to send its request
// headers, and idleTimeout how long a keep-alive connection may sit between
// requests. There is no read or write timeout: event streams stay open for as
// long as a request runs.
const (
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 120 * time.Second
)

// Serve serves h on ln until ctx is done, then shuts down
// (docs/design/mvp.md § 3.2): it stops accepting connections and waits up to
// drain for in-flight requests to finish. It returns nil after a complete
// drain. When the timeout runs out it cancels the remaining requests'
// contexts, which NewHandler's handler passes on to the MCP handlers it is
// running, closes their connections, and returns an error wrapping
// ErrDrainTimeout. If the server fails before ctx is done, it returns that
// error. Serve closes ln.
func Serve(ctx context.Context, ln net.Listener, h http.Handler, drain time.Duration) error {
	base, cancelBase := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelBase()
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		BaseContext:       func(net.Listener) context.Context { return base },
	}
	var serveErr error
	stopped := make(chan struct{})
	go func() {
		serveErr = srv.Serve(ln)
		close(stopped)
	}()

	select {
	case <-stopped:
		return serveErr
	case <-ctx.Done():
	}

	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), drain)
	defer cancel()
	err := srv.Shutdown(sctx)
	<-stopped // Serve returns http.ErrServerClosed as soon as Shutdown closes the listener.
	if err != nil {
		cancelBase()
		_ = srv.Close()
		return fmt.Errorf("%w (%s)", ErrDrainTimeout, drain)
	}
	return nil
}
