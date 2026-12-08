#!/usr/bin/env bash
# The container smoke test (docs/design/mvp.md § 11; issue #26, scenarios 4 to
# 6), run by the CI smoke job:
#
#   scripts/ci-smoke.sh
#
# It copies deploy/.env.example to deploy/.env, checks the resolved compose
# config (password handling, published ports, publish host, pins, the auth
# variables' passthrough), then runs
# the stack with COMPOSE_PROFILES= and EMBEDDING_ENABLED=false, waits for
# /readyz on 127.0.0.1:8080, sends one MCP tools/list, and stops the server to
# check its exit code. It always removes the stack, volumes included, and
# prints the compose logs when a check fails.
#
# The stack runs as the compose project papercuts-smoke (SMOKE_PROJECT
# overrides it), so a local run never touches the default project's data. It
# needs port 8080 free on 127.0.0.1, and refuses to run when deploy/.env
# already exists. Needs docker with compose 2.20 or later, curl, and jq.

set -euo pipefail
cd "$(dirname "$0")/.."

readonly project=${SMOKE_PROJECT:-papercuts-smoke}
readonly compose_file=deploy/docker-compose.yml
readonly env_file=deploy/.env
readonly base=http://127.0.0.1:8080
readonly ready_timeout=120
# A password with every character that would need URL encoding.
readonly password='p@ss/w:rd#1'
readonly tools='["papercuts_add_addendum","papercuts_get","papercuts_record_occurrence","papercuts_report","papercuts_search","papercuts_update"]'

failures=0
pass() { printf 'ok:   %s\n' "$*"; }
fail() {
	printf 'FAIL: %s\n' "$*" >&2
	failures=$((failures + 1))
}
# jq and docker on Windows may end lines with CRLF; strip the CR.
jqr() { jq "$@" | tr -d '\r'; }
compose() { MSYS_NO_PATHCONV=1 docker compose -p "$project" -f "$compose_file" "$@"; }

if [ -e "$env_file" ]; then
	printf 'error: %s exists; move it aside first: the smoke test creates it from deploy/.env.example\n' "$env_file" >&2
	exit 1
fi
tmp=$(mktemp -d)
started=false
cleanup() {
	local status=$?
	if [ "$started" = true ]; then
		if [ "$status" -ne 0 ] || [ "$failures" -ne 0 ]; then
			printf '\n--- docker compose logs (%s) ---\n' "$project" >&2
			compose logs --no-color >&2 || true
			printf -- '--- end of logs ---\n' >&2
		fi
		compose down -v --remove-orphans --rmi local >/dev/null 2>&1 || true
	fi
	rm -f "$env_file"
	rm -rf "$tmp"
}
trap cleanup EXIT

printf '$ cp deploy/.env.example deploy/.env\n'
cp deploy/.env.example "$env_file"

# --- AC4.1: config resolves, and fails naming POSTGRES_PASSWORD without it ---
if compose config -q; then
	pass "compose config succeeds with deploy/.env copied from deploy/.env.example"
else
	fail "compose config fails with deploy/.env copied from deploy/.env.example"
fi
: >"$tmp/empty.env"
# docker on Windows needs a Windows path; pwd -W gives one under Git Bash.
empty_env="$(cd "$tmp" && { pwd -W 2>/dev/null || pwd; })/empty.env"
status=0
out=$(env -u POSTGRES_PASSWORD MSYS_NO_PATHCONV=1 docker compose -p "$project" -f "$compose_file" --env-file "$empty_env" config 2>&1) || status=$?
if [ "$status" -ne 0 ] && [[ $out == *POSTGRES_PASSWORD* ]]; then
	pass "without POSTGRES_PASSWORD compose config fails naming it"
else
	fail "without POSTGRES_PASSWORD compose config exited $status with: $out"
fi

# Resolved configs, every profile included.
cfg_default=$(compose --profile '*' config --format json)
cfg_open=$(PAPERCUTS_PUBLISH_HOST=0.0.0.0 compose --profile '*' config --format json)
cfg_password=$(POSTGRES_PASSWORD=$password compose --profile '*' config --format json)

# --- AC4.8: every image and the model carry a version -----------------------
bad=$(jqr -r '.services | to_entries[] | select(.value.image != null and .key != "papercuts") | .value.image
	| select(((test("@sha256:[0-9a-f]{64}$") or test(":[A-Za-z0-9_][A-Za-z0-9_.-]*$")) | not) or test(":latest(@|$)"))' <<<"$cfg_default")
if [ -z "$bad" ]; then
	pass "every image is pinned: $(jqr -r '[.services[] | .image // empty] | unique | join(", ")' <<<"$cfg_default")"
else
	fail "unpinned images: $bad"
fi
model=$(jqr -r '.services["ollama-pull"].command | if .[0] == "pull" then .[1] else "" end' <<<"$cfg_default")
if [[ $model =~ ^[a-z0-9._/-]+:[A-Za-z0-9_][A-Za-z0-9_.-]*$ && $model != *:latest ]]; then
	pass "ollama-pull pulls the tagged model $model"
else
	fail "ollama-pull's model '$model' carries no explicit tag"
fi
if [ "$(jqr -r '.services.papercuts.environment.EMBEDDING_MODEL' <<<"$cfg_default")" = "$model" ]; then
	pass "EMBEDDING_MODEL defaults to the pulled model"
else
	fail "EMBEDDING_MODEL is not the pulled model $model"
fi

# --- AC4.3: exactly one published port: papercuts 8080 on 127.0.0.1 ----------
ports=$(jqr -c '[.services | to_entries[] | .key as $s | .value.ports[]? | {service: $s, host_ip, published, target}]' <<<"$cfg_default")
if [ "$ports" = '[{"service":"papercuts","host_ip":"127.0.0.1","published":"8080","target":8080}]' ]; then
	pass "the only published port is papercuts 8080 on 127.0.0.1"
else
	fail "published ports are $ports"
fi

# --- AC4.4: the publish host reaches both the mapping and the container ------
for c in "default 127.0.0.1 $(jqr -c '[.services.papercuts.ports[0].host_ip, .services.papercuts.environment.PAPERCUTS_PUBLISH_HOST]' <<<"$cfg_default")" \
	"0.0.0.0 0.0.0.0 $(jqr -c '[.services.papercuts.ports[0].host_ip, .services.papercuts.environment.PAPERCUTS_PUBLISH_HOST]' <<<"$cfg_open")"; do
	read -r name want got <<<"$c"
	if [ "$got" = "[\"$want\",\"$want\"]" ]; then
		pass "PAPERCUTS_PUBLISH_HOST $name: port published on $want and passed to the container"
	else
		fail "PAPERCUTS_PUBLISH_HOST $name: [port host_ip, container value] = $got, want $want for both"
	fi
done

# --- AC4.5: the password stays out of the URL -------------------------------
url=$(jqr -r '.services.papercuts.environment.PAPERCUTS_DATABASE_URL' <<<"$cfg_password")
pgpassword=$(jqr -r '.services.papercuts.environment.PGPASSWORD' <<<"$cfg_password")
if [[ $url != *"$password"* && $url != *p@ss* && $pgpassword == "$password" ]]; then
	pass "PAPERCUTS_DATABASE_URL ($url) has no password; PGPASSWORD carries it"
else
	fail "PAPERCUTS_DATABASE_URL is '$url' and PGPASSWORD is '$pgpassword'"
fi

# --- #60 AC5.2: the auth variables pass through only when set ----------------
auth_vars='["PAPERCUTS_AUTH_AUDIENCE","PAPERCUTS_AUTH_ENABLED","PAPERCUTS_AUTH_ISSUER","PAPERCUTS_AUTH_RESOURCE","PAPERCUTS_AUTH_SCOPES","PAPERCUTS_AUTH_TOKEN_PROFILE"]'
cfg_auth=$(PAPERCUTS_AUTH_ENABLED=true PAPERCUTS_AUTH_ISSUER=https://idp.example/realms/x \
	PAPERCUTS_AUTH_RESOURCE=https://papercuts.example/mcp PAPERCUTS_AUTH_AUDIENCE=api://papercuts \
	PAPERCUTS_AUTH_SCOPES='papercuts read' PAPERCUTS_AUTH_TOKEN_PROFILE=rfc9068 \
	compose --profile '*' config --format json)
want_auth='{"PAPERCUTS_AUTH_AUDIENCE":"api://papercuts","PAPERCUTS_AUTH_ENABLED":"true","PAPERCUTS_AUTH_ISSUER":"https://idp.example/realms/x","PAPERCUTS_AUTH_RESOURCE":"https://papercuts.example/mcp","PAPERCUTS_AUTH_SCOPES":"papercuts read","PAPERCUTS_AUTH_TOKEN_PROFILE":"rfc9068"}'
got_auth=$(jqr -cS --argjson vars "$auth_vars" '.services.papercuts.environment | with_entries(select(.key as $k | $vars | index($k)))' <<<"$cfg_auth")
if [ "$got_auth" = "$want_auth" ]; then
	pass "the auth variables set in the shell reach the papercuts service"
else
	fail "the papercuts service's auth variables are $got_auth, want $want_auth"
fi
# A bare key whose variable is unset resolves to null, which compose leaves
# out of the container's environment; any string, the empty one included,
# would reach the server.
got_auth=$(jqr -c --argjson vars "$auth_vars" '[.services.papercuts.environment | to_entries[] | select(.value != null and (.key as $k | $vars | index($k))) | .key]' <<<"$cfg_default")
if [ "$got_auth" = '[]' ]; then
	pass "with the auth variables unset, none reaches the papercuts service, not even as an empty string"
else
	fail "with the auth variables unset, the papercuts service has $got_auth"
fi

# --- AC5.1, AC6.1: the stack without Ollama, with the special password -------
ollama_before=$(docker image ls -q ollama/ollama | tr -d '\r')
printf "\$ COMPOSE_PROFILES= EMBEDDING_ENABLED=false POSTGRES_PASSWORD='%s' docker compose -f %s up -d --build\n" "$password" "$compose_file"
started=true
COMPOSE_PROFILES='' EMBEDDING_ENABLED=false POSTGRES_PASSWORD=$password compose up -d --build

deadline=$((SECONDS + ready_timeout))
until curl -fsS -o /dev/null --max-time 2 "$base/readyz" 2>/dev/null; do
	if [ "$SECONDS" -ge "$deadline" ]; then
		fail "GET $base/readyz did not return 200 within ${ready_timeout}s"
		exit 1
	fi
	sleep 1
done
pass "GET $base/readyz returned 200 (password '$password')"

services=$(compose ps -a --format '{{.Service}}' | tr -d '\r' | sort | paste -sd ' ' -)
if [ "$services" = "papercuts postgres" ]; then
	pass "the stack has exactly the containers: $services"
else
	fail "the stack has containers '$services', want 'papercuts postgres'"
fi
# --- #60 AC5.2: the running server got no auth variable ----------------------
# Compose passes an unset bare key as an entry without '=', which Docker
# leaves out of the process environment. (The server would also have refused
# PAPERCUTS_AUTH_ENABLED set to the empty string, and not reached /readyz.)
container=$(compose ps -q papercuts | tr -d '\r')
auth_env=$(docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$container" | tr -d '\r' | grep '^PAPERCUTS_AUTH_[A-Z_]*=' || true)
if [ -z "$auth_env" ]; then
	pass "the papercuts container's environment sets no PAPERCUTS_AUTH_* variable"
else
	fail "the papercuts container's environment sets: $auth_env"
fi

# --- AC6.3: no Ollama image or model was pulled ------------------------------
if [ -n "$ollama_before" ]; then
	printf 'skip: an ollama/ollama image was present before the run, so the no-pull check is not meaningful here\n'
elif [ -z "$(docker image ls -q ollama/ollama | tr -d '\r')" ]; then
	pass "no ollama/ollama image was pulled"
else
	fail "an ollama/ollama image was pulled"
fi

# --- AC4.4: the default publish host gives the info line, once ---------------
logs=$(compose logs --no-color --no-log-prefix papercuts)
if [ "$(grep -c 'relies on PAPERCUTS_PUBLISH_HOST publishing it on loopback only' <<<"$logs" || true)" = 1 ] &&
	! grep -q 'has no authentication; it is reachable from other hosts' <<<"$logs"; then
	pass "serve logged the loopback-publishing info line once and no warning"
else
	fail "want the loopback-publishing info line once and no warning in the server log"
fi

# --- AC6.2: one MCP tools/list names exactly the six tools -------------------
resp=$(curl -sS --max-time 10 -X POST "$base/mcp" \
	-H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
	-d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}' | tr -d '\r')
# The response is a JSON body or an SSE stream of data: lines.
if [[ $resp == *'data: '* ]]; then
	resp=$(sed -n 's/^data: //p' <<<"$resp")
fi
if jqr -e --argjson want "$tools" '.jsonrpc == "2.0" and .id == 1 and .error == null and ([.result.tools[].name] | sort) == $want' <<<"$resp" >/dev/null; then
	pass "tools/list returned the six tools"
else
	fail "tools/list returned: $resp"
fi

# --- AC4.6: stop lets the server drain and exit 0 ----------------------------
compose stop papercuts
code=$(compose ps -a --format '{{.ExitCode}}' papercuts | tr -d '\r')
if [ "$code" = 0 ]; then
	pass "docker compose stop papercuts: the server exited 0"
else
	fail "docker compose stop papercuts: the server exited $code, want 0"
fi

if [ "$failures" -ne 0 ]; then
	printf '\n%d smoke check(s) failed\n' "$failures" >&2
	exit 1
fi
printf '\nAll smoke checks passed\n'
