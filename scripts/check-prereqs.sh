#!/usr/bin/env bash
# Checks the tools this repository needs to build and test, for `task setup`.
#
# It reports every problem it finds, each with a one-line install hint, and
# exits non-zero only when go is missing: build, test, and lint need nothing
# else. Docker problems are warnings, because only the integration and e2e
# tests need Docker; a missing curl is a warning too, because only the deploy
# and e2e targets need it, and so are missing kind, kubectl, and openssl,
# which only task test:e2e:kind needs. Task and bash need no check: this
# script runs under them.
#
# Runs under Git Bash on Windows and bash on macOS and Linux, so it uses only
# bash builtins and flags every platform's tools share.

set -u

errors=0
warnings=0

ok() { printf 'ok:      %s\n' "$1"; }
fail() {
	printf 'error:   %s\n' "$1" >&2
	errors=$((errors + 1))
}
warn() {
	printf 'warning: %s; integration and e2e tests need Docker. %s\n' "$1" "$2" >&2
	warnings=$((warnings + 1))
}

# Minimum Docker Compose version: compose files may use features added in 2.20.
compose_min_major=2
compose_min_minor=20

if go_path=$(command -v go); then
	ok "go: $(go env GOVERSION 2>/dev/null) ($go_path)"
else
	fail "go not found on PATH. Install Go: https://go.dev/doc/install"
fi

if docker_path=$(command -v docker); then
	ok "docker CLI: $docker_path"

	if docker info >/dev/null 2>&1; then
		ok "Docker daemon reachable"
	else
		warn "Docker daemon not reachable" \
			"Start Docker Desktop or the docker service, or check DOCKER_HOST."
	fi

	if compose_version=$(docker compose version --short 2>/dev/null); then
		v=${compose_version#v}
		major=${v%%.*}
		rest=${v#*.}
		minor=${rest%%[!0-9]*}
		case "$major$minor" in
		'' | *[!0-9]*)
			warn "could not read the docker compose version from '$compose_version'" \
				"Install Docker Compose $compose_min_major.$compose_min_minor or later: https://docs.docker.com/compose/install/"
			;;
		*)
			if [ "$major" -gt "$compose_min_major" ] ||
				{ [ "$major" -eq "$compose_min_major" ] && [ "$minor" -ge "$compose_min_minor" ]; }; then
				ok "docker compose $compose_version"
			else
				warn "docker compose $compose_version is older than $compose_min_major.$compose_min_minor" \
					"Update Docker Compose: https://docs.docker.com/compose/install/"
			fi
			;;
		esac
	else
		warn "docker compose not found" \
			"Install Docker Compose $compose_min_major.$compose_min_minor or later: https://docs.docker.com/compose/install/"
	fi
else
	warn "docker not found on PATH" "Install Docker: https://docs.docker.com/get-docker/"
fi

if curl_path=$(command -v curl); then
	ok "curl: $curl_path"
else
	printf 'warning: curl not found on PATH; task deploy and task test:e2e need it to poll the server. Install curl: https://curl.se/download.html\n' >&2
	warnings=$((warnings + 1))
fi

# Only task test:e2e:kind needs these, so a missing one is a warning.
kind_tier_tool() {
	local path
	if path=$(command -v "$1"); then
		ok "$1: $path"
	else
		printf 'warning: %s not found on PATH; task test:e2e:kind needs it. %s\n' "$1" "$2" >&2
		warnings=$((warnings + 1))
	fi
}
kind_tier_tool kind "Install kind: https://kind.sigs.k8s.io/docs/user/quick-start/#installation"
kind_tier_tool kubectl "Install kubectl: https://kubernetes.io/docs/tasks/tools/"
kind_tier_tool openssl "Install OpenSSL; Git Bash, macOS, and most Linux installs include it"

if [ "$errors" -gt 0 ]; then
	printf 'Prerequisite check failed: %d error(s), %d warning(s).\n' "$errors" "$warnings" >&2
	exit 1
fi
printf 'Prerequisite check passed with %d warning(s).\n' "$warnings"
