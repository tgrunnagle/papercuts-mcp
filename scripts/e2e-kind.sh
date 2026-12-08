#!/usr/bin/env bash
# Runs the e2e kind tier, for the Taskfile's test:e2e:kind target: the tests
# under test/e2e/kind (build tag e2e_kind), against a kind cluster that runs
# Postgres, the server with auth enabled, and Keycloak as its OIDC issuer,
# served over TLS. See AGENTS.md and docs/design/mvp.md § 11.
#
#   1. Removes a leftover cluster of this checkout's name.
#   2. Creates the cluster from test/e2e/kind/manifests/kind.yaml, which pins
#      the node image.
#   3. Generates the test CA and Keycloak's serving certificate with openssl.
#   4. Builds the server image with task docker:build and loads it into the
#      cluster with kind load docker-image.
#   5. Applies the manifests under test/e2e/kind/manifests, the server last,
#      once Postgres and Keycloak are ready.
#   6. Forwards the server and Keycloak to loopback ports, and waits for the
#      server's /readyz.
#   7. Runs go test -tags e2e_kind ./test/e2e/kind/... against them.
#   8. Prints the server's and Keycloak's logs when a test fails, and deletes
#      the cluster and the image unless KEEP=1, on every exit once the
#      cluster may exist, an interrupt or a TERM included.
#
# The cluster is papercuts-<instance name>-e2e-kind, the instance name being
# the one scripts/deploy.sh derives (PAPERCUTS_INSTANCE, or the checkout
# directory's name). kind names the node's hostname <cluster>-control-plane,
# and a hostname is at most 63 characters, so a name longer than 49 characters
# becomes papercuts-<the instance name's first 23 characters>-<6 hex digits of
# the full name's cksum>-e2e-kind. Two checkouts with different instance names
# get different clusters, kubeconfigs (the cluster's is written to a temporary
# file, never to ~/.kube/config), images, and ports, so they run side by side.
#
# The server's PAPERCUTS_AUTH_RESOURCE is the exact URL the tests dial, so its
# loopback port is chosen before the server is deployed: a throwaway
# kubectl port-forward lets the OS pick a free port, which is released and
# then forwarded to the server.
#
# Runs under Git Bash on Windows and bash on macOS and Linux, so it uses only
# bash builtins and flags every platform's tools share. It needs Docker, kind,
# kubectl, openssl, curl, go, and task.

set -euo pipefail

# Run from the repository root, whatever the caller's directory.
cd "$(dirname "$0")/.."

readonly manifests=test/e2e/kind/manifests
readonly namespace=papercuts
readonly compose_file=deploy/docker-compose.yml
# Keycloak's in-cluster service host and port, which its certificate names,
# and the issuer the server discovers there; keycloak.yaml and
# papercuts.yaml hold the same values.
readonly keycloak_host=keycloak.papercuts.svc
readonly keycloak_port=8443
readonly issuer=https://$keycloak_host:$keycloak_port/realms/papercuts
readonly rollout_timeout=300s
readonly ready_timeout=120
# The longest cluster name kind can create: its node's hostname,
# <cluster>-control-plane, is at most 63 characters.
readonly cluster_name_max=49

err() { printf 'error: %s\n' "$*" >&2; }

# require prints an error naming the missing tool, with an install hint, and
# exits when $1 is not on PATH.
require() {
	if ! command -v "$1" >/dev/null 2>&1; then
		err "$1 is required for task test:e2e:kind: $1 is not on PATH. $2"
		exit 1
	fi
}

require kind "Install kind: https://kind.sigs.k8s.io/docs/user/quick-start/#installation"
require kubectl "Install kubectl: https://kubernetes.io/docs/tasks/tools/"
require openssl "Install OpenSSL; Git Bash, macOS, and most Linux installs include it"
require docker "Install Docker: https://docs.docker.com/get-docker/"
require curl "Install curl: https://curl.se/download.html"
require go "Install Go: https://go.dev/doc/install"
require task "Install Task: https://taskfile.dev/installation/"
if ! docker info >/dev/null 2>&1; then
	err "Docker is required: the Docker daemon is not reachable. Start Docker Desktop or the docker service, or check DOCKER_HOST."
	exit 1
fi

# cluster_name prints the cluster name for the instance name $1.
cluster_name() {
	local name=papercuts-$1-e2e-kind sum
	if [ "${#name}" -le "$cluster_name_max" ]; then
		printf '%s\n' "$name"
		return
	fi
	sum=$(printf '%s' "$1" | cksum)
	sum=${sum%% *}
	printf 'papercuts-%s-%06x-e2e-kind\n' "${1:0:23}" "$((sum % 16777216))"
}

instance=$("$BASH" scripts/deploy.sh name)
cluster=$(cluster_name "$instance")
image=$cluster-papercuts:e2e
printf 'Kind tier for instance %s: cluster %s\n' "$instance" "$cluster"

# work holds the run's certificates, kubeconfig, and port-forward logs. workw
# is the same directory in the form native tools need: under Git Bash, pwd -W
# gives the Windows path kubectl.exe and go.exe read.
work=$(mktemp -d)
workw=$(cd "$work" && { pwd -W 2>/dev/null || pwd; })
export KUBECONFIG=$workw/kubeconfig
forward_pids=()
forward_port=""
forward_pid=""

# teardown_owed is set once this run may have created the cluster; from then
# on cleanup deletes it and the image, unless KEEP=1.
teardown_owed=""

# cleanup runs on every exit, an interrupted one included: it stops the port
# forwards, deletes the cluster and the image when teardown is owed (or says
# how to remove them with KEEP=1), and removes the work directory. A failure
# here is reported but never replaces the exit status the script exits with.
# The ${a[@]+...} form expands an empty array to nothing under set -u in
# macOS's bash 3.2 too, where "${a[@]}" is an unbound variable.
cleanup() {
	local pid
	for pid in ${forward_pids[@]+"${forward_pids[@]}"}; do
		kill "$pid" 2>/dev/null || true
	done
	if [ -n "$teardown_owed" ]; then
		if [ "${KEEP:-}" = 1 ]; then
			printf 'KEEP=1: leaving cluster %s up. Get its kubeconfig with: kind export kubeconfig --name %s. Remove it with: kind delete cluster --name %s, and its image with: docker image rm %s (or run task test:e2e:kind again without KEEP)\n' \
				"$cluster" "$cluster" "$cluster" "$image"
		else
			delete_cluster || err "could not delete cluster $cluster; remove it with: kind delete cluster --name $cluster"
			docker image rm "$image" >/dev/null 2>&1 || true
		fi
	fi
	rm -rf "$work"
}
trap cleanup EXIT
# An interrupt or a TERM exits through the EXIT trap too, so an interrupted
# run removes its cluster.
trap 'exit 130' INT
trap 'exit 143' TERM

delete_cluster() {
	kind delete cluster --name "$cluster"
}

# print_logs prints the logs of the deployments named, to stderr.
print_logs() {
	local d
	for d in "$@"; do
		printf '\n--- %s logs (cluster %s) ---\n' "$d" "$cluster" >&2
		kubectl -n "$namespace" logs "deploy/$d" --all-containers --tail=-1 >&2 || true
		printf -- '--- end of %s logs ---\n' "$d" >&2
	done
	printf '\n' >&2
}

# print_state prints the pods and their events, for a deploy that did not
# become ready.
print_state() {
	printf '\n--- pods (cluster %s) ---\n' "$cluster" >&2
	kubectl -n "$namespace" get pods -o wide >&2 || true
	kubectl -n "$namespace" describe pods >&2 || true
	printf -- '--- end of pods ---\n' >&2
}

# make_certs generates the run's test CA and Keycloak's serving certificate,
# signed by it, for its service name and for 127.0.0.1, where the tests reach
# it. openssl x509 -req with -extfile works the same in OpenSSL and LibreSSL.
# MSYS_NO_PATHCONV keeps Git Bash from rewriting -subj's /CN=... as a path.
# openssl's output goes to a log, printed when a step fails. The steps are
# chained with &&: set -e does not apply inside a function called as an if
# condition, as deploy is.
make_certs() {
	if ! (
		cd "$work" &&
			export MSYS_NO_PATHCONV=1 &&
			printf 'basicConstraints=critical,CA:TRUE\nkeyUsage=critical,keyCertSign,cRLSign\n' >ca.ext &&
			printf 'subjectAltName=DNS:%s,DNS:%s.cluster.local,DNS:localhost,IP:127.0.0.1\nbasicConstraints=CA:FALSE\nkeyUsage=critical,digitalSignature,keyEncipherment\nextendedKeyUsage=serverAuth\n' "$keycloak_host" "$keycloak_host" >tls.ext &&
			openssl req -new -newkey rsa:2048 -nodes -keyout ca.key -out ca.csr -subj "/CN=papercuts e2e test CA" &&
			openssl x509 -req -in ca.csr -signkey ca.key -out ca.crt -days 2 -extfile ca.ext &&
			openssl req -new -newkey rsa:2048 -nodes -keyout tls.key -out tls.csr -subj "/CN=$keycloak_host" &&
			openssl x509 -req -in tls.csr -CA ca.crt -CAkey ca.key -CAcreateserial -out tls.crt -days 2 -extfile tls.ext
	) >"$work/openssl.log" 2>&1; then
		err "openssl could not generate the test CA and Keycloak's certificate:"
		cat "$work/openssl.log" >&2
		return 1
	fi
}

# forward starts kubectl port-forward from a loopback port to port $2 of the
# service $1 in the background: the port $3, or one the OS picks when $3 is
# empty. Once the forward listens it sets forward_port to the local port and
# forward_pid to its process, and it fails when the forward does not listen
# within 30 seconds. cleanup stops every forward.
forward() {
	local svc=$1 remote=$2 local_port=${3:-} log pid port i
	log=$work/forward-$svc-$RANDOM.log
	kubectl -n "$namespace" port-forward --address 127.0.0.1 "svc/$svc" "$local_port:$remote" >"$log" 2>&1 &
	pid=$!
	forward_pids+=("$pid")
	for ((i = 0; i < 60; i++)); do
		port=$(sed -n 's/^Forwarding from 127\.0\.0\.1:\([0-9]*\) .*/\1/p' "$log" | tr -d '\r')
		if [ -n "$port" ]; then
			forward_port=$port
			forward_pid=$pid
			return 0
		fi
		kill -0 "$pid" 2>/dev/null || break
		sleep 0.5
	done
	err "kubectl port-forward to svc/$svc did not start:"
	cat "$log" >&2
	return 1
}

# deploy creates the cluster and everything in it, and sets server_url and
# keycloak_url. On failure it returns 1, leaving the cluster for print_state.
# Every step checks its own status: set -e does not apply inside a function
# called as an if condition.
deploy() {
	local postgres_image server_port resource deadline
	postgres_image=$(sed -n '/^  postgres:/,/^  [a-z]/s/^ *image: *//p' "$compose_file" | head -n 1 | tr -d '\r')
	if [ -z "$postgres_image" ]; then
		err "cannot read the postgres image from $compose_file"
		return 1
	fi

	kind create cluster --name "$cluster" --config "$manifests/kind.yaml" --kubeconfig "$KUBECONFIG" --wait 2m || return 1
	make_certs || return 1
	task docker:build IMAGE="$image" || return 1
	kind load docker-image "$image" --name "$cluster" || return 1

	kubectl apply -f "$manifests/namespace.yaml" || return 1
	kubectl -n "$namespace" create secret tls keycloak-tls --cert="$workw/tls.crt" --key="$workw/tls.key" || return 1
	kubectl -n "$namespace" create secret generic test-ca --from-file=ca.crt="$workw/ca.crt" || return 1
	sed "s|__POSTGRES_IMAGE__|$postgres_image|" "$manifests/postgres.yaml" | kubectl apply -f - || return 1
	kubectl apply -f "$manifests/keycloak.yaml" || return 1
	# The server discovers Keycloak at startup and fails fast without it.
	kubectl -n "$namespace" rollout status deploy/postgres --timeout="$rollout_timeout" || return 1
	kubectl -n "$namespace" rollout status deploy/keycloak --timeout="$rollout_timeout" || return 1

	forward keycloak "$keycloak_port" || return 1
	keycloak_url=https://127.0.0.1:$forward_port/realms/papercuts

	# A free loopback port for the server: a throwaway forward lets the OS
	# pick one, and is stopped again.
	forward keycloak "$keycloak_port" || return 1
	server_port=$forward_port
	kill "$forward_pid" 2>/dev/null || true
	resource=http://127.0.0.1:$server_port/mcp
	sed -e "s|__PAPERCUTS_IMAGE__|$image|" -e "s|__PAPERCUTS_RESOURCE__|$resource|" "$manifests/papercuts.yaml" |
		kubectl apply -f - || return 1
	kubectl -n "$namespace" rollout status deploy/papercuts --timeout="$rollout_timeout" || return 1
	if ! forward papercuts 8080 "$server_port"; then
		err "could not forward 127.0.0.1:$server_port, the port in PAPERCUTS_AUTH_RESOURCE, to the server; another program may have taken it since it was picked, so run the target again"
		return 1
	fi
	server_url=http://127.0.0.1:$server_port

	deadline=$((SECONDS + ready_timeout))
	until curl -fsS -o /dev/null --max-time 2 "$server_url/readyz" 2>/dev/null; do
		if [ "$SECONDS" -ge "$deadline" ]; then
			err "timed out after ${ready_timeout}s waiting for GET /readyz to return 200 at $server_url"
			return 1
		fi
		sleep 1
	done
	printf '\nCluster:  %s\nServer:   %s (MCP %s)\nKeycloak: %s\n\n' "$cluster" "$server_url" "$resource" "$keycloak_url"
}

server_url=""
keycloak_url=""
status=0

# Clear whatever a killed or kept run left behind, then start fresh.
delete_cluster
teardown_owed=1
if ! deploy; then
	status=1
	err "deploying cluster $cluster failed"
	print_state
	print_logs papercuts keycloak
fi
if [ "$status" -eq 0 ]; then
	PAPERCUTS_E2E_URL=$server_url \
		PAPERCUTS_E2E_ISSUER=$issuer \
		PAPERCUTS_E2E_ISSUER_URL=$keycloak_url \
		PAPERCUTS_E2E_CA=$workw/ca.crt \
		go test -count=1 -tags e2e_kind ./test/e2e/kind/... || status=$?
	if [ "$status" -ne 0 ]; then
		print_logs papercuts keycloak
	fi
fi
if [ "$status" -ne 0 ]; then
	err "e2e kind tests failed against cluster $cluster"
fi
# cleanup, the EXIT trap, deletes the cluster and the image unless KEEP=1.
exit "$status"
