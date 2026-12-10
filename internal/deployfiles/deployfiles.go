// Package deployfiles reads pinned versions out of the deployment files in
// deploy/, so tests and helpers use the pins those files hold rather than
// copies of them (docs/design/mvp.md § 10, § 11). It has no build tag, so its
// tests run under task test.
//
// The files are found from the module root, the nearest directory at or above
// the working directory that holds go.mod; go test runs each package in its
// own directory inside the module.
package deployfiles

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Paths of the deployment files, relative to the module root.
const (
	composeFile = "deploy/docker-compose.yml"
	dockerfile  = "deploy/Dockerfile"
)

// moduleRoot returns the nearest directory at or above the working directory
// that contains go.mod.
func moduleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod at or above the working directory")
		}
		dir = parent
	}
}

var (
	// dockerfileGo matches the build stage's base image, golang:<x.y> or
	// golang:<x.y.z>.
	dockerfileGo = regexp.MustCompile(`(?mi)^FROM\s+(?:--\S+\s+)*golang:(\d+\.\d+(?:\.\d+)?)[@\s-]`)
	// goModGo matches the go directive, go <x.y> or go <x.y.z>.
	goModGo = regexp.MustCompile(`(?m)^go\s+(\d+\.\d+(?:\.\d+)?)\s*$`)
)

// goVersions returns the Go version ("1.27.4", or "1.27" when the tag names
// no patch release) of the Dockerfile's golang build stage and of go.mod's go
// directive, both under root.
func goVersions(root string) (image, goMod string, err error) {
	image, err = firstMatch(root, dockerfile, dockerfileGo, "a FROM golang:<version> line")
	if err != nil {
		return "", "", err
	}
	goMod, err = firstMatch(root, "go.mod", goModGo, "a go directive")
	if err != nil {
		return "", "", err
	}
	return image, goMod, nil
}

// versionAtLeast reports whether the Go version a ("1.27.4") is at or above b
// ("1.27"), compared component by component; a missing patch component is 0.
// Both are in the forms goVersions returns.
func versionAtLeast(a, b string) bool {
	pa, pb := versionParts(a), versionParts(b)
	for i := range pa {
		if pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	return true
}

func versionParts(v string) [3]int {
	var p [3]int
	for i, f := range strings.SplitN(v, ".", 3) {
		p[i], _ = strconv.Atoi(f)
	}
	return p
}

func firstMatch(root, rel string, re *regexp.Regexp, what string) (string, error) {
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return "", fmt.Errorf("%s: %w", rel, err)
	}
	m := re.FindSubmatch(b)
	if m == nil {
		return "", fmt.Errorf("%s: no %s", rel, what)
	}
	return string(m[1]), nil
}

// PostgresImage returns the image of the postgres service in the module's
// deploy/docker-compose.yml, exactly as written there. The integration tests
// start that image, so a change to the compose pin, such as a Dependabot
// bump, changes the image they run. There is no fallback image: a missing
// file or key is an error naming the compose file.
func PostgresImage() (string, error) {
	root, err := moduleRoot()
	if err != nil {
		return "", fmt.Errorf("cannot find %s: %w", composeFile, err)
	}
	return serviceImage(root, "postgres")
}

// serviceImage returns the image: of service in root's deploy/docker-compose.yml.
func serviceImage(root, service string) (string, error) {
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(composeFile)))
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %w", composeFile, err)
	}
	var f struct {
		Services map[string]struct {
			Image string `yaml:"image"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(b, &f); err != nil {
		return "", fmt.Errorf("cannot parse %s: %w", composeFile, err)
	}
	s, ok := f.Services[service]
	if !ok {
		return "", fmt.Errorf("%s has no %s service", composeFile, service)
	}
	if s.Image == "" {
		return "", fmt.Errorf("%s: the %s service has no image", composeFile, service)
	}
	return s.Image, nil
}
