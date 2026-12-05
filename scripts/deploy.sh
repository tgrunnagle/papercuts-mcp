#!/usr/bin/env bash
# Deploys and tears down isolated instances of deploy/docker-compose.yml, for
# the Taskfile's deploy, deploy:down, deploy:list, and test:e2e targets.
#
#   deploy.sh up      build the image and start this checkout's instance
#   deploy.sh down    remove the instance's containers, network, volume, image
#   deploy.sh list    list every instance on the host, from every checkout
#   deploy.sh e2e     run test/e2e against a fresh <instance name>-e2e instance
#
# An instance is the compose project papercuts-<instance name>. The instance
# name is PAPERCUTS_INSTANCE when set, otherwise the checkout directory's base
# name, lowercased, with every character outside a-z0-9- replaced by -, cut to
# 40 characters. Every name that could collide (network, volume, image) is
# derived from the project, and the server's host port is ephemeral, so
# instances from different checkouts run side by side. The default project
# `papercuts` is never touched.
#
# Runs under Git Bash on Windows and bash on macOS and Linux, so it uses only
# bash builtins and flags every platform's tools share. It also needs curl.

set -euo pipefail

# Run from the repository root, whatever the caller's directory.
cd "$(dirname "$0")/.."

readonly ready_timeout=120
readonly compose_file=deploy/docker-compose.yml
readonly name_pattern='^[a-z0-9][a-z0-9-]{0,39}$'
# test:e2e appends -e2e to a valid name, so its instance names can reach 44
# characters. PAPERCUTS_INSTANCE accepts them too, so that
# PAPERCUTS_INSTANCE=<name>-e2e task deploy:down removes a kept e2e instance.
readonly e2e_name_pattern='^[a-z0-9][a-z0-9-]{0,39}-e2e$'

err() { printf 'error: %s\n' "$*" >&2; }

usage() {
	printf 'usage: %s up|down|list|e2e\n' "$0" >&2
	exit 2
}

# instance_name prints the instance name for this checkout, or fails when
# PAPERCUTS_INSTANCE is set to an invalid name.
instance_name() {
	local name
	if [ -n "${PAPERCUTS_INSTANCE+set}" ]; then
		name=$PAPERCUTS_INSTANCE
		if ! [[ $name =~ $name_pattern || $name =~ $e2e_name_pattern ]]; then
			err "PAPERCUTS_INSTANCE='$name' is not a valid instance name: it must match $name_pattern (lowercase letters, digits, and -, starting with a letter or digit, at most 40 characters; an e2e instance name, such a name followed by -e2e, is accepted too)"
			return 1
		fi
	else
		name=$(basename "$PWD" | tr '[:upper:]' '[:lower:]')
		name=${name//[^a-z0-9-]/-}
		name=${name:0:40}
		if [ -z "$name" ]; then
			err "cannot derive an instance name from '$PWD'; set PAPERCUTS_INSTANCE"
			return 1
		fi
	fi
	printf '%s\n' "$name"
}

require_docker() {
	if ! command -v docker >/dev/null 2>&1; then
		err "Docker is required: docker is not on PATH. Install Docker: https://docs.docker.com/get-docker/"
		exit 1
	fi
	if ! docker info >/dev/null 2>&1; then
		err "Docker is required: the Docker daemon is not reachable. Start Docker Desktop or the docker service, or check DOCKER_HOST."
		exit 1
	fi
	if ! docker compose version >/dev/null 2>&1; then
		err "Docker Compose is required: 'docker compose' is not available. Install it: https://docs.docker.com/compose/install/"
		exit 1
	fi
}

# Every server variable the compose file passes through from deploy/.env or
# the shell, plus the ones it builds the database URL and the model from.
# set_instance_env unsets them, so the server's defaults apply in an instance.
# PAPERCUTS_LOG_LEVEL and PAPERCUTS_LOG_FORMAT pass through on purpose.
readonly instance_unset_vars=(
	PAPERCUTS_AUTO_MIGRATE PAPERCUTS_ALLOWED_ORIGINS
	EMBEDDING_MODEL EMBEDDING_BASE_URL EMBEDDING_DIMENSIONS
	EMBEDDING_REQUEST_DIMENSIONS EMBEDDING_API_KEY EMBEDDING_DOCUMENT_PREFIX
	EMBEDDING_QUERY_PREFIX EMBEDDING_TIMEOUT EMBEDDING_BACKFILL_INTERVAL
	SEARCH_TRIGRAM_THRESHOLD DEDUP_VECTOR_THRESHOLD DEDUP_TRIGRAM_THRESHOLD
	DEDUP_REGRESSION_WINDOW_DAYS PAPERCUTS_REDACT
	POSTGRES_USER POSTGRES_DB
)

# The deploy targets fix these themselves, unset the rest of the stack's
# settings, and compose() never reads deploy/.env, so the user's stack settings
# (the embeddings profile, dedup thresholds, a hosted embedder, ...) reach an
# instance from neither deploy/.env nor the caller's shell, and a value in the
# shell cannot widen the publish address: the server has no auth, and on Linux
# a 0.0.0.0 publish bypasses host firewalls. PAPERCUTS_HOST_PORT=0 makes Docker
# assign a free port (an empty value would fall back to 8080). The password is
# a fixed local-only one: the database is reachable only from the instance's
# own network. COMPOSE_PROFILES is cleared in case the caller's shell sets it.
set_instance_env() {
	unset "${instance_unset_vars[@]}"
	export PAPERCUTS_PUBLISH_HOST=127.0.0.1
	export PAPERCUTS_HOST_PORT=0
	export EMBEDDING_ENABLED=false
	export COMPOSE_PROFILES=
	export POSTGRES_PASSWORD=papercuts-local-only
	PAPERCUTS_VERSION=$(git describe --tags --always --dirty 2>/dev/null || echo dev)
	export PAPERCUTS_VERSION
}

# make_empty_env_file creates the directory env_dir holding an empty file and
# sets env_file to that file, for compose's --env-file, which replaces
# deploy/.env. The path is in the form docker accepts: under Git Bash, pwd -W
# gives the Windows path docker.exe needs. The caller removes env_dir, with the
# script's EXIT trap.
make_empty_env_file() {
	env_dir=$(mktemp -d)
	: >"$env_dir/empty.env"
	env_file="$(cd "$env_dir" && { pwd -W 2>/dev/null || pwd; })/empty.env"
}

# compose runs docker compose on the current instance's project, with the
# empty env file instead of deploy/.env.
# MSYS_NO_PATHCONV keeps Git Bash from rewriting arguments that look like POSIX
# paths. It is set only for docker: curl's -o /dev/null needs the rewrite.
compose() {
	MSYS_NO_PATHCONV=1 docker compose -p "$project" -f "$compose_file" --env-file "$env_file" "$@"
}

# print_logs prints the logs of the given services, or of every service when
# none is given, to stderr.
print_logs() {
	local what=${*:-all services}
	printf '\n--- %s logs (%s) ---\n' "$what" "$project" >&2
	compose logs --no-color "$@" >&2 || true
	printf -- '--- end of %s logs ---\n\n' "$what" >&2
}

# up builds the image, (re)starts the instance, and waits for /readyz. It sets
# url on success. On failure it prints the logs, leaves the instance up
# for inspection, and returns 1.
up() {
	printf 'Deploying instance %s (compose project %s)\n' "$instance" "$project"
	if ! compose up -d --build --force-recreate; then
		err "docker compose up failed for $project"
		# Postgres may be what failed, before the server container started.
		print_logs
		return 1
	fi

	local addr="" deadline=$((SECONDS + ready_timeout))
	while :; do
		if [ -z "$(compose ps -q --status running papercuts)" ]; then
			err "the papercuts container of $project is not running"
			print_logs papercuts
			return 1
		fi
		if [ -z "$addr" ]; then
			addr=$(compose port papercuts 8080 2>/dev/null) || addr=""
		fi
		if [ -n "$addr" ] && curl -fsS -o /dev/null --max-time 2 "http://$addr/readyz" 2>/dev/null; then
			break
		fi
		if [ "$SECONDS" -ge "$deadline" ]; then
			err "timed out after ${ready_timeout}s waiting for GET /readyz to return 200${addr:+ at http://$addr}"
			print_logs papercuts
			return 1
		fi
		sleep 1
	done
	url="http://$addr"
	printf '\nInstance: %s\nURL:      %s\nMCP:      %s/mcp\n' "$instance" "$url" "$url"
}

down() {
	compose down -v --remove-orphans --rmi local
	printf 'Removed instance %s (compose project %s)\n' "$instance" "$project"
}

e2e() {
	# Clear whatever a killed run left behind, then start fresh.
	down
	local status=0
	up || status=$?
	if [ "$status" -eq 0 ]; then
		PAPERCUTS_E2E_URL=$url go test -count=1 -tags e2e ./test/e2e/... || status=$?
		if [ "$status" -ne 0 ]; then
			print_logs papercuts
		fi
	fi
	if [ "${KEEP:-}" = 1 ]; then
		printf 'KEEP=1: leaving instance %s up%s. Remove it with: PAPERCUTS_INSTANCE=%s task deploy:down\n' \
			"$instance" "${url:+ at $url}" "$instance"
	else
		down
	fi
	if [ "$status" -ne 0 ]; then
		err "e2e tests failed against instance $instance"
	fi
	return "$status"
}

[ $# -eq 1 ] || usage
cmd=$1

case "$cmd" in
list)
	require_docker
	MSYS_NO_PATHCONV=1 docker compose ls -a --filter name=papercuts-
	exit 0
	;;
up | down | e2e) ;;
*) usage ;;
esac

instance=$(instance_name)
if [ "$cmd" = e2e ]; then
	instance=$instance-e2e
fi
project=papercuts-$instance
url=""

require_docker
if [ "$cmd" = e2e ] && ! command -v go >/dev/null 2>&1; then
	err "go is required to run the e2e tests"
	exit 1
fi
if [ "$cmd" != down ] && ! command -v curl >/dev/null 2>&1; then
	err "curl is required to poll the server's /readyz"
	exit 1
fi
set_instance_env
# The script's only EXIT trap: a later one would replace it.
env_dir=""
trap '[ -z "$env_dir" ] || rm -rf "$env_dir"' EXIT
make_empty_env_file

"$cmd"
