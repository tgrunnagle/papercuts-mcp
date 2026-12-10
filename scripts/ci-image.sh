#!/usr/bin/env bash
# Checks the server image the way docs/design/mvp.md § 10 specifies it, for
# the CI Docker build job (issue #26, scenarios 2 and 3):
#
#   scripts/ci-image.sh <image> <version>
#
# <image> is an image already built from deploy/Dockerfile with the build
# argument VERSION=<version> (task docker:build IMAGE=<image> VERSION=<version>).
# The script also builds the Dockerfile once without VERSION, to check the
# default, and starts the image beside a pgvector container on a throwaway
# network, which it removes on exit.
#
# Needs docker (with buildx) and jq. It runs in CI on Linux and locally under
# bash on macOS, Linux, and Git Bash.

set -euo pipefail
cd "$(dirname "$0")/.."

[ $# -eq 2 ] || {
	printf 'usage: %s <image> <version>\n' "$0" >&2
	exit 2
}
readonly image=$1 version=$2
readonly max_size=30000000 # bytes: "under 30 MB"
readonly health_timeout=60
readonly run_id=papercuts-ci-image-$$
readonly network=$run_id pg=$run_id-postgres server=$run_id-server notice=$run_id-notice

# Git Bash would rewrite arguments that look like POSIX paths (/papercuts-mcp).
export MSYS_NO_PATHCONV=1

failures=0
pass() { printf 'ok:   %s\n' "$*"; }
fail() {
	printf 'FAIL: %s\n' "$*" >&2
	failures=$((failures + 1))
}
# jq and docker on Windows may end lines with CRLF; strip the CR.
jqr() { jq "$@" | tr -d '\r'; }
dk() { docker "$@" | tr -d '\r'; }

cleanup() {
	local status=$?
	if [ "$status" -ne 0 ] || [ "$failures" -ne 0 ]; then
		for c in "$server" "$notice" "$pg"; do
			if docker container inspect "$c" >/dev/null 2>&1; then
				printf '\n--- logs of %s ---\n' "$c" >&2
				docker logs "$c" >&2 2>&1 || true
			fi
		done
	fi
	docker rm -f "$server" "$notice" "$pg" >/dev/null 2>&1 || true
	docker network rm "$network" >/dev/null 2>&1 || true
	docker image rm "$image-noversion" >/dev/null 2>&1 || true
}
trap cleanup EXIT

# --- AC2.2: both FROM lines pin a multi-arch index by digest -----------------
# Docker accepts FROM in any case; flags such as --platform are skipped. Fewer
# than the two stages' references means the pattern missed some, which must not
# pass as a clean check.
from_count=0
while read -r ref; do
	from_count=$((from_count + 1))
	if [[ $ref != *@sha256:* ]]; then
		fail "FROM $ref is not pinned by digest"
		continue
	fi
	raw=$(docker buildx imagetools inspect --raw "$ref")
	platforms=$(jqr -r '[.manifests[]?.platform | select(. != null) | "\(.os)/\(.architecture)"] | unique | join(" ")' <<<"$raw")
	if [[ " $platforms " == *" linux/amd64 "* && " $platforms " == *" linux/arm64 "* ]]; then
		pass "FROM $ref is a manifest list with linux/amd64 and linux/arm64"
	else
		fail "FROM $ref is not a multi-arch index with linux/amd64 and linux/arm64 (platforms: ${platforms:-none})"
	fi
done < <(grep -i '^[[:space:]]*FROM[[:space:]]' deploy/Dockerfile | sed 's/^[[:space:]]*[A-Za-z]\{4\}\([[:space:]]\{1,\}--[^[:space:]]*\)*[[:space:]]\{1,\}\([^[:space:]]\{1,\}\).*/\2/')
if [ "$from_count" -lt 2 ]; then
	fail "found $from_count FROM image reference(s) in deploy/Dockerfile, want at least 2 (build and runtime stages)"
fi

# --- AC2.4, AC2.5, AC2.7: docker image inspect -------------------------------
cfg=$(dk image inspect "$image" | jqr '.[0]')

size=$(jqr -r '.Size' <<<"$cfg")
if [ "$size" -lt "$max_size" ]; then
	pass "image size $size bytes is under $max_size"
else
	fail "image size $size bytes is not under $max_size"
fi

user=$(jqr -r '.Config.User // ""' <<<"$cfg")
case "${user%%:*}" in
"" | root | 0) fail "image User is '$user', want a non-root user" ;;
*) pass "image runs as '$user'" ;;
esac

shells=""
for sh in /bin/sh /bin/bash /bin/ash /busybox/sh; do
	if docker run --rm --entrypoint "$sh" "$image" -c true >/dev/null 2>&1; then
		shells="$shells $sh"
	fi
done
if [ -z "$shells" ]; then
	pass "the image has no shell"
else
	fail "the image has a shell at$shells"
fi

if jqr -e '.Config.Env | index("PAPERCUTS_HTTP_ADDR=0.0.0.0:8080")' <<<"$cfg" >/dev/null; then
	pass "image sets PAPERCUTS_HTTP_ADDR=0.0.0.0:8080"
else
	fail "image does not set PAPERCUTS_HTTP_ADDR=0.0.0.0:8080"
fi
if jqr -e '.Config.Env | map(select(startswith("PAPERCUTS_PUBLISH_HOST="))) | length == 0' <<<"$cfg" >/dev/null; then
	pass "image does not set PAPERCUTS_PUBLISH_HOST"
else
	fail "image sets PAPERCUTS_PUBLISH_HOST"
fi
if jqr -e '.Config.ExposedPorts | keys == ["8080/tcp"]' <<<"$cfg" >/dev/null; then
	pass "image exposes 8080/tcp"
else
	fail "image exposes $(jqr -c '.Config.ExposedPorts' <<<"$cfg"), want 8080/tcp only"
fi
if jqr -e '.Config.Healthcheck.Test == ["CMD", "/papercuts-mcp", "healthcheck"]' <<<"$cfg" >/dev/null; then
	pass "HEALTHCHECK runs /papercuts-mcp healthcheck in exec form"
else
	fail "HEALTHCHECK is $(jqr -c '.Config.Healthcheck' <<<"$cfg")"
fi

# --- AC2.6: version is stamped from VERSION, dev by default ------------------
got=$(dk run --rm "$image" version)
if [ "$got" = "papercuts-mcp $version" ]; then
	pass "version prints '$got'"
else
	fail "version prints '$got', want 'papercuts-mcp $version'"
fi
docker build -q -f deploy/Dockerfile -t "$image-noversion" . >/dev/null
got=$(dk run --rm "$image-noversion" version)
if [ "$got" = "papercuts-mcp dev" ]; then
	pass "without VERSION, version prints '$got'"
else
	fail "without VERSION, version prints '$got', want 'papercuts-mcp dev'"
fi

# --- AC3.2: serve that cannot start exits instead of staying up --------------
status=0
out=$(docker run --rm "$image" 2>&1) || status=$?
if [ "$status" -ne 0 ] && [[ $out == *PAPERCUTS_DATABASE_URL* ]]; then
	pass "without PAPERCUTS_DATABASE_URL the container exits $status naming the variable"
else
	fail "without PAPERCUTS_DATABASE_URL the container exited $status with: $out"
fi

# --- AC3.1, AC3.3: a running container reports healthy -----------------------
pg_image=$(POSTGRES_PASSWORD=unused docker compose -f deploy/docker-compose.yml config --format json | jqr -r '.services.postgres.image')
docker network create "$network" >/dev/null
docker run -d --name "$pg" --network "$network" --network-alias postgres \
	-e POSTGRES_USER=papercuts -e POSTGRES_DB=papercuts -e POSTGRES_PASSWORD=ci-image \
	"$pg_image" >/dev/null
deadline=$((SECONDS + 90))
until docker exec "$pg" pg_isready -q -h 127.0.0.1 -U papercuts -d papercuts; do
	if [ "$SECONDS" -ge "$deadline" ]; then
		fail "postgres ($pg_image) did not become ready"
		exit 1
	fi
	sleep 1
done

# start_server <name> [docker run args...] starts the image against postgres
# with embeddings off.
start_server() {
	local name=$1
	shift
	docker run -d --name "$name" --network "$network" \
		-e PAPERCUTS_DATABASE_URL='postgres://papercuts@postgres:5432/papercuts?sslmode=disable' \
		-e PGPASSWORD=ci-image -e EMBEDDING_ENABLED=false "$@" "$image" >/dev/null
}

# wait_healthy <name> waits up to health_timeout for Docker's health status.
wait_healthy() {
	local name=$1 health="" start=$SECONDS
	while [ $((SECONDS - start)) -lt "$health_timeout" ]; do
		health=$(dk inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{end}}' "$name")
		[ "$health" = healthy ] && break
		if [ "$(dk inspect -f '{{.State.Running}}' "$name")" != true ]; then
			break
		fi
		sleep 1
	done
	if [ "$health" = healthy ]; then
		pass "$name reached health status healthy after $((SECONDS - start))s"
	else
		fail "$name did not reach healthy within ${health_timeout}s (status '${health:-none}')"
		return 1
	fi
}

readonly warn_msg='has no authentication; it is reachable from other hosts'
readonly info_msg='relies on PAPERCUTS_PUBLISH_HOST publishing it on loopback only'

start_server "$server"
wait_healthy "$server"
logs=$(docker logs "$server" 2>&1)
if [ "$(grep -c -- "$warn_msg" <<<"$logs" || true)" = 1 ] && ! grep -q -- "$info_msg" <<<"$logs"; then
	pass "without PAPERCUTS_PUBLISH_HOST serve logs the non-loopback warning once"
else
	fail "without PAPERCUTS_PUBLISH_HOST want the warning once and no info line; logs: $logs"
fi

start_server "$notice" -e PAPERCUTS_PUBLISH_HOST=127.0.0.1
wait_healthy "$notice"
logs=$(docker logs "$notice" 2>&1)
if [ "$(grep -c -- "$info_msg" <<<"$logs" || true)" = 1 ] && ! grep -q -- "$warn_msg" <<<"$logs"; then
	pass "with PAPERCUTS_PUBLISH_HOST=127.0.0.1 serve logs the info line once"
else
	fail "with PAPERCUTS_PUBLISH_HOST=127.0.0.1 want the info line once and no warning; logs: $logs"
fi

if [ "$failures" -ne 0 ]; then
	printf '\n%d image check(s) failed\n' "$failures" >&2
	exit 1
fi
printf '\nAll image checks passed\n'
