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

	"go.yaml.in/yaml/v3"
)

// Paths of the deployment files, relative to the module root.
const (
	ComposeFile = "deploy/docker-compose.yml"
	Dockerfile  = "deploy/Dockerfile"
)

// ModuleRoot returns the nearest directory at or above the working directory
// that contains go.mod.
func ModuleRoot() (string, error) {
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
	// dockerfileGo matches the build stage's base image, golang:<x.y.z>.
	dockerfileGo = regexp.MustCompile(`(?m)^FROM\s+golang:(\d+\.\d+)(?:\.\d+)?[@\s-]`)
	// goModGo matches the go directive, go <x.y> or go <x.y.z>.
	goModGo = regexp.MustCompile(`(?m)^go\s+(\d+\.\d+)(?:\.\d+)?\s*$`)
)

// GoMinorVersions returns the Go minor version ("1.27") of the Dockerfile's
// golang build stage and of go.mod's go directive, both under root.
func GoMinorVersions(root string) (dockerfile, goMod string, err error) {
	dockerfile, err = firstMatch(root, Dockerfile, dockerfileGo, "a FROM golang:<version> line")
	if err != nil {
		return "", "", err
	}
	goMod, err = firstMatch(root, "go.mod", goModGo, "a go directive")
	if err != nil {
		return "", "", err
	}
	return dockerfile, goMod, nil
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
	root, err := ModuleRoot()
	if err != nil {
		return "", fmt.Errorf("cannot find %s: %w", ComposeFile, err)
	}
	return ServiceImage(root, "postgres")
}

// ServiceImage returns the image: of service in root's deploy/docker-compose.yml.
func ServiceImage(root, service string) (string, error) {
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(ComposeFile)))
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %w", ComposeFile, err)
	}
	var f struct {
		Services map[string]struct {
			Image string `yaml:"image"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(b, &f); err != nil {
		return "", fmt.Errorf("cannot parse %s: %w", ComposeFile, err)
	}
	s, ok := f.Services[service]
	if !ok {
		return "", fmt.Errorf("%s has no %s service", ComposeFile, service)
	}
	if s.Image == "" {
		return "", fmt.Errorf("%s: the %s service has no image", ComposeFile, service)
	}
	return s.Image, nil
}
