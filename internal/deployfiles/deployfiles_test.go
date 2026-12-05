package deployfiles

import (
	"os"
	"path/filepath"
	"strings"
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

func TestPostgresImageComesFromCompose(t *testing.T) {
	// The repository's compose file: the pinned pgvector image.
	img, err := PostgresImage()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(img, "pgvector/pgvector:") {
		t.Errorf("PostgresImage() = %q, want the pgvector/pgvector image deploy/docker-compose.yml pins", img)
	}

	// Whatever string the postgres service holds comes back unchanged.
	for _, want := range []string{
		"pgvector/pgvector:0.9.0-pg18",
		"registry.example:5000/pgvector/pgvector:0.8.4-pg17@sha256:" + strings.Repeat("ab", 32),
	} {
		compose := "name: x\nservices:\n  postgres:\n    image: " + want +
			"\n    environment:\n      POSTGRES_DB: x\n  papercuts:\n    build: .\n"
		got, err := ServiceImage(writeFiles(t, map[string]string{ComposeFile: compose}), "postgres")
		if err != nil || got != want {
			t.Errorf("ServiceImage = %q, %v; want %q", got, err, want)
		}
	}
}

func TestPostgresImageMissingIsAnError(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"no compose file":   {},
		"no postgres":       {ComposeFile: "services:\n  papercuts:\n    image: x:1\n"},
		"no image key":      {ComposeFile: "services:\n  postgres:\n    environment:\n      A: b\n"},
		"empty image":       {ComposeFile: "services:\n  postgres:\n    image: \"\"\n"},
		"not a compose map": {ComposeFile: "services: [postgres]\n"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ServiceImage(writeFiles(t, files), "postgres")
			if err == nil || got != "" {
				t.Fatalf("ServiceImage = %q, %v; want an error and no image", got, err)
			}
			if !strings.Contains(err.Error(), ComposeFile) {
				t.Errorf("error %q does not name %s", err, ComposeFile)
			}
		})
	}
}
