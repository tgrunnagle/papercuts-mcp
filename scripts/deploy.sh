#!/usr/bin/env bash
# Deploys and tears down isolated instances of deploy/docker-compose.yml, for
# the Taskfile's deploy, deploy:fixed, deploy:down, deploy:list, test:e2e, and
# test:e2e:vector targets.
#
#   deploy.sh up          build the image and start this checkout's instance, with
#                         embeddings on unless EMBEDDINGS=0
#   deploy.sh up-fixed PORT
#                         the same for the fixed instance, named `fixed` from
#                         every checkout, published on 127.0.0.1:PORT instead
#                         of a port Docker picks
#   deploy.sh down-fixed PORT
#                         remove the instance publishing 127.0.0.1:PORT,
#                         whichever checkout deployed it, but keep its volumes
#   deploy.sh down        remove the instance's containers, network, volumes,
#                         and image
#   deploy.sh list        list every instance on the host, from every checkout
#   deploy.sh name        print this checkout's instance name, for
#                         scripts/e2e-kind.sh, which names its cluster from it
#   deploy.sh e2e         run the e2e tier (build tag e2e) against a fresh
#                         <instance name>-e2e instance, with embeddings off
#   deploy.sh e2e-vector  run the vector tier (build tag e2e_vector) against a
#                         fresh <instance name>-e2e-vector instance, which runs
#                         the embeddings profile: Ollama with the pinned model
#
# The vector tier's Ollama reads the model from the model volume,
# papercuts-ollama-models, which every vector-tier instance on the host mounts
# read-only, through the override test/e2e/compose.vector.yml. e2e-vector fills
# the volume first when it does not hold the model; nothing here removes it.
#
# An instance is the compose project papercuts-<instance name>. The instance
# name is PAPERCUTS_INSTANCE when set, otherwise the checkout directory's base
# name, lowercased, with every character outside a-z0-9- replaced by -, cut to
# 40 characters. up-fixed always uses the name `fixed` instead, ignoring both,
# so every checkout deploys onto one database. Every name that could collide
# (network, volume, image) is derived from the project, and the server's host
# port is ephemeral (except with up-fixed), so instances from different
# checkouts run side by side. The default project `papercuts` is never touched.
#
# Runs under Git Bash on Windows and bash on macOS and Linux, so it uses only
# bash builtins and flags every platform's tools share. It also needs curl.

set -euo pipefail

# Run from the repository root, whatever the caller's directory.
cd "$(dirname "$0")/.."

readonly ready_timeout=120
readonly compose_file=deploy/docker-compose.yml
# The instance up-fixed deploys, from any checkout and on any port.
readonly fixed_instance=fixed
readonly name_pattern='^[a-z0-9][a-z0-9-]{0,39}$'
# test:e2e appends -e2e to a valid name, and test:e2e:vector -e2e-vector, so
# their instance names can reach 51 characters. PAPERCUTS_INSTANCE accepts them
# too, so that PAPERCUTS_INSTANCE=<name>-e2e task deploy:down (or
# <name>-e2e-vector) removes a kept e2e instance.
readonly e2e_name_pattern='^[a-z0-9][a-z0-9-]{0,39}-e2e(-vector)?$'
# The vector tier's override, and the host-wide volume holding the model, with
# the fixed name of the one-shot container that fills it.
readonly vector_override=test/e2e/compose.vector.yml
readonly model_volume=papercuts-ollama-models
readonly fill_container=papercuts-ollama-models-fill

err() { printf 'error: %s\n' "$*" >&2; }

usage() {
	printf 'usage: %s up|up-fixed PORT|down|down-fixed PORT|list|name|e2e|e2e-vector\n' "$0" >&2
	exit 2
}

# instance_name prints the instance name for this checkout, or fails when
# PAPERCUTS_INSTANCE is set to an invalid name.
instance_name() {
	local name
	if [ -n "${PAPERCUTS_INSTANCE+set}" ]; then
		name=$PAPERCUTS_INSTANCE
		if ! [[ $name =~ $name_pattern || $name =~ $e2e_name_pattern ]]; then
			err "PAPERCUTS_INSTANCE='$name' is not a valid instance name: it must match $name_pattern (lowercase letters, digits, and -, starting with a letter or digit, at most 40 characters; an e2e instance name, such a name followed by -e2e or -e2e-vector, is accepted too)"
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
# set_instance_env unsets them, so the server's defaults apply in an instance,
# auth off included. PAPERCUTS_LOG_LEVEL and PAPERCUTS_LOG_FORMAT pass through
# on purpose.
readonly instance_unset_vars=(
	PAPERCUTS_AUTO_MIGRATE PAPERCUTS_ALLOWED_ORIGINS
	EMBEDDING_MODEL EMBEDDING_BASE_URL EMBEDDING_DIMENSIONS
	EMBEDDING_REQUEST_DIMENSIONS EMBEDDING_API_KEY EMBEDDING_DOCUMENT_PREFIX
	EMBEDDING_QUERY_PREFIX EMBEDDING_TIMEOUT EMBEDDING_BACKFILL_INTERVAL
	SEARCH_TRIGRAM_THRESHOLD DEDUP_VECTOR_THRESHOLD DEDUP_TRIGRAM_THRESHOLD
	DEDUP_REGRESSION_WINDOW_DAYS PAPERCUTS_REDACT
	PAPERCUTS_AUTH_ENABLED PAPERCUTS_AUTH_ISSUER PAPERCUTS_AUTH_RESOURCE
	PAPERCUTS_AUTH_AUDIENCE PAPERCUTS_AUTH_SCOPES PAPERCUTS_AUTH_TOKEN_PROFILE
	POSTGRES_USER POSTGRES_DB
)

# The deploy targets fix these themselves, unset the rest of the stack's
# settings, and compose() never reads deploy/.env, so the user's stack settings
# (the embeddings profile, dedup thresholds, a hosted embedder, ...) reach an
# instance from neither deploy/.env nor the caller's shell, and a value in the
# shell cannot widen the publish address: an instance runs with auth off, and
# on Linux a 0.0.0.0 publish bypasses host firewalls. PAPERCUTS_HOST_PORT=0 makes Docker
# assign a free port (an empty value would fall back to 8080). The password is
# a fixed local-only one: the database is reachable only from the instance's
# own network. COMPOSE_PROFILES is cleared in case the caller's shell sets it,
# and EMBEDDING_ENABLED is false, so e2e runs without Ollama; up, up-fixed, and
# e2e-vector then turn the embeddings profile on, leaving every other embedding
# variable unset, so they run the shipped defaults.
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

enable_embeddings() {
	export COMPOSE_PROFILES=embeddings EMBEDDING_ENABLED=true
}

# set_deploy_embeddings applies EMBEDDINGS to up and up-fixed: on unless it is
# 0. With it off, up removes the Ollama containers an earlier deploy of the
# instance left, which compose up ignores while their profile is inactive.
remove_ollama=""
set_deploy_embeddings() {
	case "${EMBEDDINGS:-1}" in
	1) enable_embeddings ;;
	0) remove_ollama=1 ;;
	*)
		err "EMBEDDINGS='$EMBEDDINGS' is not valid: it must be 1 or 0"
		exit 2
		;;
	esac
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

# compose_files are the compose files of the current instance: the shipped
# one, and for e2e-vector the vector tier's override after it.
compose_files=(-f "$compose_file")

# compose runs docker compose on the current instance's project, with the
# empty env file instead of deploy/.env.
# MSYS_NO_PATHCONV keeps Git Bash from rewriting arguments that look like POSIX
# paths. It is set only for docker: curl's -o /dev/null needs the rewrite.
compose() {
	MSYS_NO_PATHCONV=1 docker compose -p "$project" "${compose_files[@]}" --env-file "$env_file" "$@"
}

# print_logs prints the logs of the given services, or of every service when
# none is given, to stderr.
print_logs() {
	local what=${*:-all services}
	printf '\n--- %s logs (%s) ---\n' "$what" "$project" >&2
	compose logs --no-color "$@" >&2 || true
	printf -- '--- end of %s logs ---\n\n' "$what" >&2
}

# model_pulled succeeds when the instance's ollama-pull container has exited 0.
model_pulled() {
	local id state
	id=$(compose --profile embeddings ps -a -q ollama-pull) || return 1
	[ -n "$id" ] || return 1
	state=$(docker inspect --format '{{.State.Status}} {{.State.ExitCode}}' "$id" | tr -d '\r') || return 1
	[ "$state" = "exited 0" ]
}

# up builds the image, (re)starts the instance, and waits for /readyz. It sets
# url once the server is ready. On failure it prints the logs, leaves the
# instance up for inspection, and returns 1. With embeddings on, a failed model
# pull is a failure too: compose starts the server regardless (the dependency is
# not required), and /readyz does not check the embedder.
up() {
	printf 'Deploying instance %s (compose project %s)\n' "$instance" "$project"
	[ -z "$remove_ollama" ] || compose --profile embeddings rm --stop --force ollama ollama-pull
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
	if [ "$EMBEDDING_ENABLED" = true ] && ! model_pulled; then
		print_logs ollama ollama-pull
		err "the embedding model pull failed; the server is up, but search is full-text and trigram only. Fix the cause and deploy again, or deploy without Ollama with EMBEDDINGS=0"
		return 1
	fi
}

# down removes the instance with every profile of the compose files active:
# compose treats the services of an inactive profile as disabled, not as
# orphans, so a down without the embeddings profile would leave the
# ollama and ollama-pull containers of an instance deployed with embeddings,
# and the network they hold. The
# model volume is external to every instance, so down -v never removes it.
# `down keep-volumes` leaves the instance's volumes, and so its database.
down() {
	local profile profiles=() flags=(--remove-orphans --rmi local)
	[ "${1:-}" = keep-volumes ] || flags+=(-v)
	while IFS= read -r profile; do
		profile=${profile%$'\r'}
		[ -z "$profile" ] || profiles+=(--profile "$profile")
	done < <(compose config --profiles)
	compose "${profiles[@]}" down "${flags[@]}"
	printf 'Removed instance %s (compose project %s)\n' "$instance" "$project"
}

# port_holders prints, one per line, the name and the compose project (empty for
# a container compose did not start) of each running container that publishes
# the host port $fixed_port.
port_holders() {
	docker ps --filter "publish=$fixed_port" \
		--format '{{.Names}} {{.Label "com.docker.compose.project"}}' | tr -d '\r'
}

# up_fixed runs up on the fixed instance, with the server published on
# 127.0.0.1:$fixed_port. Docker refuses a port another container already
# publishes, so it names that container's instance first, rather than leaving
# the user with compose's bind error. A port held by something other than
# Docker still fails in compose up, which leaves the server's container created
# but never started; only then does a failure point at the port.
up_fixed() {
	local holder holder_project holder_name
	holder=$(port_holders)
	while IFS=' ' read -r holder_name holder_project; do
		[ -n "$holder_name" ] || continue
		[ "$holder_project" != "$project" ] || continue
		if [[ $holder_project == papercuts-* ]]; then
			err "port $fixed_port is already published by instance ${holder_project#papercuts-} (container $holder_name). Remove it with: task deploy:fixed:down PORT=$fixed_port, or pick another port: task deploy:fixed PORT=<port>"
		else
			err "port $fixed_port is already published by container $holder_name. Stop it, or pick another port: task deploy:fixed PORT=<port>"
		fi
		return 1
	done <<<"$holder"
	export PAPERCUTS_HOST_PORT=$fixed_port
	if ! up; then
		[ -z "$(compose ps -a -q --status created papercuts)" ] ||
			err "if port $fixed_port is in use by another program, pick another port: task deploy:fixed PORT=<port>"
		return 1
	fi
}

# down_fixed removes the instance that publishes the host port $fixed_port,
# whichever checkout deployed it, but keeps its volumes, so deploying the
# instance again finds its database. It refuses a container that is not a
# papercuts instance, and succeeds when nothing publishes the port.
down_fixed() {
	local holder holder_project holder_name
	holder=$(port_holders)
	while IFS=' ' read -r holder_name holder_project; do
		[ -n "$holder_name" ] || continue
		if [[ $holder_project != papercuts-?* ]]; then
			err "port $fixed_port is published by container $holder_name, which is not a papercuts instance; not removing it"
			return 1
		fi
		project=$holder_project
		instance=${project#papercuts-}
		# A vector-tier instance has the override's services too.
		[[ $instance != *-e2e-vector ]] || compose_files+=(-f "$vector_override")
		down keep-volumes
		printf 'Kept its volumes (the database and, with embeddings, the model). Remove them too with: PAPERCUTS_INSTANCE=%s task deploy:down\n' "$instance"
		return
	done <<<"$holder"
	printf 'No instance publishes port %s; nothing to remove\n' "$fixed_port"
}

# run_e2e deploys a fresh instance and runs the e2e tests of the build tag $1
# against it, passing any further arguments to go test, then removes it unless
# KEEP=1.
run_e2e() {
	local tag=$1
	shift
	# Clear whatever a killed run left behind, then start fresh.
	down
	local status=0
	up || status=$?
	if [ "$status" -eq 0 ]; then
		PAPERCUTS_E2E_URL=$url go test -count=1 "$@" -tags "$tag" ./test/e2e/... || status=$?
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

e2e() {
	run_e2e e2e
}

# model_manifest prints the path, inside the model volume mounted at /models,
# of the manifest Ollama writes when a pull of the model $1 completes:
# manifests/<host>/<namespace>/<model>/<tag>. A first path segment holding a
# . or a : is the registry host (hf.co, localhost:5000), registry.ollama.ai
# otherwise; the namespace defaults to library and the tag to latest. The tag
# follows a : in the last path segment only, so a host's port is not one.
model_manifest() {
	local name=$1 tag=latest host=registry.ollama.ai
	if [[ ${name##*/} == *:* ]]; then
		tag=${name##*:}
		name=${name%:*}
	fi
	if [[ $name == */* && ${name%%/*} == *[.:]* ]]; then
		host=${name%%/*}
		name=${name#*/}
	fi
	[[ $name == */* ]] || name=library/$name
	printf '/models/manifests/%s/%s/%s\n' "$host" "$name" "$tag"
}

# model_present reports whether the model volume holds the model $2, checked
# with the Ollama image $1.
model_present() {
	MSYS_NO_PATHCONV=1 docker run --rm --entrypoint /bin/sh -v "$model_volume:/models:ro" "$1" \
		-c 'test -f "$1"' sh "$(model_manifest "$2")" >/dev/null 2>&1
}

# ensure_model makes sure the model volume holds the model $2, pulling it with
# the Ollama image $1 when it does not. The pull runs in a one-shot container
# with the volume mounted read-write and a fixed name, so when another
# checkout is filling the volume at the same moment, this run's container
# fails to start, and it waits for that one to finish instead of writing the
# same blobs. Three attempts cover a fill that fails or vanishes mid-wait.
ensure_model() {
	local image=$1 model=$2 attempt
	for attempt in 1 2 3; do
		if model_present "$image" "$model"; then
			printf 'Model %s is in volume %s\n' "$model" "$model_volume"
			return 0
		fi
		printf 'Pulling model %s into volume %s (attempt %d of 3)\n' "$model" "$model_volume" "$attempt"
		# The server needs no model to start; the pull fails if it never
		# answers within 60 seconds.
		if MSYS_NO_PATHCONV=1 docker run --rm --name "$fill_container" --entrypoint /bin/sh \
			-e OLLAMA_MODELS=/models -v "$model_volume:/models" "$image" -c '
				ollama serve >/dev/null 2>&1 &
				i=0
				until ollama list >/dev/null 2>&1; do
					i=$((i + 1))
					[ "$i" -lt 60 ] || { echo "ollama serve did not start" >&2; exit 1; }
					sleep 1
				done
				ollama pull "$1"' sh "$model"; then
			continue
		fi
		if docker container inspect "$fill_container" >/dev/null 2>&1; then
			printf 'Waiting for container %s, which another run started, to fill volume %s\n' \
				"$fill_container" "$model_volume"
			docker wait "$fill_container" >/dev/null 2>&1 || true
		fi
	done
	if model_present "$image" "$model"; then
		printf 'Model %s is in volume %s\n' "$model" "$model_volume"
		return 0
	fi
	err "could not fill volume $model_volume with model $model; see the output above"
	return 1
}

# e2e_vector runs the vector tier. The model and the Ollama image are read
# from the shipped compose file (the papercuts service's EMBEDDING_MODEL
# default and the ollama service's image), so their pins stay there only.
e2e_vector() {
	local model image
	model=$(compose config papercuts | sed -n 's/^ *EMBEDDING_MODEL: *//p' | tr -d '\r')
	image=$(compose --profile embeddings config --images ollama | tr -d '\r')
	if [ -z "$model" ] || [ -z "$image" ]; then
		err "cannot read the embedding model and the ollama image from $compose_file"
		return 1
	fi
	export PAPERCUTS_E2E_MODEL=$model
	ensure_model "$image" "$model"
	compose_files+=(-f "$vector_override")
	enable_embeddings
	# Go's default 10-minute test timeout is too short for the tier:
	# TestEmbedderOutage alone can wait two warm-ups and up to 5.5 minutes for
	# the backfill worker. 20 minutes stays inside the e2e-vector CI job's 30.
	run_e2e e2e_vector -timeout 20m
}

[ $# -ge 1 ] || usage
cmd=$1
shift

fixed_port=""
case "$cmd" in
list)
	[ $# -eq 0 ] || usage
	require_docker
	MSYS_NO_PATHCONV=1 docker compose ls -a --filter name=papercuts-
	exit 0
	;;
up-fixed | down-fixed)
	[ $# -eq 1 ] || usage
	fixed_port=$1
	if ! [[ $fixed_port =~ ^[1-9][0-9]{0,4}$ ]] || [ "$fixed_port" -gt 65535 ]; then
		err "PORT='$fixed_port' is not a valid port: it must be a number from 1 to 65535"
		exit 2
	fi
	;;
up | down | e2e | e2e-vector | name) [ $# -eq 0 ] || usage ;;
*) usage ;;
esac

if [ "$cmd" = up-fixed ]; then
	instance=$fixed_instance
else
	instance=$(instance_name)
fi
if [ "$cmd" = name ]; then
	printf '%s\n' "$instance"
	exit 0
fi
case "$cmd" in
e2e) instance=$instance-e2e ;;
e2e-vector) instance=$instance-e2e-vector ;;
esac
project=papercuts-$instance
url=""

require_docker
if [[ $cmd == e2e* ]] && ! command -v go >/dev/null 2>&1; then
	err "go is required to run the e2e tests"
	exit 1
fi
if [[ $cmd != down* ]] && ! command -v curl >/dev/null 2>&1; then
	err "curl is required to poll the server's /readyz"
	exit 1
fi
set_instance_env
# The script's only EXIT trap: a later one would replace it.
env_dir=""
trap '[ -z "$env_dir" ] || rm -rf "$env_dir"' EXIT
make_empty_env_file
case "$cmd" in
up | up-fixed) set_deploy_embeddings ;;
esac

# Each command runs the function of its name, with - as _ (e2e-vector runs
# e2e_vector, up-fixed up_fixed, down-fixed down_fixed).
"${cmd//-/_}"
