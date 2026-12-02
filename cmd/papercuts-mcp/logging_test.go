package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
)

func TestNewLogger(t *testing.T) {
	t.Run("json is one object per line", func(t *testing.T) {
		var buf bytes.Buffer
		log := newLogger(&buf, &config.Config{LogLevel: slog.LevelInfo, LogFormat: config.LogFormatJSON})
		log.Info("first", "k", "v")
		log.Warn("second\nwith a newline")
		lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
		if len(lines) != 2 {
			t.Fatalf("got %d lines, want 2: %q", len(lines), buf.String())
		}
		for _, l := range lines {
			var m map[string]any
			if err := json.Unmarshal([]byte(l), &m); err != nil {
				t.Errorf("line %q is not a JSON object: %v", l, err)
			}
		}
	})

	t.Run("text", func(t *testing.T) {
		var buf bytes.Buffer
		newLogger(&buf, &config.Config{LogLevel: slog.LevelInfo, LogFormat: config.LogFormatText}).Info("hello")
		if !strings.HasPrefix(buf.String(), "time=") || !strings.Contains(buf.String(), "msg=hello") {
			t.Errorf("text output = %q", buf.String())
		}
	})

	t.Run("warn suppresses info", func(t *testing.T) {
		var buf bytes.Buffer
		log := newLogger(&buf, &config.Config{LogLevel: slog.LevelWarn, LogFormat: config.LogFormatJSON})
		log.Info("hidden")
		log.Debug("hidden")
		log.Warn("shown")
		if strings.Contains(buf.String(), "hidden") || !strings.Contains(buf.String(), "shown") {
			t.Errorf("output = %q", buf.String())
		}
	})
}
