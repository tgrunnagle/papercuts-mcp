//go:build e2e || e2e_vector

package harness

import (
	"context"
	"fmt"
	"net/url"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// dockerTimeout bounds one docker command.
const dockerTimeout = time.Minute

// ComposeProject returns the compose project of the tier's instance: the
// project of the container that publishes PAPERCUTS_E2E_URL's port. It fails
// the test when docker cannot tell.
func (tr Tier) ComposeProject(t testing.TB) string {
	t.Helper()
	u, err := url.Parse(tr.URL(t))
	if err != nil || u.Port() == "" {
		t.Fatalf("PAPERCUTS_E2E_URL %q has no port: %v", tr.URL(t), err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), dockerTimeout)
	defer cancel()
	ps, err := exec.CommandContext(ctx, "docker", "ps", "--filter", "publish="+u.Port(),
		"--format", `{{.Label "com.docker.compose.project"}}`).Output()
	if err != nil {
		t.Fatalf("docker ps for the instance at port %s: %v", u.Port(), err)
	}
	projects := strings.Fields(string(ps))
	if len(projects) != 1 {
		t.Fatalf("docker ps for the instance at port %s: compose projects %v, want one", u.Port(), projects)
	}
	return projects[0]
}

// StopService stops the service of the compose project with docker compose
// -p project stop, leaving the rest of the instance running.
func StopService(project, service string) error {
	return composeService(project, "stop", service)
}

// StartService starts the stopped service of the compose project again with
// docker compose -p project start. Starting a running service does nothing.
func StartService(project, service string) error {
	return composeService(project, "start", service)
}

// composeService runs docker compose -p project <action> service, and returns
// an error holding its output when it fails.
func composeService(project, action, service string) error {
	ctx, cancel := context.WithTimeout(context.Background(), dockerTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "compose", "-p", project, action, service).CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker compose -p %s %s %s: %w: %s", project, action, service, err, out)
	}
	return nil
}
