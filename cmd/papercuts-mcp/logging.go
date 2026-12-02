package main

import (
	"io"
	"log/slog"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
)

// newLogger builds the process logger from PAPERCUTS_LOG_LEVEL and
// PAPERCUTS_LOG_FORMAT, writing to w, which is the process stderr outside
// tests.
func newLogger(w io.Writer, cfg *config.Config) *slog.Logger {
	opts := &slog.HandlerOptions{Level: cfg.LogLevel}
	if cfg.LogFormat == config.LogFormatText {
		return slog.New(slog.NewTextHandler(w, opts))
	}
	return slog.New(slog.NewJSONHandler(w, opts))
}
