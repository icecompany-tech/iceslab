#!/usr/bin/env bash
# Reproducible, offline QA rehearsal for the Go api-stand install/update/rollback.
#
# Usage:
#   scripts/ops/test-go-stand-upgrade.sh OLD_REF NEW_REF
#
# The script archives both refs without changing the worktree, builds each copy,
# and runs them against a private Compose project containing only loopback-bound
# PostgreSQL 16 and Redis 7. Docker images must already exist locally.

set -Eeuo pipefail

if [[ $# -ne 2 || -z "$1" || -z "$2" ]]; then
    printf 'usage: %s OLD_REF NEW_REF\n' "$0" >&2
    exit 2
fi

OLD_REF=$1
NEW_REF=$2
SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)" || exit 1
REPO_ROOT="$(cd -- "$SCRIPT_DIR/../.." && pwd)" || exit 1
readonly OLD_REF NEW_REF SCRIPT_DIR REPO_ROOT

die() {
    printf 'error: %s\n' "$*" >&2
    exit 1
}

need_command() {
    command -v "$1" >/dev/null 2>&1 || die "required command not found: $1"
}

for command in bash curl docker git go mktemp openssl python3 tar; do
    need_command "$command"
done

OLD_COMMIT="$(git -C "$REPO_ROOT" rev-parse --verify --end-of-options "${OLD_REF}^{commit}")" \
    || die "old ref is not a commit: $OLD_REF"
NEW_COMMIT="$(git -C "$REPO_ROOT" rev-parse --verify --end-of-options "${NEW_REF}^{commit}")" \
    || die "new ref is not a commit: $NEW_REF"
[[ -n "$OLD_COMMIT" && -n "$NEW_COMMIT" ]] || die 'resolved commit ref is empty'
readonly OLD_COMMIT NEW_COMMIT

docker info >/dev/null 2>&1 || die 'Docker daemon is not available'
docker image inspect postgres:16-alpine redis:7-alpine >/dev/null 2>&1 \
    || die 'postgres:16-alpine and redis:7-alpine must already be in the local Docker cache'

TMP_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/iceslab-go-stand.XXXXXX")" \
    || die 'mktemp failed'
[[ -n "$TMP_ROOT" && -d "$TMP_ROOT" ]] || die 'mktemp returned an invalid directory'
PROJECT_NAME="iceslab-go-stand-${BASHPID}-${RANDOM}"
COMPOSE_FILE="$TMP_ROOT/compose.yml"
OLD_TREE="$TMP_ROOT/old"
NEW_TREE="$TMP_ROOT/new"
OLD_BIN="$TMP_ROOT/old-iceslab"
NEW_BIN="$TMP_ROOT/new-iceslab"
OLD_LOG="$TMP_ROOT/old-api.log"
NEW_LOG="$TMP_ROOT/new-api.log"
readonly TMP_ROOT PROJECT_NAME COMPOSE_FILE OLD_TREE NEW_TREE OLD_BIN NEW_BIN OLD_LOG NEW_LOG

API_PID=''
SUB_PID=''
PG_CONTAINER=''
REDIS_CONTAINER=''
PG_PORT=''
REDIS_PORT=''
API_PORT=''

stop_sub() {
    if [[ -n "$SUB_PID" ]]; then
        kill "$SUB_PID" 2>/dev/null || true
        for _ in {1..20}; do
            kill -0 "$SUB_PID" 2>/dev/null || break
            sleep 0.25
        done
        if kill -0 "$SUB_PID" 2>/dev/null; then
            kill -KILL "$SUB_PID" 2>/dev/null || true
        fi
        wait "$SUB_PID" 2>/dev/null || true
        SUB_PID=''
    fi
}
stop_publisher() {
    if [[ -n "$API_PID" ]] && kill -0 "$API_PID" 2>/dev/null; then
        kill "$API_PID" 2>/dev/null || true
        for _ in {1..20}; do
            kill -0 "$API_PID" 2>/dev/null || break
            sleep 0.25
        done
        if kill -0 "$API_PID" 2>/dev/null; then
            kill -KILL "$API_PID" 2>/dev/null || true
        fi
    fi
    if [[ -n "$API_PID" ]]; then
        wait "$API_PID" 2>/dev/null || true
    fi
    API_PID=''
}

stop_api() {
    stop_sub
    stop_publisher
}

cleanup() {
    local status=$?
    local cleanup_status=0
    trap - EXIT INT TERM
    set +e
    stop_api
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
        for used_port in "${PG_PORT:-}" "${REDIS_PORT:-}" "${API_PORT:-}" "${SNAPSHOT_PORT:-}" "${SUB_PORT:-}"; do
            [[ -n "$used_port" && "$candidate" == "$used_port" ]] && used=true
        done
        [[ "$used" == true ]] && continue
        if port_is_free "$candidate"; then
            printf '%s\n' "$candidate"
            return 0
        fi
    done
    die 'could not find distinct free loopback ports'
}

PG_PORT=$(pick_port)
REDIS_PORT=$(pick_port)
API_PORT=$(pick_port)
SNAPSHOT_PORT=$(pick_port)
SUB_PORT=$(pick_port)
RESTORE_PORT=$(pick_port)

# Ephemeral CA trusted only by these two child processes.
(
    cd -- "$TMP_ROOT"
    umask 077
    openssl req -x509 -newkey ed25519 -nodes -days 1 -subj /CN=upgrade-ca \
        -addext 'basicConstraints=critical,CA:TRUE,pathlen:0' -addext 'keyUsage=critical,keyCertSign,cRLSign' \
        -keyout ca.key -out ca.crt
    for peer in server client; do
        openssl req -new -newkey ed25519 -nodes -subj "/CN=$peer" -keyout "$peer.key" -out "$peer.csr"
        printf 'basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=%sAuth\n' "$peer" > "$peer.ext"
        if [[ "$peer" == server ]]; then echo 'subjectAltName=IP:127.0.0.1' >> "$peer.ext"; fi
        openssl x509 -req -in "$peer.csr" -CA ca.crt -CAkey ca.key -CAcreateserial \
            -days 1 -extfile "$peer.ext" -out "$peer.crt"
        openssl verify -x509_strict -CAfile ca.crt "$peer.crt"
    done
    printf 'icp_%s' "$(openssl rand -hex 24)" > operator
)

mkdir -p "$OLD_TREE" "$NEW_TREE"
native_paths=(go.work apps/node/go.mod apps/panel packages/contract)
git -C "$REPO_ROOT" archive --format=tar --output="$TMP_ROOT/old.tar" "$OLD_COMMIT" -- "${native_paths[@]}"
git -C "$REPO_ROOT" archive --format=tar --output="$TMP_ROOT/new.tar" "$NEW_COMMIT" -- "${native_paths[@]}"
tar -xf "$TMP_ROOT/old.tar" -C "$OLD_TREE"
tar -xf "$TMP_ROOT/new.tar" -C "$NEW_TREE"

# Each archive must contain its own native binary and migration history.
OLD_MIGRATIONS="$OLD_TREE/apps/panel/db/migrations"
NEW_MIGRATIONS="$NEW_TREE/apps/panel/db/migrations"
[[ -d "$OLD_MIGRATIONS" && -d "$NEW_MIGRATIONS" ]] ||
    die 'native stand rehearsal requires Go panel migrations in both refs; use a separate legacy rollback rehearsal'
readonly OLD_MIGRATIONS NEW_MIGRATIONS
rm -f -- "$TMP_ROOT/old.tar" "$TMP_ROOT/new.tar"

(
    cd -- "$OLD_TREE/apps/panel"
    GOPROXY=off go build -o "$OLD_BIN" ./cmd/iceslab
)
(
    cd -- "$NEW_TREE/apps/panel"
    GOPROXY=off go build -o "$NEW_BIN" ./cmd/iceslab
)

cat >"$COMPOSE_FILE" <<EOF
services:
  postgres:
    image: postgres:16-alpine
    environment:
      POSTGRES_USER: postgres
      POSTGRES_PASSWORD: iceslab-go-stand-local
      POSTGRES_DB: iceslab_go_stand_test
    ports:
      - "127.0.0.1:${PG_PORT}:5432"
    volumes:
      - pgdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U postgres -d iceslab_go_stand_test"]
      interval: 2s
      timeout: 2s
      retries: 30
    restart: "no"
  redis:
    image: redis:7-alpine
    command: ["redis-server", "--appendonly", "yes", "--save", "60", "1"]
    ports:
      - "127.0.0.1:${REDIS_PORT}:6379"
      - "127.0.0.1:${RESTORE_PORT}:6380"
    volumes:
      - redisdata:/data
    healthcheck:
      test: ["CMD", "redis-cli", "ping"]
      interval: 2s
      timeout: 2s
      retries: 30
    restart: "no"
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

PG_DB=iceslab_go_stand_test
PG_DSN="postgres://postgres:iceslab-go-stand-local@127.0.0.1:${PG_PORT}/iceslab_go_stand_test?sslmode=disable"
REDIS_URL="redis://127.0.0.1:${REDIS_PORT}/11"
readonly JWT_SECRET='iceslab-go-stand-local-jwt-secret-2026'

sql() {
    docker exec "$PG_CONTAINER" psql -X -U postgres -d "$PG_DB" -v ON_ERROR_STOP=1 -Atqc "$1"
}

run_migrate() {
    local binary=$1 migration_dir=$2 label=$3 output role=api-stand
    if [[ $binary == "$NEW_BIN" ]]; then role=api; fi
    if ! output=$(env -i PATH="$PATH" HOME="${HOME:-/tmp}" \
        ICESLAB_STAND_DATABASE_URL="$PG_DSN" "$binary" "$role" migrate "$migration_dir" 2>&1); then
        printf '%s\n' "$output" >&2
        die "$label $role migration failed"
    fi
    printf '%s migration: PASS\n' "$label"
}

start_api() {
    local binary=$1 worktree=$2 label=$3 log_file=$4 role=api-stand
    if [[ $binary == "$NEW_BIN" ]]; then role=api; fi
    stop_publisher
    (
        cd -- "$worktree/apps/panel"
        exec env -i PATH="$PATH" HOME="${HOME:-/tmp}" \
            ICESLAB_STAND_DATABASE_URL="$PG_DSN" \
            ICESLAB_STAND_REDIS_URL="$REDIS_URL" \
            ICESLAB_STAND_JWT_SECRET="$JWT_SECRET" \
            ICESLAB_STAND_LISTEN="127.0.0.1:${API_PORT}" \
            ICESLAB_STAND_PUBLIC_URL="http://127.0.0.1:${API_PORT}" \
            ICESLAB_STAND_PANEL_PUBLIC_IP=127.0.0.1 \
            ICESLAB_STAND_API_SNAPSHOT_LISTEN="127.0.0.1:$SNAPSHOT_PORT" \
            ICESLAB_STAND_API_SNAPSHOT_TLS_CERT="$TMP_ROOT/server.crt" \
            ICESLAB_STAND_API_SNAPSHOT_TLS_KEY="$TMP_ROOT/server.key" \
            ICESLAB_STAND_API_SNAPSHOT_CLIENT_CA="$TMP_ROOT/ca.crt" \
            ICESLAB_STAND_API_SNAPSHOT_EVERY_SEC=1 \
            NODE_ENV=test "$binary" "$role"
    ) >"$log_file" 2>&1 &
    API_PID=$!
    for _ in {1..40}; do
        health_code=$(curl --noproxy '*' --silent --show-error --max-time 2 \
            -o /dev/null -w '%{http_code}' "http://127.0.0.1:${API_PORT}/health" 2>/dev/null || true)
        if [[ "$health_code" == 200 && -n "$API_PID" ]] && kill -0 "$API_PID" 2>/dev/null; then
            printf '%s health: HTTP 200\n' "$label"
            return 0
        fi
        if ! kill -0 "$API_PID" 2>/dev/null; then
            tail -n 40 "$log_file" >&2 || true
            die "$label api-stand exited before health"
        fi
        sleep 1
    done
    tail -n 40 "$log_file" >&2 || true
    die "$label api-stand health timeout"
}

stop_api
run_migrate "$OLD_BIN" "$OLD_MIGRATIONS" "old"
sql "CREATE TABLE IF NOT EXISTS public.__go_stand_qa_probe (marker text PRIMARY KEY, value text NOT NULL); INSERT INTO public.__go_stand_qa_probe(marker,value) VALUES ('go-stand-upgrade','${OLD_COMMIT}') ON CONFLICT (marker) DO UPDATE SET value=EXCLUDED.value;"
[[ "$(sql "SELECT value FROM public.__go_stand_qa_probe WHERE marker='go-stand-upgrade'")" == "$OLD_COMMIT" ]] \
    || die 'control row was not written after old install'
stream_id='a15149f7-63c9-4960-b5cc-910b0d878aba'
user_id='2efaa5ff-a9d3-4bad-b675-5216f6958153'
token=$(openssl rand -hex 16)
operator_hash=$(openssl dgst -sha256 -r "$TMP_ROOT/operator")
operator_hash=${operator_hash%% *}
sql "INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,
    amneziawg_public_key,naive_password,xray_uuid,updated_at,hwid_device_limit)
    VALUES ('$user_id','qa123456','upgrade-probe','$token','test','test','test','test',gen_random_uuid(),now(),1);
    INSERT INTO api_tokens(id,name,token_hash,scopes)
    VALUES(gen_random_uuid(),'upgrade-probe','$operator_hash','[\"users:write\",\"users:read\"]');"

probe_sub() {
    kill -0 "$SUB_PID" || die "sub exited during $1"
    python3 -I "$SCRIPT_DIR/check-go-stand-subscription.py" "$1" "$TMP_ROOT" \
        "$API_PORT" "$SNAPSHOT_PORT" "$SUB_PORT" "$user_id" "$token" "$stream_id"
}

check_pair() {
    local binary=$1 label=$2 count=$3 before
    before=$(sql "SELECT count(*) FROM subscription_request_history WHERE user_id='$user_id' AND format='raw'")
    env -i PATH="$PATH" HOME="${HOME:-/tmp}" SUB_LISTEN="127.0.0.1:$SUB_PORT" \
        SUB_SNAPSHOT_URL="https://127.0.0.1:$SNAPSHOT_PORT/snapshot" \
        SUB_TLS_CERT="$TMP_ROOT/client.crt" SUB_TLS_KEY="$TMP_ROOT/client.key" SUB_TLS_CA="$TMP_ROOT/ca.crt" \
        "$binary" sub >"$TMP_ROOT/$label-sub.log" 2>&1 &
    SUB_PID=$!
    probe_sub "$label"
    kill -0 "$SUB_PID" && kill -0 "$API_PID" || die "$label process exited"
    [[ $(sql "SELECT count(*) FROM subscription_request_history WHERE user_id='$user_id' AND format='plain'") == "$count" ]] \
        || die "$label duplicated or lost a journal event"
    if [[ "$label" != rollback ]]; then
        for _ in {1..40}; do
            if [[ $(sql "SELECT EXISTS(SELECT FROM hwid_user_devices WHERE user_id='$user_id' AND hwid='phone')
                AND (SELECT count(*) FROM subscription_request_history WHERE user_id='$user_id' AND format='raw') > $before") == t ]]; then
                return
            fi
            sleep 0.25
        done
        die "$label missing subscription history or device"
    fi
}

start_api "$OLD_BIN" "$OLD_TREE" 'old' "$OLD_LOG"
check_pair "$OLD_BIN" old 1
probe_sub drained
stop_publisher
probe_sub offline
offline_events="SELECT count(*),count(DISTINCT user_agent) FROM subscription_request_history
    WHERE user_id='$user_id' AND format='raw' AND user_agent IN ('qa-offline-1','qa-offline-2','qa-offline-3')"
[[ $(sql "$offline_events") == '0|0' ]] || die 'offline events persisted before upgrade'

run_migrate "$NEW_BIN" "$NEW_MIGRATIONS" "new update"
[[ "$(sql "SELECT value FROM public.__go_stand_qa_probe WHERE marker='go-stand-upgrade'")" == "$OLD_COMMIT" ]] \
    || die 'control row changed during new update'
[[ "$(sql "SELECT string_agg(nspname,',' ORDER BY nspname) FROM pg_namespace WHERE nspname IN ('panel','panel_scheduler','public')")" == 'panel,panel_scheduler,public' ]] \
    || die 'expected panel schemas are missing after new update'
stream_state="SELECT last_sequence,skipped_sequences FROM panel.subscription_journal_streams WHERE stream_id='$stream_id'"
[[ "$(sql "$stream_state")" == '1|0' ]] || die 'upgrade changed journal position or invented historical gaps'
start_api "$NEW_BIN" "$NEW_TREE" 'new' "$NEW_LOG"
probe_sub drained
[[ $(sql "$offline_events") == '3|3' ]] || die 'old sub lost or duplicated queued requests during upgrade'
stop_sub
check_pair "$NEW_BIN" new 2
[[ "$(sql "$stream_state")" == '4|2' ]] || die 'upgrade lost or duplicated gaps'
probe_sub drained
stop_publisher
probe_sub offline-revoked

# The only writer is stopped. Save the revoked state before the rollback
# probe rotates the link. No live database or external backup is accepted.
node_id='aa56fce1-dc4f-4727-94a4-b7e69f27cc2d'
receipt='aaf48e40-b042-4a67-8268-1efe42aa18ed'
sql "BEGIN;
    INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at)
        VALUES ('$node_id','restore-probe','127.0.0.1:1',decode(repeat('00',32),'hex'),now());
    INSERT INTO user_traffic(user_id,used_traffic_bytes,lifetime_traffic_bytes)
        VALUES ('$user_id',116,232) ON CONFLICT (user_id) DO UPDATE
        SET used_traffic_bytes=116,lifetime_traffic_bytes=232;
    INSERT INTO node_stats_poll_cursors(node_id,observation_id,scheduled_at)
        VALUES ('$node_id','$receipt',now());
    INSERT INTO panel.node_counter_snapshots(node_id,observation_id,counters)
        VALUES ('$node_id','$receipt','{\"total\":[123,456]}');
    INSERT INTO node_user_traffic_snapshot(node_id,user_id,protocol,engine,cum_in,cum_out,updated_at)
        VALUES ('$node_id','$user_id','shadowsocks','singbox',123,456,now());
    COMMIT;"
accounting="SELECT count(*)=1 AND bool_and(t.used_traffic_bytes=116 AND t.lifetime_traffic_bytes=232
    AND s.protocol='shadowsocks' AND s.engine='singbox' AND s.cum_in=123 AND s.cum_out=456
    AND c.observation_id='$receipt' AND c.lease_token IS NULL AND c.lease_until IS NULL
    AND b.counters='{\"total\":[123,456]}'::jsonb)
    FROM user_traffic t JOIN node_user_traffic_snapshot s USING(user_id)
    JOIN node_stats_poll_cursors c USING(node_id)
    JOIN panel.node_counter_snapshots b USING(node_id,observation_id)
    WHERE t.user_id='$user_id' AND s.node_id='$node_id'"
[[ $(sql "$accounting") == t ]] || die 'missing pre-backup accounting'
history="SELECT count(*),max(id) FROM subscription_request_history WHERE user_id='$user_id'"
before_history=$(sql "$history")
docker exec "$PG_CONTAINER" pg_dump -U postgres -d "$PG_DB" -Fc --no-owner --no-acl >"$TMP_ROOT/postgres.dump"
docker exec "$REDIS_CONTAINER" redis-cli -n 11 SET qa:restore "$OLD_COMMIT" >/dev/null
docker exec "$REDIS_CONTAINER" sh -ec 'redis-cli --rdb /tmp/qa.rdb >/dev/null; redis-check-rdb /tmp/qa.rdb >/dev/null; cat /tmp/qa.rdb' >"$TMP_ROOT/redis.rdb"
docker exec "$REDIS_CONTAINER" redis-cli -n 11 SET qa:restore changed >/dev/null

run_migrate "$OLD_BIN" "$OLD_MIGRATIONS" 'old rollback'
[[ "$(sql "SELECT value FROM public.__go_stand_qa_probe WHERE marker='go-stand-upgrade'")" == "$OLD_COMMIT" ]] \
    || die 'control row changed during old rollback'
start_api "$OLD_BIN" "$OLD_TREE" 'old rollback' "$OLD_LOG"
[[ $(sql "SELECT sub_revoked_at IS NOT NULL AND subscription_token='$token' FROM users WHERE id='$user_id'") == t ]] \
    || die 'rollback changed the subscription token or cleared the revocation'
probe_sub offline-revoked
stop_sub
check_pair "$OLD_BIN" rollback 3
probe_sub drained
[[ $(sql "$offline_events") == '3|3' ]] || die 'rollback changed offline request history'
[[ "$(sql "$stream_state")" == '5|2' ]] || die 'application rollback lost journal gaps'
stop_api

# Exercise a deliberately incompatible schema on a throwaway clone. Retain
# both the original and the incompatible copy through all restore checks.
restore_database() {
    PG_DB=$1
    docker exec "$PG_CONTAINER" createdb -U postgres -T template0 "$PG_DB"
    docker exec -i "$PG_CONTAINER" pg_restore -U postgres -d "$PG_DB" --single-transaction \
        --exit-on-error --no-owner --no-acl <"$TMP_ROOT/postgres.dump"
}
restore_database qa_incompatible
[[ $(sql "$history") == "$before_history" && $(sql "$accounting") == t &&
   $(sql "$stream_state") == '4|2' ]] || die 'wrong migration starting point'
sql "ALTER TABLE users RENAME COLUMN subscription_token TO incompatible_token"
if sql 'SELECT subscription_token FROM users LIMIT 0' >/dev/null 2>&1; then
    die 'incompatible migration did not break the old query'
fi
[[ $(sql "SELECT count(*) FROM users WHERE id='$user_id' AND incompatible_token IS NOT NULL") == 1 ]] \
    || die 'incompatible copy missing probe'
restore_database qa_restored
PG_DSN="postgres://postgres:iceslab-go-stand-local@127.0.0.1:${PG_PORT}/$PG_DB?sslmode=disable"
docker exec -i -u redis "$REDIS_CONTAINER" sh -ec 'mkdir /tmp/restored; cat >/tmp/restored/dump.rdb' <"$TMP_ROOT/redis.rdb"
docker exec -d -u redis "$REDIS_CONTAINER" redis-server --dir /tmp/restored --port 6380 --appendonly no --save "" --protected-mode no
for _ in {1..40}; do
    if [[ $(docker exec "$REDIS_CONTAINER" redis-cli -p 6380 -n 11 GET qa:restore 2>/dev/null) == "$OLD_COMMIT" ]]; then break; fi
    sleep 0.25
done
[[ $(docker exec "$REDIS_CONTAINER" redis-cli -p 6380 -n 11 GET qa:restore) == "$OLD_COMMIT" &&
   $(docker exec "$REDIS_CONTAINER" redis-cli -n 11 GET qa:restore) == changed ]] || die 'Redis restore isolation'
REDIS_URL="redis://127.0.0.1:${RESTORE_PORT}/11"
run_migrate "$OLD_BIN" "$OLD_MIGRATIONS" 'restored rollback'
[[ $(sql "$history") == "$before_history" && $(sql "$stream_state") == '4|2' &&
   $(sql "$accounting") == t && $(sql "$offline_events") == '3|3' &&
   $(sql "SELECT sub_revoked_at IS NOT NULL AND subscription_token='$token' FROM users WHERE id='$user_id'") == t &&
   $(sql "SELECT count(*) FROM hwid_user_devices WHERE user_id='$user_id' AND hwid='phone'") == 1 ]] \
    || die 'restored snapshot differs from the drained backup'
start_api "$OLD_BIN" "$OLD_TREE" 'restored rollback' "$OLD_LOG"
check_pair "$OLD_BIN" rollback 3
probe_sub drained
stop_api
[[ $(sql "$stream_state") == '5|2' && $(sql "$accounting") == t &&
   $(sql "$offline_events") == '3|3' &&
   $(sql "SELECT count(*) FROM subscription_request_history WHERE user_id='$user_id' AND format='plain'") == 3 ]] \
    || die 'restored rollback changed accounting or duplicated journal entries'
printf 'PASS: incompatible schema isolated, PostgreSQL and Redis restored, traffic and revocation preserved\n'

printf 'PASS: old install, new update, old application rollback; control row and health 200 stable\n'
printf 'refs: old=%s new=%s\n' "$OLD_COMMIT" "$NEW_COMMIT"
printf 'ports: postgres=%s redis=%s api=%s (loopback only)\n' "$PG_PORT" "$REDIS_PORT" "$API_PORT"
