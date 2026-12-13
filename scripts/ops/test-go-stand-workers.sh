#!/usr/bin/env bash
# Reproducible, offline QA smoke for the Go stand and its worker roles.
#
# Usage:
#   scripts/ops/test-go-stand-workers.sh REF
#
# The role names and environment variables intentionally mirror cmd/iceslab:
#   api-stand
#   api-stand worker scheduler
#   api-stand worker geo
#   worker memberships
#   user-update-stand worker notifications
#
# No TypeScript backend is started. Docker images must already exist locally.

set -Eeuo pipefail

if [[ $# -ne 1 || -z "$1" ]]; then
    printf 'usage: %s REF\n' "$0" >&2
    exit 2
fi

REF=$1
SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)" || exit 1
REPO_ROOT="$(cd -- "$SCRIPT_DIR/../.." && pwd)" || exit 1
readonly REF SCRIPT_DIR REPO_ROOT

die() {
    printf 'error: %s\n' "$*" >&2
    exit 1
}

need_command() {
    command -v "$1" >/dev/null 2>&1 || die "required command not found: $1"
}

for command in bash curl docker git go mktemp tar python3 sha256sum; do
    need_command "$command"
done

COMMIT="$(git -C "$REPO_ROOT" rev-parse --verify --end-of-options "${REF}^{commit}")" \
    || die "ref is not a commit: $REF"
[[ -n "$COMMIT" ]] || die 'resolved commit ref is empty'
readonly COMMIT

docker compose version >/dev/null 2>&1 || die 'Docker Compose plugin is required'
docker info >/dev/null 2>&1 || die 'Docker daemon is not available'
docker image inspect postgres:16-alpine redis:7-alpine >/dev/null 2>&1 \
    || die 'postgres:16-alpine and redis:7-alpine must already be in the local Docker cache'

TMP_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/iceslab-go-stand-workers.XXXXXX")" \
    || die 'mktemp failed'
[[ -n "$TMP_ROOT" && -d "$TMP_ROOT" ]] || die 'mktemp returned an invalid directory'
PROJECT_NAME="iceslab-go-stand-workers-${BASHPID}-${RANDOM}"
COMPOSE_FILE="$TMP_ROOT/compose.yml"
TREE="$TMP_ROOT/tree"
BIN="$TMP_ROOT/iceslab"
API_LOG="$TMP_ROOT/api.log"
readonly TMP_ROOT PROJECT_NAME COMPOSE_FILE TREE BIN API_LOG

NOTIFICATIONS_PID=''
SINK_PID=''
API_PID=''
PG_CONTAINER=''
REDIS_CONTAINER=''
PG_PORT=''
REDIS_PORT=''
API_PORT=''

stop_pid() {
    local pid=$1
    if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
        kill "$pid" 2>/dev/null || true
        for _ in {1..20}; do
            kill -0 "$pid" 2>/dev/null || break
            sleep 0.25
        done
        if kill -0 "$pid" 2>/dev/null; then
            kill -KILL "$pid" 2>/dev/null || true
        fi
    fi
}

stop_all_roles() {
    stop_pid "$API_PID"
    stop_pid "$NOTIFICATIONS_PID"
    NOTIFICATIONS_PID=''
    API_PID=''
    stop_pid "$SINK_PID"
    SINK_PID=''
}

cleanup() {
    local status=$?
    local cleanup_status=0
    trap - EXIT INT TERM
    set +e
    stop_all_roles
    if [[ -n "$PROJECT_NAME" && -f "$COMPOSE_FILE" ]]; then
        if ! (cd -- "$TMP_ROOT" && docker compose -p "$PROJECT_NAME" -f "$COMPOSE_FILE" down --volumes --remove-orphans) >/dev/null 2>&1; then
            cleanup_status=1
            printf 'error: Compose cleanup failed for project %s\n' "$PROJECT_NAME" >&2
        fi
    fi
    if [[ -n "$TMP_ROOT" && -d "$TMP_ROOT" ]]; then
        if ! rm -rf -- "$TMP_ROOT"; then
            cleanup_status=1
            printf 'error: temporary directory cleanup failed: %s\n' "$TMP_ROOT" >&2
        fi
    fi
    if (( status == 0 && cleanup_status != 0 )); then
        status=$cleanup_status
    fi
    exit "$status"
}

trap cleanup EXIT
trap 'exit 130' INT TERM

port_is_free() {
    ! (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null
}

pick_port() {
    local candidate used used_port
    for _ in {1..200}; do
        candidate=$((20000 + RANDOM % 20000))
        used=false
        for used_port in "${PG_PORT:-}" "${REDIS_PORT:-}" "${API_PORT:-}"; do
            [[ -n "$used_port" && "$candidate" == "$used_port" ]] && used=true
        done
        [[ "$used" == true ]] && continue
        if port_is_free "$candidate"; then
            printf '%s\n' "$candidate"
            return 0
        fi
    done
    die 'could not find three free loopback ports'
}

PG_PORT=$(pick_port)
REDIS_PORT=$(pick_port)
API_PORT=$(pick_port)

mkdir -p "$TREE"
git -C "$REPO_ROOT" archive --format=tar --output="$TMP_ROOT/tree.tar" "$COMMIT"
tar -xf "$TMP_ROOT/tree.tar" -C "$TREE"
rm -f -- "$TMP_ROOT/tree.tar"

(
    cd -- "$TREE/apps/panel"
    CGO_ENABLED=0 GOPROXY=off go build -o "$BIN" ./cmd/iceslab
)

cat >"$COMPOSE_FILE" <<EOF
services:
  postgres:
    networks: [default, private]
    image: postgres:16-alpine
    environment:
      POSTGRES_USER: postgres
      POSTGRES_PASSWORD: iceslab-go-stand-workers-local
      POSTGRES_DB: iceslab_go_stand_workers
    ports:
      - "127.0.0.1:${PG_PORT}:5432"
    volumes:
      - pgdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U postgres -d iceslab_go_stand_workers"]
      interval: 2s
      timeout: 2s
      retries: 30
    restart: "no"
  redis:
    networks: [default, private]
    image: redis:7-alpine
    command: ["redis-server", "--appendonly", "yes", "--save", "60", "1"]
    ports:
      - "127.0.0.1:${REDIS_PORT}:6379"
    volumes:
      - redisdata:/data
    healthcheck:
      test: ["CMD", "redis-cli", "ping"]
      interval: 2s
      timeout: 2s
      retries: 30
    restart: "no"
  # The Go binary is static. Reuse the cached image only as a runtime.
  # Built-in Geo downloads must encounter an offline network here.
  geo: &worker
    image: redis:7-alpine
    entrypoint: ["/iceslab"]
    command: ["api-stand", "worker", "geo"]
    volumes: ["$BIN:/iceslab:ro"]
    networks: [private]
    environment: &stand
      ICESLAB_STAND_DATABASE_URL: &database postgres://postgres:iceslab-go-stand-workers-local@postgres:5432/iceslab_go_stand_workers?sslmode=disable
  scheduler:
    <<: *worker
    command: ["api-stand", "worker", "scheduler"]
    environment:
      <<: *stand
      ICESLAB_STAND_REDIS_URL: redis://redis:6379/11
      ICESLAB_STAND_PANEL_PUBLIC_IP: 127.0.0.1
  memberships:
    <<: *worker
    command: ["worker", "memberships"]
    environment:
      DATABASE_URL: *database
networks:
  private:
    internal: true
volumes:
  pgdata:
  redisdata:
EOF

(cd -- "$TMP_ROOT" && docker compose -p "$PROJECT_NAME" -f "$COMPOSE_FILE" up -d --pull never postgres redis)
PG_CONTAINER="$(cd -- "$TMP_ROOT" && docker compose -p "$PROJECT_NAME" -f "$COMPOSE_FILE" ps -q postgres)"
REDIS_CONTAINER="$(cd -- "$TMP_ROOT" && docker compose -p "$PROJECT_NAME" -f "$COMPOSE_FILE" ps -q redis)"
[[ -n "$PG_CONTAINER" && -n "$REDIS_CONTAINER" ]] || die 'Compose did not create the private database containers'

for _ in {1..60}; do
    pg_health=$(docker inspect --format '{{.State.Health.Status}}' "$PG_CONTAINER" 2>/dev/null || true)
    redis_health=$(docker inspect --format '{{.State.Health.Status}}' "$REDIS_CONTAINER" 2>/dev/null || true)
    [[ "$pg_health" == healthy && "$redis_health" == healthy ]] && break
    sleep 1
done
[[ "$(docker inspect --format '{{.State.Health.Status}}' "$PG_CONTAINER")" == healthy ]] \
    || die 'private PostgreSQL container did not become healthy'
[[ "$(docker inspect --format '{{.State.Health.Status}}' "$REDIS_CONTAINER")" == healthy ]] \
    || die 'private Redis container did not become healthy'
[[ "$(docker exec "$REDIS_CONTAINER" redis-cli ping)" == PONG ]] || die 'private Redis health probe failed'

PG_DSN="postgres://postgres:iceslab-go-stand-workers-local@127.0.0.1:${PG_PORT}/iceslab_go_stand_workers?sslmode=disable"
REDIS_URL="redis://127.0.0.1:${REDIS_PORT}/11"
JWT_SECRET='iceslab-go-stand-workers-local-jwt-secret-2026'
readonly PG_DSN REDIS_URL JWT_SECRET

sql() {
    docker exec "$PG_CONTAINER" psql -X -U postgres -d iceslab_go_stand_workers -v ON_ERROR_STOP=1 -Atqc "$1"
}

run_stand_migrate() {
    local output
    if ! output=$(env -i PATH="$PATH" HOME="${HOME:-/tmp}" \
        ICESLAB_STAND_DATABASE_URL="$PG_DSN" "$BIN" api-stand migrate "$TREE/apps/panel-backend/prisma/migrations" 2>&1); then
        printf '%s\n' "$output" >&2
        die 'api-stand migration failed'
    fi
    printf 'api-stand migrate: PASS\n'
}

run_membership_migrate() {
    local output
    if ! output=$(env -i PATH="$PATH" HOME="${HOME:-/tmp}" \
        DATABASE_URL="$PG_DSN" "$BIN" memberships migrate 2>&1); then
        printf '%s\n' "$output" >&2
        die 'memberships migrate failed'
    fi
    printf 'memberships migrate: PASS\n'
}

start_api() {
    stop_all_roles
    (
        cd -- "$TREE/apps/panel"
        exec env -i PATH="$PATH" HOME="${HOME:-/tmp}" \
            ICESLAB_STAND_DATABASE_URL="$PG_DSN" \
            ICESLAB_STAND_REDIS_URL="$REDIS_URL" \
            ICESLAB_STAND_JWT_SECRET="$JWT_SECRET" \
            ICESLAB_STAND_LISTEN="127.0.0.1:${API_PORT}" \
            ICESLAB_STAND_PUBLIC_URL="http://127.0.0.1:${API_PORT}" \
            ICESLAB_STAND_PANEL_PUBLIC_IP=127.0.0.1 \
            NODE_ENV=test "$BIN" api-stand
    ) >"$API_LOG" 2>&1 &
    API_PID=$!
    for _ in {1..40}; do
        health_code=$(curl --noproxy '*' --silent --show-error --max-time 2 \
            -o /dev/null -w '%{http_code}' "http://127.0.0.1:${API_PORT}/health" 2>/dev/null || true)
        if [[ "$health_code" == 200 ]] && kill -0 "$API_PID" 2>/dev/null; then
            printf 'api-stand health: HTTP 200\n'
            return 0
        fi
        if ! kill -0 "$API_PID" 2>/dev/null; then
            tail -n 40 "$API_LOG" >&2 || true
            die 'api-stand exited before health'
        fi
        sleep 1
    done
    tail -n 40 "$API_LOG" >&2 || true
    die 'api-stand health timeout'
}

compose() {
    (cd -- "$TMP_ROOT" && docker compose -p "$PROJECT_NAME" -f "$COMPOSE_FILE" "$@")
}

start_notifications() {
    python3 - "$TMP_ROOT" "$user_id" <<'PY' &
import http.server, json, pathlib, sys
root = pathlib.Path(sys.argv[1])

class Sink(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        payload = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        valid = (self.path == '/notify' and payload['event'] == 'user.created'
                 and payload['data']['userId'] == sys.argv[2])
        with (root / 'deliveries').open('a') as f:
            print('ok' if valid else 'invalid', file=f)
        self.send_response(204 if valid else 400)
        self.end_headers()

with http.server.HTTPServer(('127.0.0.1', 0), Sink) as server:
    (root / 'sink.port').write_text(str(server.server_port))
    server.serve_forever()
PY
    SINK_PID=$!
    for _ in {1..50}; do
        [[ -s "$TMP_ROOT/sink.port" ]] && break
        sleep 0.1
    done
    local url="http://127.0.0.1:$(cat "$TMP_ROOT/sink.port")/notify"
    recipient="webhook:$(printf %s "$url" | sha256sum | cut -d ' ' -f1)"
    env -i PATH="$PATH" HOME="${HOME:-/tmp}" ICESLAB_STAND_DATABASE_URL="$PG_DSN" \
        ICESLAB_STAND_WEBHOOK_URLS="$url" "$BIN" user-update-stand worker notifications \
        >"$TMP_ROOT/notifications.log" 2>&1 &
    NOTIFICATIONS_PID=$!
}

run_stand_migrate
run_membership_migrate
sql "CREATE TABLE IF NOT EXISTS public.__go_stand_workers_probe (marker text PRIMARY KEY, value text NOT NULL); INSERT INTO public.__go_stand_workers_probe(marker,value) VALUES ('go-stand-workers','$COMMIT') ON CONFLICT (marker) DO UPDATE SET value=EXCLUDED.value;"
[[ "$(sql "SELECT value FROM public.__go_stand_workers_probe WHERE marker='go-stand-workers'")" == "$COMMIT" ]] \
    || die 'synthetic control row was not preserved'
start_api
compose up -d --pull never geo scheduler memberships
user_id='107f2198-4080-4614-9e6e-aac547e84d3c'
start_notifications
# Wait for queue registration, including the last process to start.
for attempt in {1..40}; do
    for pid in "$API_PID" "$SINK_PID" "$NOTIFICATIONS_PID"; do
        kill -0 "$pid" 2>/dev/null || die 'API, local sink or notifications exited early'
    done
    panel_queues=$(sql "SELECT count(*) FROM panel.river_queue WHERE name IN ('geo_sets','inbound_sync','memberships','memberships_entry_roster','notifications')")
    scheduler_queues=$(sql "SELECT count(*) FROM panel_scheduler.river_queue WHERE name IN ('scheduler','scheduler_node_health','scheduler_node_metrics')")
    if [[ "$panel_queues" == 5 && "$scheduler_queues" == 3 ]]; then
        break
    fi
    (( attempt < 40 )) || die "River queue registration timed out (panel $panel_queues/5, scheduler $scheduler_queues/3)"
    sleep 1
done
# The membership producer runs through the real CLI. Only the notification
# job is seeded directly so that the worker has a single synthetic destination.
sql "INSERT INTO users (id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,
    amneziawg_public_key,naive_password,xray_uuid,updated_at)
    VALUES ('$user_id','worker01','worker-probe',gen_random_uuid()::text,'test','test','test','test',gen_random_uuid(),now())"
env -i PATH="$PATH" HOME="${HOME:-/tmp}" DATABASE_URL="$PG_DSN" \
    "$BIN" memberships set "$user_id" --all >/dev/null
sql "INSERT INTO panel.river_job (kind,queue,args,max_attempts)
    VALUES ('user_notification','notifications',jsonb_build_object(
    'event','user.created','userId','$user_id','username','worker-probe',
    'recipient','$recipient','signatureRequired',false),3)"

for attempt in {1..75}; do
    completed=$(sql "SELECT
        EXISTS (SELECT FROM panel.river_job WHERE kind='membership_reconcile' AND args->>'userId'='$user_id' AND state='completed')
        AND NOT EXISTS (SELECT FROM panel.river_job WHERE kind='membership_node' AND args->>'userId'='$user_id'),
        EXISTS (SELECT FROM panel.river_job WHERE kind='user_notification' AND args->>'userId'='$user_id' AND state='completed'),
        EXISTS (SELECT FROM panel_scheduler.river_job WHERE kind='scheduled_operation' AND args->>'name' IN ('node-healthcheck-poll','node-stats-poll') AND state='completed'),
        (SELECT count(DISTINCT g.id) FROM geo_sets g JOIN panel.river_job j ON j.args->>'setId'=g.id::text
            WHERE j.kind='geo_fetch' AND j.state='completed' AND g.source_type='builtin'
              AND g.status='broken' AND g.current_version_id IS NULL)=2")
    [[ "$completed" == 't|t|t|t' ]] && break
    (( attempt < 75 )) || die "worker results (memberships, notifications, scheduler, offline geo): $completed"
    sleep 1
done
[[ "$(cat "$TMP_ROOT/deliveries")" == ok ]] || die 'expected one verified webhook'
[[ "$(compose ps --status running -q geo scheduler memberships | wc -l)" -eq 3 ]] || die 'worker stopped early'
kill -0 "$API_PID" "$NOTIFICATIONS_PID" "$SINK_PID" || die 'local process stopped early'
printf 'PASS: membership reconcile, one webhook, scheduled poll and two offline Geo refusals\n'
[[ "$(sql "SELECT value FROM public.__go_stand_workers_probe WHERE marker='go-stand-workers'")" == "$COMMIT" ]] \
    || die 'synthetic control row changed after worker smoke'
stop_all_roles

printf 'PASS: api-stand, scheduler, geo, memberships and notifications smoke; control row stable\n'
printf 'ref: %s\n' "$COMMIT"
printf 'ports: postgres=%s redis=%s api=%s (loopback only)\n' "$PG_PORT" "$REDIS_PORT" "$API_PORT"
