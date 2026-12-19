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
// build stage's Go must equal go.mod's go directive, patch release included.
// The official golang image sets GOTOOLCHAIN=local, so a go directive ahead
// of it fails the image build; and task vulncheck scans the standard library
// of go.mod's version, so an image ahead of it ships one the scan never saw.
func TestDockerfileGoVersionMatchesGoMod(t *testing.T) {
	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	image, goMod, err := goVersions(root)
	if err != nil {
		t.Fatal(err)
	}
	if !sameVersion(image, goMod) {
		t.Errorf("%s builds with Go %s but go.mod says go %s: set both to the same version (the golang image by tag and digest), since GOTOOLCHAIN=local refuses a newer go directive and task vulncheck scans only go.mod's version", dockerfile, image, goMod)
	}
}

func TestGoVersions(t *testing.T) {
	for _, tc := range []struct {
		name, dockerfile, goMod string
		wantImage, wantMod      string
		wantErr                 bool
	}{
		{"patch versions", "FROM golang:1.27.4@sha256:abc AS build\n", "module m\n\ngo 1.27.0\n", "1.27.4", "1.27.0", false},
		{"platform flag", "FROM --platform=$BUILDPLATFORM golang:1.27.4@sha256:abc AS build\n", "module m\n\ngo 1.27\n", "1.27.4", "1.27", false},
		{"minor only", "FROM golang:1.28 AS build\n", "module m\n\ngo 1.27\n", "1.28", "1.27", false},
		{"variant tag", "FROM golang:1.27.4-alpine AS build\n", "module m\ngo 1.27\n", "1.27.4", "1.27", false},
		{"lowercase from", "from golang:1.27.4 as build\n", "module m\ngo 1.27\n", "1.27.4", "1.27", false},
		{"no golang stage", "FROM alpine:3\n", "module m\ngo 1.27\n", "", "", true},
		{"no go directive", "FROM golang:1.27.4 AS build\n", "module m\n", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := writeFiles(t, map[string]string{dockerfile: tc.dockerfile, "go.mod": tc.goMod})
			d, m, err := goVersions(root)
			if (err != nil) != tc.wantErr || d != tc.wantImage || m != tc.wantMod {
				t.Errorf("goVersions = %q, %q, %v; want %q, %q, error %v", d, m, err, tc.wantImage, tc.wantMod, tc.wantErr)
			}
		})
	}
}

func TestSameVersion(t *testing.T) {
	for _, tc := range []struct {
		image, goMod string
		want         bool
	}{
		{"1.27.4", "1.27.4", true},
		{"1.27", "1.27.0", true},
		{"1.27.0", "1.27", true},
		{"1.27.4", "1.27", false},
		{"1.27.5", "1.27.4", false},
		{"1.27.4", "1.27.5", false},
		{"1.28.0", "1.27.0", false},
		{"2.0.0", "1.0.0", false},
	} {
		if got := sameVersion(tc.image, tc.goMod); got != tc.want {
			t.Errorf("sameVersion(%q, %q) = %v, want %v", tc.image, tc.goMod, got, tc.want)
		}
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
		got, err := serviceImage(writeFiles(t, map[string]string{composeFile: compose}), "postgres")
		if err != nil || got != want {
			t.Errorf("serviceImage = %q, %v; want %q", got, err, want)
		}
	}
}

func TestPostgresImageMissingIsAnError(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"no compose file":   {},
		"no postgres":       {composeFile: "services:\n  papercuts:\n    image: x:1\n"},
		"no image key":      {composeFile: "services:\n  postgres:\n    environment:\n      A: b\n"},
		"empty image":       {composeFile: "services:\n  postgres:\n    image: \"\"\n"},
		"not a compose map": {composeFile: "services: [postgres]\n"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := serviceImage(writeFiles(t, files), "postgres")
			if err == nil || got != "" {
				t.Fatalf("serviceImage = %q, %v; want an error and no image", got, err)
			}
			if !strings.Contains(err.Error(), composeFile) {
				t.Errorf("error %q does not name %s", err, composeFile)
			}
		})
	}
}
