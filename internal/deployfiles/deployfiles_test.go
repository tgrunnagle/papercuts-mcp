package deployfiles

import (
	"os"
	"path/filepath"
	"testing"
)

// writeFiles creates a temporary module root holding files, keyed by path
// relative to the root.
func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestDockerfileGoVersionMatchesGoMod checks the repository's own files: the
// official golang image sets GOTOOLCHAIN=local, so a go directive ahead of
// the build stage's Go fails the image build.
func TestDockerfileGoVersionMatchesGoMod(t *testing.T) {
	root, err := ModuleRoot()
	if err != nil {
		t.Fatal(err)
	}
	dockerfile, goMod, err := GoMinorVersions(root)
	if err != nil {
		t.Fatal(err)
	}
	if dockerfile != goMod {
		t.Errorf("%s builds with Go %s but go.mod says go %s: change the golang image (tag and digest) and go.mod together", Dockerfile, dockerfile, goMod)
	}
}

func TestGoMinorVersions(t *testing.T) {
	for _, tc := range []struct {
		name, dockerfile, goMod string
		wantDocker, wantMod     string
		wantErr                 bool
	}{
		{"patch versions", "FROM golang:1.27.4@sha256:abc AS build\n", "module m\n\ngo 1.27.0\n", "1.27", "1.27", false},
		{"minor only", "FROM golang:1.28 AS build\n", "module m\n\ngo 1.27\n", "1.28", "1.27", false},
		{"variant tag", "FROM golang:1.27.4-alpine AS build\n", "module m\ngo 1.27\n", "1.27", "1.27", false},
		{"no golang stage", "FROM alpine:3\n", "module m\ngo 1.27\n", "", "", true},
		{"no go directive", "FROM golang:1.27.4 AS build\n", "module m\n", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := writeFiles(t, map[string]string{Dockerfile: tc.dockerfile, "go.mod": tc.goMod})
			d, m, err := GoMinorVersions(root)
			if (err != nil) != tc.wantErr || d != tc.wantDocker || m != tc.wantMod {
				t.Errorf("GoMinorVersions = %q, %q, %v; want %q, %q, error %v", d, m, err, tc.wantDocker, tc.wantMod, tc.wantErr)
			}
		})
	}
}
