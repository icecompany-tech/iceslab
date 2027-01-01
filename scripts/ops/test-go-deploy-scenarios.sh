#!/usr/bin/env bash
# Scenario test for deploy-go using local Docker, git and health simulators.
set -Eeuo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
DEPLOY="$SCRIPT_DIR/deploy-go.sh"
source "$SCRIPT_DIR/go-route.sh"
[[ $EUID == 0 ]] || { printf 'SKIP: deploy-go scenarios require root\n'; exit 0; }

tmp=$(mktemp -d "${TMPDIR:-/tmp}/iceslab-go-deploy-scenarios.XXXXXXXX")
cleanup() { local status=$?; trap - EXIT INT TERM; rm -rf -- "$tmp"; exit "$status"; }
trap cleanup EXIT
trap 'exit 130' INT TERM
mock_bin="$tmp/bin"
mkdir -p "$mock_bin"

cat >"$mock_bin/git" <<'MOCK_GIT'
#!/usr/bin/env bash
set -Eeuo pipefail
printf 'git|%s\n' "$*" >>"$MOCK_GIT_LOG"
if [[ ${1:-} == clone ]]; then
  [[ ${MOCK_SCENARIO:-} != clone-fail ]] || exit 37
  target=${@: -1}
  mkdir -p "$target/scripts/ops" "$target/apps/panel"
  touch "$target/.mock-target" "$target/scripts/ops/go-queue-preflight."{py,lua}
  mkdir -p "$target/scripts"
  for file in scripts/iceslab.sh scripts/ops/deploy-go.sh scripts/ops/go-route.sh scripts/ops/go-workers.sh scripts/ops/go-recover.py scripts/ops/enable-go-recovery.sh; do
    if [[ -n ${MOCK_GO_REPO_ROOT:-} && -f $MOCK_GO_REPO_ROOT/$file ]]; then
      mkdir -p "$target/$(dirname -- "$file")"
      cp "$MOCK_GO_REPO_ROOT/$file" "$target/$file"
      chmod 700 "$target/$file"
    else
      touch "$target/$file"
    fi
  done
  if [[ -n ${MOCK_GO_COMPOSE_SOURCE:-} && -f $MOCK_GO_COMPOSE_SOURCE ]]; then cp "$MOCK_GO_COMPOSE_SOURCE" "$target/docker-compose.go.yml"; else touch "$target/docker-compose.go.yml"; fi
  if [[ -n ${MOCK_GO_GHCR_SOURCE:-} && -f $MOCK_GO_GHCR_SOURCE ]]; then cp "$MOCK_GO_GHCR_SOURCE" "$target/docker-compose.go-ghcr.yml"; else touch "$target/docker-compose.go-ghcr.yml"; fi
  if [[ -n ${MOCK_GO_DOCKERFILE_SOURCE:-} && -f $MOCK_GO_DOCKERFILE_SOURCE ]]; then cp "$MOCK_GO_DOCKERFILE_SOURCE" "$target/apps/panel/Dockerfile"; else touch "$target/apps/panel/Dockerfile"; fi
  if [[ -n ${MOCK_GO_IMAGES_SOURCE:-} && -f $MOCK_GO_IMAGES_SOURCE ]]; then
    cp "$MOCK_GO_IMAGES_SOURCE" "$target/scripts/ops/go-images.sh"
    chmod 700 "$target/scripts/ops/go-images.sh"
  fi
  exit 0
fi
[[ ${1:-} == -C ]] || exit 2
root=$2; shift 2
case "${1:-}" in
  sparse-checkout)
    [[ ${2:-} == set && ${3:-} == --no-cone && ${4:-} == --stdin ]] || exit 2
    paths=$(cat)
    [[ $paths == *'/docker-compose.go.yml'* && $paths == *'/docker-compose.go-ghcr.yml'* && $paths == *'/scripts/'* && $paths == *'/apps/panel/Dockerfile'* ]] || exit 2
    printf 'git|sparse-checkout|%s\n' "$root" >>"$MOCK_GIT_LOG"
    ;;
  checkout) printf 'git|checkout|%s\n' "$root" >>"$MOCK_GIT_LOG" ;;
  ls-tree) printf '%s\n' "${MOCK_LS_TREE:-}" ;;
  remote) printf '%s\n' 'https://github.com/icecompany-tech/iceslab.git' ;;
  branch) printf '%s\n' blackhole ;;
  status|fetch|merge-base) ;;
  hash-object)
    [[ -f "$root/.mock-target" && "${2:-}" == --no-filters && "${3:-}" == -- && -f "$root/${4:-}" ]] || exit 2
    if [[ ${MOCK_SCENARIO:-} == legacy-queue-unverified ]]; then
      printf '%040d\n' 2
    else
      printf '%040d\n' 1
    fi
    ;;
  rev-parse)
    if [[ "${3:-}" == "$MOCK_TARGET_SHA":scripts/ops/go-queue-preflight.* || "${3:-}" == "$MOCK_TARGET_SHA":scripts/ops/go-images.sh ]]; then
      [[ -f "$root/.mock-target" && "${2:-}" == --verify ]] || exit 2
      printf '%040d\n' 1
    elif [[ ${MOCK_SCENARIO:-} == legacy-sha-race && "$root" == "${MOCK_LEGACY_ROOT:-}" ]]; then
      n=0; [[ -f "$MOCK_LEGACY_SHA_COUNT" ]] && n=$(<"$MOCK_LEGACY_SHA_COUNT"); n=$((n + 1)); printf '%s\n' "$n" >"$MOCK_LEGACY_SHA_COUNT"
      if (( n >= 2 )); then printf '%s\n' "$MOCK_LATE_LEGACY_SHA"; else printf '%s\n' "$MOCK_SOURCE_SHA"; fi
    elif [[ "$*" == *FETCH_HEAD* || "$root" == */next || -f "$root/.mock-target" ]]; then printf '%s\n' "$MOCK_TARGET_SHA"; else printf '%s\n' "$MOCK_SOURCE_SHA"; fi
    ;;
  *) exit 2 ;;
esac
MOCK_GIT
chmod 700 "$mock_bin/git"

cat >"$mock_bin/mv" <<'MOCK_MV'
#!/usr/bin/env bash
set -Eeuo pipefail
destination=${@: -1}
if [[ ${MOCK_SCENARIO:-} == publish-fail && ${1:-} == -T && $destination == "$MOCK_GO_BASE/installed" ]]; then
  exit 39
fi
source_file=${3:-}
if [[ ${1:-} == -T && $destination == "$MOCK_GO_BASE/installed" && -f "$source_file" ]]; then
  value=$(<"$source_file")
  if [[ ${MOCK_SCENARIO:-} == term-during-stop-restore-fail && $value == "$MOCK_SOURCE_SHA" ]]; then
    exit 40
  fi
  if [[ ${MOCK_SCENARIO:-} == final-publish-fail && $value == "$MOCK_TARGET_SHA" ]]; then
    exit 41
  fi
  /bin/mv "$@"
  if [[ ( ${MOCK_SCENARIO:-} == term-after-pending || ${MOCK_SCENARIO:-} == recovery-late-inventory || ${MOCK_SCENARIO:-} == recovery-unhealthy || ${MOCK_SCENARIO:-} == recovery-stale-river || ${MOCK_SCENARIO:-} == recovery-frontend-503 || ${MOCK_SCENARIO:-} == recovery-no-health-frontend-workers || ${MOCK_SCENARIO:-} == recovery-api-no-health ) && $value == iceslab-update-pending:* ]]; then
    kill -TERM "$PPID"
    sleep 1
    exit 143
  fi
  if [[ ${MOCK_SCENARIO:-} == term-after-final-sha && $value == "$MOCK_TARGET_SHA" ]]; then
    kill -TERM "$PPID"
    sleep 1
    exit 143
  fi
  exit 0
fi
exec /bin/mv "$@"
MOCK_MV
chmod 700 "$mock_bin/mv"

cat >"$mock_bin/curl" <<'MOCK_CURL'
#!/usr/bin/env bash
set -Eeuo pipefail
n=0; [[ -f "$MOCK_HEALTH_COUNT" ]] && n=$(<"$MOCK_HEALTH_COUNT"); n=$((n + 1)); printf '%s\n' "$n" >"$MOCK_HEALTH_COUNT"
url=${@: -1}
if [[ ${MOCK_SCENARIO:-} == recovery-frontend-503 && $url == */ ]]; then printf '503\n'
elif [[ ( ${MOCK_SCENARIO:-} == health-fail || ${MOCK_SCENARIO:-} == recovery-unhealthy ) && $n -ge 2 ]]; then printf '503\n'
else printf '200\n'; fi
MOCK_CURL
chmod 700 "$mock_bin/curl"

cat >"$mock_bin/python3" <<'MOCK_PYTHON'
#!/usr/bin/env bash
set -Eeuo pipefail
if [[ ${1:-} == -I && ${2:-} != -c ]]; then
  [[ -f "$2" && "$3" == "$ICESLAB_DIR" && -f "$4" ]]
  case $2 in
    "$MOCK_GO_BASE"/rollback/*/next/scripts/ops/go-queue-preflight.py)
      printf 'queue-preflight|early\n' >>"$MOCK_ACTIONS"
      exit "${MOCK_QUEUE_EARLY_STATUS:-0}"
      ;;
    "$MOCK_GO_BASE/src/scripts/ops/go-queue-preflight.py")
      printf 'queue-preflight|late\n' >>"$MOCK_ACTIONS"
      exit "${MOCK_QUEUE_LATE_STATUS:?unexpected late preflight}"
      ;;
    *) exit 2 ;;
  esac
fi
# Use the production parsers, including the subscription drain check.
[[ ${1:-} == -c || ( ${1:-} == -I && ${2:-} == -c ) ]] || exit 2
exec /usr/bin/python3 "$@"
MOCK_PYTHON
chmod 700 "$mock_bin/python3"

cat >"$mock_bin/docker" <<'MOCK_DOCKER'
#!/usr/bin/env bash
set -Eeuo pipefail
state_file=$(dirname -- "$0")/ghcr-state
if [[ ! -v MOCK_ACTIONS ]]; then source "$state_file"; fi
log() { printf '%s\n' "$*" >>"$MOCK_ACTIONS"; }
if [[ ${1:-} == pull ]]; then
  ref=${2:-}
  log "docker|pull|$*"
  case "$ref" in
    *iceslab-backend:sha-*) role=panel; id=1 ;;
    *iceslab-frontend:sha-*) role=web; id=2 ;;
    *iceslab-sub:sha-*) role=sub; id=3 ;;
    *) exit 2 ;;
  esac
  [[ ${MOCK_SCENARIO:-} != ghcr-pull-fail ]] || exit 43
  printf '%s|%s|%s\n' "$role" "$id" "$MOCK_TARGET_SHA" >>"$MOCK_GHCR_DIGESTS"
  exit 0
fi
if [[ ${1:-} == image && ${2:-} == inspect ]]; then
  if [[ ${3:-} == --format ]]; then
    format=${4:-}; ref=${5:-}
  else
    ref=${3:-}; format=${5:-}
  fi
  role=''
  case "$ref" in
    *iceslab-backend*) role=panel; id=1 ;;
    *iceslab-frontend*) role=web; id=2 ;;
    *iceslab-sub*) role=sub; id=3 ;;
    *) exit 2 ;;
  esac
  if [[ $ref == *@sha256:* ]]; then
    id=${ref: -1}
  fi
  case "$format" in
    '{{.Id}} {{index .Config.Labels "org.opencontainers.image.revision"}} {{index .Config.Labels "io.iceslab.service"}}')
      rev=$MOCK_TARGET_SHA; service=migrate
      [[ $role != web ]] || service=frontend
      [[ $role != sub ]] || service=sub
      if [[ $service == frontend ]]; then
        [[ ${MOCK_SCENARIO:-} != mixed-ui ]] || rev="${rev:0:39}4"
        [[ ${MOCK_SCENARIO:-} != changed-ui || ! -f "$MOCK_FIRST_STOP_DONE" ]] || id=8
      fi
      printf 'sha256:%064d %s %s\n' "$id" "$rev" "$service" ;;
    '{{range .RepoDigests}}{{println .}}{{end}}')
      image=iceslab-backend
      [[ $role != web ]] || image=iceslab-frontend
      [[ $role != sub ]] || image=iceslab-sub
      printf 'ghcr.io/icecompany-tech/%s@sha256:%064d\n' "$image" "$id" ;;
    '{{index .Config.Labels "org.opencontainers.image.revision"}}')
      if [[ ${MOCK_SCENARIO:-} == ghcr-wrong-revision ]]; then
        printf '%s\n' "$MOCK_SOURCE_SHA"
      elif [[ $ref == *@sha256:* ]]; then
        revision=$(awk -F'|' -v id="$id" '$2 == id { value = $3 } END { print value }' "$MOCK_GHCR_DIGESTS")
        printf '%s\n' "${revision:-$MOCK_SOURCE_SHA}"
      else
        printf '%s\n' "$MOCK_TARGET_SHA"
      fi ;;
    '{{json .Config.Cmd}}')
      case $role in
        panel) echo '["api"]' ;;
        sub) echo '["sub"]' ;;
        web) echo '["nginx","-g","daemon off;"]' ;;
      esac ;;
    '{{json .Config.Entrypoint}}')
      if [[ $role == web ]]; then echo '["/docker-entrypoint.sh"]'; else echo '["iceslab"]'; fi ;;
    '{{.Id}}') printf 'sha256:%064d\n' "$id" ;;
    *) exit 2 ;;
  esac
  exit 0
fi
id_for() {
  local service=$1 phase=$2 slot
  case "$service" in api) slot=1;; sub) slot=2;; frontend) slot=3;; postgres) slot=4;; redis) slot=5;; memberships) slot=6;; scheduler) slot=7;; geo) slot=8;; notifications) slot=9;; *) slot=0;; esac
  [[ $phase == old ]] && printf '111111111111111%s' "$slot" || printf '222222222222222%s' "$slot"
}
service_for_id() {
  case "${1: -1}" in
    1) printf '%s\n' api;; 2) printf '%s\n' sub;; 3) printf '%s\n' frontend;;
    4) printf '%s\n' postgres;; 5) printf '%s\n' redis;; 6) printf '%s\n' memberships;;
    7) printf '%s\n' scheduler;; 8) printf '%s\n' geo;; 9) printf '%s\n' notifications;;
    0) printf '%s\n' migrate;;
    *) return 1;;
  esac
}
running_has() { grep -q -- "^$1|" "$MOCK_RUNNING_IDS"; }
running_remove() {
  local service=$1 line
  local next=${MOCK_RUNNING_IDS}.next
  : >"$next"
  while IFS= read -r line; do
    [[ "$line" == "$service|"* ]] || printf '%s\n' "$line" >>"$next"
  done <"$MOCK_RUNNING_IDS"
  mv -f -- "$next" "$MOCK_RUNNING_IDS"
}
running_add() {
  local service=$1 phase=${2:-old}
  running_remove "$service"
  printf '%s|%s\n' "$service" "$(id_for "$service" "$phase")" >>"$MOCK_RUNNING_IDS"
}
if [[ ${1:-} == start ]]; then
  log "docker|start|$*"
  shift
  for container in "$@"; do
    service=$(service_for_id "$container") || exit 46
    [[ "$service" != postgres && "$service" != redis ]] || exit 46
    if [[ ${MOCK_SCENARIO:-} == partial-recovery || ${MOCK_SCENARIO:-} == partial-recovery-stop-fail ]] && [[ "$service" == scheduler ]]; then
      running_add "$service" old
      exit 45
    fi
    if [[ ${MOCK_SCENARIO:-} == inspect-after-start-fail && "$service" == scheduler ]]; then
      running_add "$service" old
      : >"$MOCK_START_SIDE_EFFECT"
      exit 45
    fi
    running_add "$service" old
  done
  exit 0
fi
if [[ ${1:-} == stop ]]; then
  log "docker|stop|$*"
  shift
  for container in "$@"; do
    service=$(service_for_id "$container") || exit 46
    [[ ${MOCK_SCENARIO:-} != partial-recovery-stop-fail || "$service" != memberships ]] || exit 47
    running_remove "$service"
  done
  exit 0
fi
if [[ ${1:-} == inspect ]]; then
  template=${3:-}; id="${@: -1}"
  if [[ ${MOCK_SCENARIO:-} == replacement-after-stop && -f "$MOCK_REPLACED" && "$id" == *7 ]]; then exit 1; fi
  if [[ ${MOCK_SCENARIO:-} == inspect-after-start-fail && -f "$MOCK_START_SIDE_EFFECT" && "$id" == *7 && $template == *'.State.Status'* ]]; then exit 46; fi
  if [[ $template == *'project.working_dir'* ]]; then printf '%s\n' "$MOCK_GO_BASE/src"; exit 0; fi
  if [[ $template == *'com.docker.compose.project"'* ]]; then printf '%s\n' "$MOCK_GO_PROJECT"; exit 0; fi
  if [[ $template == *'com.docker.compose.service'* ]]; then service_for_id "$id"; exit; fi
  if [[ $template == '{{.Image}}' ]]; then
    service=$(service_for_id "$id") || exit 46
    if [[ $MOCK_INSTALLED_GHCR == 1 && $id == 111* ]]; then
      case "$service" in
        frontend) image_id=8 ;;
        sub) image_id=7 ;;
        *) image_id=9 ;;
      esac
    else
      case "$service" in
        frontend) role=web ;;
        sub) role=sub ;;
        *) role=panel ;;
      esac
      image_id=$(awk -F'|' -v role="$role" '$1 == role { value = $2 } END { print value }' "$MOCK_GHCR_DIGESTS")
      [[ -n $image_id ]] || image_id=1
    fi
    printf 'sha256:%064d\n' "$image_id"
    exit 0
  fi
  if [[ $template == '{{json .Config.Cmd}}' ]]; then
    [[ $(service_for_id "$id") == sub ]] && printf '["sub"]\n' || printf '["worker"]\n'
    exit 0
  fi
  if [[ $template == '{{json .Config.Entrypoint}}' ]]; then
    printf '["/iceslab"]\n'
    exit 0
  fi
  if [[ $template == *'.Mounts'* ]]; then
    service=$(service_for_id "$id") || exit 46
    if [[ $template == *configured* ]]; then
      case "$service" in
        postgres) printf '{"mounts":[{"Type":"volume","Name":"%s_pgdata","Destination":"/var/lib/postgresql/data","RW":true}],"configured":[]}\n' "$MOCK_GO_PROJECT" ;;
        redis) printf '{"mounts":[{"Type":"volume","Name":"%s_redisdata","Destination":"/data","RW":true}],"configured":[]}\n' "$MOCK_GO_PROJECT" ;;
        *) printf '{"mounts":[],"configured":[]}\n' ;;
      esac
    else
      case "$service" in
        postgres) printf '[{"Name":"%s_pgdata"}]\n' "$MOCK_GO_PROJECT" ;;
        redis) printf '[{"Name":"%s_redisdata"}]\n' "$MOCK_GO_PROJECT" ;;
        *) printf '[]\n' ;;
      esac
    fi
    exit 0
  fi
  if [[ $template == *'RestartCount'* && $template == *'join .Config.Cmd'* ]]; then
    printf 'true 0 worker %s\n' "$(service_for_id "$id")"
    exit 0
  fi
  if [[ $template == *'join .Config.Cmd'* ]]; then
    printf 'true worker %s\n' "$(service_for_id "$id")"
    exit 0
  fi
  if [[ $template == *'.State.Running'* && $template == *'.State.Health.Status'* ]]; then
    service=$(service_for_id "$id") || exit 46
    health=none
    if [[ ${MOCK_SCENARIO:-} == recovery-api-no-health ]]; then
      health=none
    elif [[ $service == api || $service == sub ]]; then
      health=healthy
    fi
    [[ ${MOCK_SCENARIO:-} != recovery-unhealthy || $service != api ]] || health=unhealthy
    printf 'true %s\n' "$health"
    exit 0
  fi
  if [[ $template == *'.State.Running'* ]]; then printf 'true 0 worker %s\n' "$(service_for_id "$id")"; exit; fi
  if [[ $template == *'.State.Status'* ]]; then
    if running_has "$(service_for_id "$id")"; then printf '%s\n' running; else printf '%s\n' exited; fi
    exit
  fi
  exit 2
fi
[[ ${1:-} == compose ]] || exit 2
shift; op=''
for arg in "$@"; do
  case "$arg" in
    config|ps|build|stop|exec|down|up|start|pull) op=$arg; break ;;
    *) : ;;
  esac
done || true
log "compose|$op|$*"
case "$op" in
  config)
    if [[ "$*" == *' --format json'* ]]; then
      env_file=''
      for ((i=1; i<$#; i++)); do
        if [[ ${!i} == --env-file ]]; then j=$((i + 1)); env_file=${!j}; break; fi
      done
      [[ ( "$env_file" == */next.env || "$env_file" == go.env || "$env_file" == */go.env ) && -f "$env_file" ]]
      panel=$(sed -n 's/^GO_PANEL_IMAGE=//p' "$env_file")
      web=$(sed -n 's/^GO_WEB_IMAGE=//p' "$env_file")
      sub=$(sed -n 's/^GO_SUB_IMAGE=//p' "$env_file")
      source=$(sed -n 's/^GO_IMAGE_SOURCE=//p' "$env_file")
      if [[ $source == ghcr || $panel == ghcr.io/* ]]; then
        pg_project=$MOCK_GO_PROJECT
        pgdata=/var/lib/postgresql/data
        if [[ "$*" == *storage.yml* && $MOCK_SCENARIO == ghcr-directory-drift ]]; then pgdata+=/next; fi
        if [[ "$*" == *storage.yml* && $MOCK_SCENARIO == ghcr-storage-drift ]]; then pg_project=other; fi
        printf '{"services":{"migrate":{"image":"%s","pull_policy":"never"},"api":{"image":"%s","ports":[{"host_ip":"127.0.0.1","published":3181,"target":80,"protocol":"tcp"}],"pull_policy":"never"},"frontend":{"image":"%s","pull_policy":"never"},"sub":{"image":"%s","command":["sub"],"pull_policy":"never"},"geo":{"image":"%s","pull_policy":"never"},"scheduler":{"image":"%s","pull_policy":"never"},"memberships":{"image":"%s","pull_policy":"never"},"notifications":{"image":"%s","pull_policy":"never"},"postgres":{"image":"postgres:16-alpine","environment":{"PGDATA":"%s"},"volumes":[{"type":"volume","source":"pgdata","target":"/var/lib/postgresql/data"}],"pull_policy":"never"},"redis":{"image":"redis:7-alpine","volumes":[{"type":"volume","source":"redisdata","target":"/data"}],"pull_policy":"never"}},"volumes":{"pgdata":{"name":"%s_pgdata"},"redisdata":{"name":"%s_redisdata"}}}\n' "$panel" "$panel" "$web" "$sub" "$panel" "$panel" "$panel" "$panel" "$pgdata" "$pg_project" "$MOCK_GO_PROJECT"
        exit 0
      fi
      [[ ${MOCK_SCENARIO:-} != sub-image-drift ]] || sub=$panel
      worker=$panel
      [[ $MOCK_SCENARIO != worker-image-drift ]] || worker=$web
      printf '{"services":{"migrate":{"image":"%s"},"api":{"image":"%s"},"frontend":{"image":"%s"},"sub":{"image":"%s","command":["sub"],"build":{"target":"sub"}},"geo":{"image":"%s"},"scheduler":{"image":"%s"},"memberships":{"image":"%s"},"notifications":{"image":"%s"}}}\n' "$panel" "$panel" "$web" "$sub" "$panel" "$panel" "$worker" "$panel"
    fi
    exit 0
    ;;
  start|pull) exit 0 ;;
  build)
    [[ "$*" == *' -f - build '* ]]
    service=${@: -1}
    /usr/bin/python3 -c '
import json,sys
name, revision = sys.argv[1:]
assert json.load(sys.stdin) == {"services": {name: {"build": {"labels": {
    "org.opencontainers.image.revision": revision, "io.iceslab.service": name}}}}}
' "$service" "$MOCK_TARGET_SHA"
    [[ ${MOCK_SCENARIO:-} != build-fail ]] || exit 38
    [[ ${MOCK_SCENARIO:-} != sub-build-fail || ${@: -1} != sub ]] || exit 38
    exit 0
    ;;
  ps)
    service="${@: -1}"
    if [[ ${MOCK_SCENARIO:-} == legacy-live && ( $service == backend || $service == migrate ) ]]; then printf 'legacy-live\n'
    elif [[ ${MOCK_SCENARIO:-} == legacy-migrate-race && "$*" == *"$MOCK_LEGACY_ROOT"* ]]; then
      n=0; [[ -f "$MOCK_LEGACY_CHECK_COUNT" ]] && n=$(<"$MOCK_LEGACY_CHECK_COUNT"); n=$((n + 1)); printf '%s\n' "$n" >"$MOCK_LEGACY_CHECK_COUNT"
      if (( n >= 2 )); then printf 'legacy-migrate-live\n'; fi
    elif [[ $service == migrate && -f "$MOCK_FIRST_STOP_DONE" && ${MOCK_SCENARIO:-} == recovery-migrate-active-before-start ]]; then printf 'recovery-migrate-live\n'
    elif [[ $service == migrate && -f "$MOCK_FIRST_STOP_DONE" && ${MOCK_SCENARIO:-} == recovery-migrate-inventory-error-before-start ]]; then exit 49
    elif [[ $service == migrate && -f "$MOCK_FIRST_STOP_DONE" && ( ${MOCK_SCENARIO:-} == recovery-migrate-active-after-start || ${MOCK_SCENARIO:-} == recovery-migrate-inventory-error-after-start || ${MOCK_SCENARIO:-} == recovery-migrate-active-after-worker || ${MOCK_SCENARIO:-} == recovery-migrate-inventory-error-after-worker ) ]]; then
      n=0; [[ -f "$MOCK_RECOVERY_MIGRATE_CHECK_COUNT" ]] && n=$(<"$MOCK_RECOVERY_MIGRATE_CHECK_COUNT"); n=$((n + 1)); printf '%s\n' "$n" >"$MOCK_RECOVERY_MIGRATE_CHECK_COUNT"
      if (( n >= 2 )); then
        if [[ ${MOCK_SCENARIO:-} == recovery-migrate-active-after-start || ${MOCK_SCENARIO:-} == recovery-migrate-active-after-worker ]]; then printf 'recovery-migrate-live\n'; else exit 49; fi
      fi
    elif [[ ${MOCK_SCENARIO:-} == go-migrate-live && $service == migrate ]]; then printf 'go-migrate-live\n'
    elif [[ ${MOCK_SCENARIO:-} == go-live ]]; then printf 'go-live\n'
    elif [[ ${MOCK_SCENARIO:-} == writers-stopped ]]; then :
    elif [[ ${MOCK_SCENARIO:-} == ambiguous-inventory && $service == api ]]; then printf 'one\ntwo\n'
    elif [[ ${MOCK_SCENARIO:-} == missing-worker && $service == scheduler ]]; then :
    elif [[ $service == migrate && "$*" == *" ps -a -q migrate" ]]; then id_for migrate new
    elif [[ $service == migrate ]]; then :
    else
      if [[ ${MOCK_SCENARIO:-} == recovery-late-inventory && "$*" == *' api sub frontend postgres redis memberships scheduler geo notifications' ]]; then
        n=0; [[ -f "$MOCK_INVENTORY_CHECK_COUNT" ]] && n=$(<"$MOCK_INVENTORY_CHECK_COUNT"); n=$((n + 1)); printf '%s\n' "$n" >"$MOCK_INVENTORY_CHECK_COUNT"
        if (( n >= 2 )); then running_remove scheduler; fi
      fi
      if [[ ${MOCK_SCENARIO:-} == post-start-inventory-loss && "$*" == *' api sub frontend postgres redis memberships scheduler geo notifications' && ! -e "$MOCK_INVENTORY_LOSS" ]]; then
        all_running=1
        for candidate in api sub frontend postgres redis memberships scheduler geo notifications; do
          running_has "$candidate" || all_running=0
        done
        if (( all_running )); then
          running_remove scheduler
          : >"$MOCK_INVENTORY_LOSS"
          log 'exit-after-successful-starts scheduler'
        fi
      fi
      for candidate in api sub frontend postgres redis memberships scheduler geo notifications; do
        [[ " $* " == *" $candidate "* ]] || continue
        if running_has "$candidate"; then
          while IFS='|' read -r running_service running_id; do
            [[ $running_service == "$candidate" ]] && printf '%s\n' "$running_id"
          done <"$MOCK_RUNNING_IDS"
        fi
      done
    fi
    exit 0
    ;;
  exec)
    command_line="$*"
    if [[ $command_line == *'SHOW data_directory'* ]]; then
      echo /var/lib/postgresql/data
      exit 0
    fi
    if [[ $command_line == *'sub wget'* ]]; then
      case $MOCK_SCENARIO in
        fetch-*)
          pending=0; writing=0; uncertain=0; failed=false
          case $MOCK_SCENARIO in
            fetch-drain)
              n=$(grep -c 'sub wget' "$MOCK_ACTIONS")
              if [[ $n == 1 ]]; then writing=1; elif [[ $n == 2 ]]; then pending=1; fi ;;
            fetch-uncertain) uncertain=1 ;;
            fetch-failed) failed=true ;;
            fetch-invalid) writing=true ;;
            fetch-partial) printf '{"journalPending":0,"journalDropped":0,"fetchPending":0}\n'; exit 0 ;;
          esac
          printf '{"journalPending":0,"journalDropped":0,"fetchWrites":9,"fetchWriteErrors":0,"fetchRefused":0,"fetchPending":%s,"fetchWriting":%s,"fetchUncertain":%s,"fetchJournalFailed":%s}\n' "$pending" "$writing" "$uncertain" "$failed" ;;
        *) printf '{"journalPending":0,"journalDropped":0}\n' ;;
      esac
    elif [[ $command_line == *pg_dump* ]]; then
      if [[ ${MOCK_SCENARIO:-} == signal-during-backup ]]; then
        printf 'partial-pg-dump\n'
        kill -TERM "$PPID"
        sleep 1
        exit 143
      fi
      if [[ ${MOCK_SCENARIO:-} == backup-fail || ${MOCK_SCENARIO:-} == replacement-after-stop || ${MOCK_SCENARIO:-} == post-start-inventory-loss || ${MOCK_SCENARIO:-} == partial-recovery || ${MOCK_SCENARIO:-} == partial-recovery-stop-fail || ${MOCK_SCENARIO:-} == inspect-after-start-fail || ${MOCK_SCENARIO:-} == term-during-stop || ${MOCK_SCENARIO:-} == term-during-stop-restore-fail || ${MOCK_SCENARIO:-} == term-during-stop-mixed || ${MOCK_SCENARIO:-} == term-during-stop-mixed-db-delay ]]; then printf 'partial-pg-dump\n'; exit 31; fi
      printf 'verified-pg-dump\n'
    elif [[ $command_line == *updated_at* ]]; then
      role=all; threshold=existing
      if [[ $command_line == *"'inbound_sync','memberships','memberships_entry_roster'"* ]]; then role=memberships
      elif [[ $command_line == *"'geo_sets'"* ]]; then role=geo
      elif [[ $command_line == *"'notifications'"* ]]; then role=notifications
      elif [[ $command_line == *"'scheduler','scheduler_node_health','scheduler_node_metrics'"* ]]; then role=scheduler
      fi
      [[ $command_line == *to_timestamp* ]] && threshold=restarted
      printf '%s|%s\n' "$role" "$threshold" >>"$MOCK_RIVER_QUERIES"
      if [[ ${MOCK_SCENARIO:-} == recovery-stale-river ]]; then printf 'f\n'; else printf 't\n'; fi
    elif [[ $command_line == *'SELECT 1'* ]]; then
      n=0; [[ -f "$MOCK_DB_READY_COUNT" ]] && n=$(<"$MOCK_DB_READY_COUNT"); n=$((n + 1)); printf '%s\n' "$n" >"$MOCK_DB_READY_COUNT"
      if [[ ${MOCK_SCENARIO:-} == term-during-stop-mixed-db-delay && $n -lt 2 ]]; then printf '0\n'; else printf '1\n'; fi
    elif [[ $command_line == *statement_timestamp* ]]; then printf '1000\n'
    elif [[ $command_line == *'count(*)'* ]]; then printf 't\n'
    elif [[ $command_line == *redis-cli* ]]; then printf 'verified-redis-rdb\n'; fi
    ;;
  stop)
    : >"$MOCK_FIRST_STOP_DONE"
    for service in frontend sub scheduler geo memberships notifications api; do
      [[ " $* " == *" $service "* ]] || continue
      running_remove "$service"
      if [[ ( ${MOCK_SCENARIO:-} == term-during-stop || ${MOCK_SCENARIO:-} == term-during-stop-restore-fail || ${MOCK_SCENARIO:-} == term-during-stop-mixed || ${MOCK_SCENARIO:-} == term-during-stop-mixed-db-delay || ${MOCK_SCENARIO:-} == recovery-migrate-active-before-start || ${MOCK_SCENARIO:-} == recovery-migrate-inventory-error-before-start || ${MOCK_SCENARIO:-} == recovery-migrate-active-after-start || ${MOCK_SCENARIO:-} == recovery-migrate-inventory-error-after-start || ${MOCK_SCENARIO:-} == recovery-migrate-active-after-worker || ${MOCK_SCENARIO:-} == recovery-migrate-inventory-error-after-worker ) && $service == frontend ]]; then
        if [[ ${MOCK_SCENARIO:-} == term-during-stop-mixed || ${MOCK_SCENARIO:-} == term-during-stop-mixed-db-delay || ${MOCK_SCENARIO:-} == recovery-migrate-active-after-worker || ${MOCK_SCENARIO:-} == recovery-migrate-inventory-error-after-worker ]]; then running_remove memberships; fi
        kill -TERM "$PPID"
        sleep 1
        exit 143
      fi
    done
    if [[ ${MOCK_SCENARIO:-} == replacement-after-stop ]]; then
      : >"$MOCK_REPLACED"
    fi
    ;;
  down)
    [[ ${MOCK_SCENARIO:-} == dc-down-fail ]] && exit 44
    : >"$MOCK_RUNNING_IDS"
    printf '%s\n' down >"$MOCK_STATE"
    ;;
  up)
    for service in api sub frontend postgres redis memberships scheduler geo notifications; do running_add "$service" new; done
    printf '%s\n' new >"$MOCK_STATE"
    ;;
  *) exit 2 ;;
esac
MOCK_DOCKER
chmod 700 "$mock_bin/docker"

source_sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
target_sha=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
project=iceslab-go-scenario

setup_case() {
  case_root="$tmp/$1"; base="$case_root/go"; mkdir -p "$base/src" "$case_root/no-legacy"
  printf '%s\n' "$source_sha" >"$base/installed"
  {
    printf '%s\n' GO_HTTP_PORT=3181 GO_PANEL_IMAGE=iceslab-go-panel:old GO_WEB_IMAGE=iceslab-go-web:old GO_NODE_IMAGE=kept
    if [[ "$1" == health-fail ]]; then printf '%s\n' GO_SUB_IMAGE=iceslab-sub:old; fi
  } >"$base/go.env"
  cp "$base/go.env" "$case_root/old.env"
  : >"$case_root/actions"; : >"$case_root/git.log"; : >"$case_root/health.count"; : >"$case_root/river-queries"; printf '%s\n' old >"$case_root/state"
  : >"$case_root/ghcr-digests"
  {
    printf '%s\n' 'api|1111111111111111' 'sub|1111111111111112' 'frontend|1111111111111113'
    printf '%s\n' 'postgres|1111111111111114' 'redis|1111111111111115' 'memberships|1111111111111116'
    printf '%s\n' 'scheduler|1111111111111117' 'geo|1111111111111118' 'notifications|1111111111111119'
  } >"$case_root/running"
  export GO_PROJECT=$project GO_INSTALL_ROOT=$base ICESLAB_DIR="$case_root/no-legacy" ICESLAB_CUTOVER_LOCK="$case_root/cutover.lock" ICESLAB_RECOVERY_READY_TIMEOUT=2
  export MOCK_ACTIONS="$case_root/actions" MOCK_GIT_LOG="$case_root/git.log" MOCK_HEALTH_COUNT="$case_root/health.count" MOCK_RIVER_QUERIES="$case_root/river-queries" MOCK_DB_READY_COUNT="$case_root/db-ready.count" MOCK_INVENTORY_CHECK_COUNT="$case_root/inventory-check.count" MOCK_RECOVERY_MIGRATE_CHECK_COUNT="$case_root/recovery-migrate-check.count" MOCK_FIRST_STOP_DONE="$case_root/first-stop-done" MOCK_STATE="$case_root/state" MOCK_REPLACED="$case_root/replaced" MOCK_INVENTORY_LOSS="$case_root/inventory-loss" MOCK_START_SIDE_EFFECT="$case_root/start-side-effect" MOCK_RUNNING_IDS="$case_root/running" MOCK_GO_PROJECT=$project
  unset GO_LEGACY_CUTOVER_GUARD MOCK_LEGACY_ROOT MOCK_LEGACY_CHECK_COUNT MOCK_LEGACY_SHA_COUNT MOCK_LATE_LEGACY_SHA
  unset MOCK_QUEUE_EARLY_STATUS MOCK_QUEUE_LATE_STATUS
  export MOCK_GO_BASE="$base" MOCK_SOURCE_SHA=$source_sha MOCK_TARGET_SHA=$target_sha MOCK_SCENARIO=$1 PATH="$mock_bin:$PATH"
  export MOCK_GHCR_DIGESTS="$case_root/ghcr-digests" MOCK_INSTALLED_GHCR=0
  export MOCK_GO_REPO_ROOT="$SCRIPT_DIR/../.." MOCK_GO_IMAGES_SOURCE="$SCRIPT_DIR/go-images.sh" MOCK_GO_COMPOSE_SOURCE="$SCRIPT_DIR/../../docker-compose.go.yml" MOCK_GO_GHCR_SOURCE="$SCRIPT_DIR/../../docker-compose.go-ghcr.yml" MOCK_GO_DOCKERFILE_SOURCE="$SCRIPT_DIR/../../apps/panel/Dockerfile" MOCK_LS_TREE=''
  write_mock_state
}
write_mock_state() {
  {
    for name in MOCK_ACTIONS MOCK_GIT_LOG MOCK_HEALTH_COUNT MOCK_RIVER_QUERIES MOCK_DB_READY_COUNT MOCK_INVENTORY_CHECK_COUNT MOCK_RECOVERY_MIGRATE_CHECK_COUNT MOCK_FIRST_STOP_DONE MOCK_STATE MOCK_REPLACED MOCK_INVENTORY_LOSS MOCK_START_SIDE_EFFECT MOCK_RUNNING_IDS MOCK_GO_PROJECT MOCK_GO_BASE MOCK_SOURCE_SHA MOCK_TARGET_SHA MOCK_SCENARIO MOCK_GHCR_DIGESTS MOCK_INSTALLED_GHCR MOCK_GO_REPO_ROOT MOCK_GO_IMAGES_SOURCE MOCK_GO_COMPOSE_SOURCE MOCK_GO_GHCR_SOURCE MOCK_GO_DOCKERFILE_SOURCE MOCK_LS_TREE; do
      printf '%s=%q\n' "$name" "${!name:-}"
    done
  } >"$mock_bin/ghcr-state"
  chmod 600 "$mock_bin/ghcr-state"
}
run_deploy() {
  set +e
  bash "$DEPLOY" >"$case_root/output" 2>&1
  case_status=$?
  set -e
}
recovery_dir() { find "$base/rollback" -mindepth 1 -maxdepth 1 -type d -print -quit 2>/dev/null || true; }
has_action() { local wanted=$1 line; while IFS= read -r line; do [[ "$line" == "$wanted"* ]] && return 0; done <"$MOCK_ACTIONS"; return 1; }
has_action_text() { local wanted=$1 text=$2 line; while IFS= read -r line; do [[ "$line" == "$wanted"* && "$line" == *"$text"* ]] && return 0; done <"$MOCK_ACTIONS"; return 1; }
assert_no_action() { if has_action "$1"; then printf 'FAIL unexpected action: %s\n' "$1" >&2; return 1; fi; }
assert_no_action_text() { if has_action_text "$1" "$2"; then printf 'FAIL unexpected action text: %s %s\n' "$1" "$2" >&2; return 1; fi; }
action_count() { local wanted=$1 line count=0; while IFS= read -r line; do [[ "$line" == "$wanted"* ]] && count=$((count + 1)); done <"$MOCK_ACTIONS"; printf '%s\n' "$count"; }
action_line() { local wanted=$1 text=$2 line count=0; while IFS= read -r line; do count=$((count + 1)); if [[ "$line" == "$wanted"* ]] && [[ "$line" == *"$text"* ]]; then printf '%s\n' "$count"; return 0; fi; done <"$MOCK_ACTIONS"; return 1; }
has_river_query() { if grep -q -- "^$1|$2$" "$MOCK_RIVER_QUERIES"; then return 0; fi; printf 'FAIL missing River mock query: %s|%s\n' "$1" "$2" >&2; cat "$MOCK_RIVER_QUERIES" >&2; return 1; }
has_field() { local file=$1 wanted=$2 line; while IFS= read -r line; do [[ "$line" == "$wanted" ]] && return 0; done <"$file"; return 1; }
assert_old_helper_blocked() {
  local value=$(<"$base/installed")
  [[ -n "$value" && "$value" != "$source_sha" ]]
}
assert_pending_stamp() {
  local value=$(<"$base/installed")
  [[ -n "$value" && "$value" != "$source_sha" && "$value" != "$target_sha" && ! "$value" =~ ^[0-9a-f]{40}$ ]]
}
assert_old_helper_allowed() { [[ $(<"$base/installed") == "$source_sha" ]]; }
assert_status() {
  if [[ $case_status != "$1" ]]; then
    printf 'FAIL %s: expected %s got %s\n' "$2" "$1" "$case_status" >&2
    cat "$case_root/output" >&2
    printf '%s\n' '--- mock actions ---' >&2
    cat "$MOCK_ACTIONS" >&2
    printf '%s\n' '--- mock git ---' >&2
    cat "$MOCK_GIT_LOG" >&2
    return 1
  fi
}

for candidate in alias separate backend-residue frontend-residue; do
  setup_case "ambiguous-go-src-$candidate"
  mkdir -p "$base/src/apps/panel"
  touch "$base/src/docker-compose.go.yml" "$base/src/apps/panel/Dockerfile" "$base/src/.env.production"
  case $candidate in
    alias) export ICESLAB_DIR="$base/src" ;;
    backend-residue) mkdir -p "$base/src/apps/panel-backend/node_modules" ;;
    frontend-residue) mkdir -p "$base/src/apps/panel-frontend/dist" ;;
  esac
  cp "$MOCK_RUNNING_IDS" "$case_root/old-running"
  run_deploy; assert_status 1 "ambiguous-go-src-$candidate"
  grep -Fq 'ambiguous legacy inventory' "$case_root/output"
  [[ $(<"$base/installed") == "$source_sha" && ! -e "$base/rollback" ]]
  cmp "$case_root/old.env" "$base/go.env"
  cmp "$case_root/old-running" "$MOCK_RUNNING_IDS"
  [[ ! -s "$MOCK_ACTIONS" && ! -s "$MOCK_GIT_LOG" ]]
done
printf 'PASS deploy rejects ambiguous legacy inventory at its own src\n'

setup_case success
mkdir -p "$base/src/apps/panel" "$base/src/apps/panel-backend/node_modules" "$base/src/apps/panel-frontend/dist"
touch "$base/src/docker-compose.go.yml" "$base/src/apps/panel/Dockerfile"
export ICESLAB_DIR="$base/src"
run_deploy; assert_status 0 success
assert_no_action 'queue-preflight|'
saved=$(recovery_dir); [[ -n "$saved" && -d "$saved/src" && -s "$saved/postgres.dump" && -s "$saved/redis.rdb" ]]
cmp "$case_root/old.env" "$saved/go.env"
sub_image=$(sed -n 's/^GO_SUB_IMAGE=//p' "$base/go.env")
[[ "$sub_image" == "iceslab-sub:${target_sha:0:12}-"* ]]
tag=${sub_image#iceslab-sub:}
grep -Fxq "GO_PANEL_IMAGE=iceslab-backend:$tag" "$base/go.env"
grep -Fxq "GO_WEB_IMAGE=iceslab-frontend:$tag" "$base/go.env"
grep -Fxq 'GO_NODE_IMAGE=kept' "$base/go.env"
[[ $(grep -c '^GO_SUB_IMAGE=' "$base/go.env") == 1 ]]
[[ $(action_line 'compose|build|' ' sub') -lt $(action_line 'compose|stop|' '') ]]
[[ $(<"$base/installed") == "$target_sha" ]]; has_action 'compose|build|'; has_action 'compose|down|'; has_action 'compose|up|'
assert_no_action 'compose|start|'; assert_old_helper_blocked

setup_case term-after-pending; run_deploy; assert_status 143 term-after-pending
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/pre-migration-failure" && $(<"$base/installed") == "$source_sha" ]]
has_field "$saved/pre-migration-failure" 'phase=before-first-stop'
assert_no_action 'compose|stop|'; assert_no_action 'docker|start|'; assert_no_action 'compose|up|'

setup_case recovery-unhealthy; run_deploy; assert_status 143 recovery-unhealthy
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/rollback-required" ]]
has_field "$saved/rollback-required" 'reason=readiness-failed'; has_field "$saved/rollback-required" 'inventory=complete'
assert_pending_stamp; assert_no_action 'compose|stop|'; assert_no_action 'docker|start|'; assert_no_action 'compose|up|'

setup_case recovery-no-health-frontend-workers; run_deploy; assert_status 143 recovery-no-health-frontend-workers
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/pre-migration-failure" && ! -e "$saved/rollback-required" ]]
assert_old_helper_allowed; assert_no_action 'compose|stop|'; assert_no_action 'docker|start|'; assert_no_action 'compose|up|'

setup_case recovery-api-no-health; run_deploy; assert_status 143 recovery-api-no-health
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/rollback-required" ]]
has_field "$saved/rollback-required" 'reason=readiness-failed'; assert_pending_stamp
assert_no_action 'compose|stop|'; assert_no_action 'docker|start|'; assert_no_action 'compose|up|'

setup_case recovery-stale-river; run_deploy; assert_status 143 recovery-stale-river
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/rollback-required" ]]
has_field "$saved/rollback-required" 'reason=readiness-failed'; assert_pending_stamp
assert_no_action 'compose|stop|'; assert_no_action 'docker|start|'; assert_no_action 'compose|up|'

setup_case recovery-frontend-503; run_deploy; assert_status 143 recovery-frontend-503
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/rollback-required" ]]
has_field "$saved/rollback-required" 'reason=readiness-failed'; assert_pending_stamp
assert_no_action 'compose|stop|'; assert_no_action 'docker|start|'; assert_no_action 'compose|up|'

setup_case term-after-final-sha; run_deploy; assert_status 143 term-after-final-sha
saved=$(recovery_dir); [[ -n "$saved" && -d "$saved/src" && ! -e "$saved/failed" && ! -e "$saved/rollback-required" ]]
[[ $(<"$base/installed") == "$target_sha" && -d "$base/src" && $(action_count 'compose|down|') == 1 ]]

setup_case term-during-stop; run_deploy; assert_status 143 term-during-stop
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/pre-migration-failure" ]]
[[ $(<"$base/installed") == "$source_sha" ]]
has_action_text 'docker|start|' '1111111111111113'; assert_no_action_text 'docker|start|' '1111111111111114'; assert_no_action_text 'docker|start|' '1111111111111115'
assert_no_action 'compose|start|'; assert_no_action 'compose|up|'

setup_case recovery-migrate-active-before-start; run_deploy; assert_status 143 recovery-migrate-active-before-start
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/pre-migration-failure" && -f "$saved/rollback-required" ]]
has_field "$saved/rollback-required" 'reason=go-migrate-active'; has_field "$saved/rollback-required" 'compensation=not-attempted'; assert_pending_stamp
assert_no_action 'docker|start|'; assert_no_action 'compose|up|'
printf 'PASS recovery-migrate-active-before-start\n'

setup_case recovery-migrate-inventory-error-before-start; run_deploy; assert_status 143 recovery-migrate-inventory-error-before-start
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/pre-migration-failure" && -f "$saved/rollback-required" ]]
has_field "$saved/rollback-required" 'reason=go-migrate-inventory-error'; has_field "$saved/rollback-required" 'compensation=not-attempted'; assert_pending_stamp
assert_no_action 'docker|start|'; assert_no_action 'compose|up|'
printf 'PASS recovery-migrate-inventory-error-before-start\n'

setup_case recovery-migrate-active-after-start; run_deploy; assert_status 143 recovery-migrate-active-after-start
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/pre-migration-failure" && -f "$saved/rollback-required" ]]
has_field "$saved/rollback-required" 'reason=go-migrate-active'; assert_pending_stamp
has_action_text 'docker|start|' '1111111111111113'; has_action_text 'docker|stop|' '1111111111111113'
assert_no_action_text 'docker|start|' '1111111111111114'; assert_no_action_text 'docker|start|' '1111111111111115'
assert_no_action_text 'docker|stop|' '1111111111111114'; assert_no_action_text 'docker|stop|' '1111111111111115'; assert_no_action 'compose|up|'
printf 'PASS recovery-migrate-active-after-start\n'

setup_case recovery-migrate-inventory-error-after-start; run_deploy; assert_status 143 recovery-migrate-inventory-error-after-start
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/pre-migration-failure" && -f "$saved/rollback-required" ]]
has_field "$saved/rollback-required" 'reason=go-migrate-inventory-error'; assert_pending_stamp
has_action_text 'docker|start|' '1111111111111113'; has_action_text 'docker|stop|' '1111111111111113'
assert_no_action_text 'docker|start|' '1111111111111114'; assert_no_action_text 'docker|start|' '1111111111111115'
assert_no_action_text 'docker|stop|' '1111111111111114'; assert_no_action_text 'docker|stop|' '1111111111111115'; assert_no_action 'compose|up|'
printf 'PASS recovery-migrate-inventory-error-after-start\n'

setup_case recovery-migrate-active-after-worker; run_deploy; assert_status 143 recovery-migrate-active-after-worker
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/pre-migration-failure" && -f "$saved/rollback-required" ]]
has_field "$saved/rollback-required" 'reason=go-migrate-active'; has_field "$saved/rollback-required" 'compensation=verified-preexisting-only'; assert_pending_stamp
has_action_text 'docker|start|' '1111111111111113'; has_action_text 'docker|start|' '1111111111111116'
has_action_text 'docker|stop|' '1111111111111113'; has_action_text 'docker|stop|' '1111111111111116'
assert_no_action_text 'docker|start|' '1111111111111114'; assert_no_action_text 'docker|start|' '1111111111111115'
assert_no_action_text 'docker|stop|' '1111111111111114'; assert_no_action_text 'docker|stop|' '1111111111111115'; assert_no_action 'compose|up|'
before_retry=$(action_count ''); run_deploy; assert_status 1 recovery-migrate-active-after-worker-retry
[[ $(action_count '') == "$before_retry" ]]
[[ "$(<"$case_root/output")" == *'unfinished Go recovery'* ]]
printf 'PASS recovery-migrate-active-after-worker\n'

setup_case recovery-migrate-inventory-error-after-worker; run_deploy; assert_status 143 recovery-migrate-inventory-error-after-worker
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/pre-migration-failure" && -f "$saved/rollback-required" ]]
has_field "$saved/rollback-required" 'reason=go-migrate-inventory-error'; has_field "$saved/rollback-required" 'compensation=verified-preexisting-only'; assert_pending_stamp
has_action_text 'docker|start|' '1111111111111113'; has_action_text 'docker|start|' '1111111111111116'
has_action_text 'docker|stop|' '1111111111111113'; has_action_text 'docker|stop|' '1111111111111116'
assert_no_action_text 'docker|start|' '1111111111111114'; assert_no_action_text 'docker|start|' '1111111111111115'
assert_no_action_text 'docker|stop|' '1111111111111114'; assert_no_action_text 'docker|stop|' '1111111111111115'; assert_no_action 'compose|up|'
before_retry=$(action_count ''); run_deploy; assert_status 1 recovery-migrate-inventory-error-after-worker-retry
[[ $(action_count '') == "$before_retry" ]]
[[ "$(<"$case_root/output")" == *'unfinished Go recovery'* ]]
printf 'PASS recovery-migrate-inventory-error-after-worker\n'

setup_case term-during-stop-mixed; run_deploy; assert_status 143 term-during-stop-mixed
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/pre-migration-failure" ]]
[[ $(<"$base/installed") == "$source_sha" ]]
has_action_text 'docker|start|' '1111111111111113'; has_action_text 'docker|start|' '1111111111111116'
frontend_start_line=$(action_line 'docker|start|' '1111111111111113')
memberships_start_line=$(action_line 'docker|start|' '1111111111111116')
marker_line=$(action_line '' 'statement_timestamp')
[[ -n "$frontend_start_line" && -n "$memberships_start_line" && -n "$marker_line" ]]
[[ $frontend_start_line -lt $memberships_start_line && $marker_line -lt $memberships_start_line ]]
has_river_query memberships restarted; has_river_query scheduler existing; has_river_query geo existing; has_river_query notifications existing
assert_no_action_text 'docker|start|' '1111111111111114'; assert_no_action_text 'docker|start|' '1111111111111115'
assert_no_action 'compose|start|'; assert_no_action 'compose|up|'

setup_case term-during-stop-mixed-db-delay; run_deploy; assert_status 143 term-during-stop-mixed-db-delay
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/pre-migration-failure" ]]
[[ $(<"$base/installed") == "$source_sha" ]]
has_action_text '' 'sh SELECT 1'; has_action_text 'docker|start|' '1111111111111116'

setup_case recovery-late-inventory; run_deploy; assert_status 143 recovery-late-inventory
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/rollback-required" ]]
has_field "$saved/rollback-required" 'reason=late-inventory-failed'; has_field "$saved/rollback-required" 'inventory=incomplete'
assert_pending_stamp; assert_no_action 'compose|up|'; assert_no_action 'compose|start|'

setup_case term-during-stop-restore-fail; run_deploy; assert_status 143 term-during-stop-restore-fail
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/rollback-required" ]]
has_field "$saved/rollback-required" 'reason=installed-restore-failed'; has_field "$saved/rollback-required" 'inventory=complete'; has_field "$saved/rollback-required" 'compensation=stamp-restore-failed'
assert_pending_stamp; assert_no_action 'compose|start|'; assert_no_action 'compose|up|'

setup_case clone-fail; run_deploy; assert_status 37 clone-fail
[[ $(<"$base/installed") == "$source_sha" ]]
assert_no_action 'compose|stop|'; assert_no_action 'docker|start|'; assert_no_action 'compose|up|'
export MOCK_SCENARIO=retry-after-clone-fail
run_deploy; assert_status 0 retry-after-clone-fail
[[ $(<"$base/installed") == "$target_sha" ]]; has_action 'compose|down|'; has_action 'compose|up|'

setup_case build-fail; run_deploy; assert_status 38 build-fail
[[ $(<"$base/installed") == "$source_sha" ]]
assert_no_action 'compose|stop|'; assert_no_action 'docker|start|'; assert_no_action 'compose|up|'
export MOCK_SCENARIO=retry-after-build-fail
run_deploy; assert_status 0 retry-after-build-fail
[[ $(<"$base/installed") == "$target_sha" ]]; has_action 'compose|down|'; has_action 'compose|up|'

setup_case publish-fail; run_deploy; assert_status 1 publish-fail
[[ $(<"$base/installed") == "$source_sha" ]]
assert_no_action 'compose|stop|'; assert_no_action 'docker|start|'; assert_no_action 'compose|up|'

setup_case sub-build-fail; run_deploy; assert_status 38 sub-build-fail
[[ $(<"$base/installed") == "$source_sha" ]]
cmp "$case_root/old.env" "$base/go.env"
assert_no_action 'compose|stop|'; assert_no_action 'compose|up|'

setup_case changed-ui; run_deploy; assert_status 1 changed-ui
grep -Fq 'candidate images changed before switching checkout' "$case_root/output"
cmp "$case_root/old.env" "$base/go.env"
assert_old_helper_allowed
has_action 'compose|stop|'; has_action 'docker|start|'
assert_no_action 'compose|down|'; assert_no_action 'compose|up|'
printf 'PASS I3 replaced image blocked and existing services restored\n'

for fault in fetch-uncertain fetch-failed fetch-invalid fetch-partial; do
  setup_case "$fault"; run_deploy; assert_status 1 "$fault"
  grep -Fq 'fetch journal' "$case_root/output"
  cmp "$case_root/old.env" "$base/go.env"
  assert_old_helper_allowed
  has_action_text 'compose|stop|' 'stop frontend'
  assert_no_action_text 'compose|stop|' 'stop sub'
  assert_no_action 'compose|down|'; assert_no_action 'compose|up|'
  has_action 'docker|start|'
done
setup_case fetch-drain; run_deploy; assert_status 0 fetch-drain
[[ $(grep -c 'sub wget' "$MOCK_ACTIONS") == 3 ]]
[[ $(grep -n 'sub wget' "$MOCK_ACTIONS" | tail -1 | cut -d: -f1) -lt $(action_line 'compose|stop|' 'stop sub') ]]
[[ $(<"$base/installed") == "$target_sha" ]]
printf 'PASS M2 writer and disk queue drain before upgrade, invalid history blocks switch\n'

setup_case worker-image-drift; run_deploy; assert_status 1 worker-image-drift
grep -Fq 'cannot resolve candidate images' "$case_root/output"
assert_old_helper_allowed
assert_no_action 'compose|build|'; assert_no_action 'compose|stop|'; assert_no_action 'compose|up|'

setup_case mixed-ui; run_deploy; assert_status 1 mixed-ui
grep -Fq 'candidate frontend image' "$case_root/output"
cmp "$case_root/old.env" "$base/go.env"
assert_old_helper_allowed
assert_no_action 'compose|stop|'; assert_no_action 'compose|down|'; assert_no_action 'compose|up|'
printf 'PASS I3 mismatched UI blocked before stopping existing services\n'

setup_case sub-image-drift; run_deploy; assert_status 1 sub-image-drift
grep -Fq 'cannot resolve candidate images' "$case_root/output"
cmp "$case_root/old.env" "$base/go.env"
assert_no_action 'compose|build|'; assert_no_action 'compose|stop|'; assert_no_action 'compose|up|'

setup_case final-publish-fail; run_deploy; assert_status 1 final-publish-fail
cmp "$case_root/old.env" "$base/go.env"
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/rollback-required" && -d "$saved/failed" && -d "$base/src" ]]
has_field "$saved/rollback-required" 'phase=publishing'; assert_pending_stamp; [[ $(action_count 'compose|down|') == 2 ]]

setup_case legacy-migrate-race
legacy_root="$case_root/legacy"; mkdir -p "$legacy_root/apps/panel-backend"
touch "$legacy_root/.env.production" "$legacy_root/docker-compose.prod.yml"
printf 'verified-cutover-backup\n' >"$case_root/cutover.backup"
cutover_backup_sha=$(sha256sum "$case_root/cutover.backup" | awk '{print $1}')
{
  printf '%s\n' direction=legacy-to-go project="$project" source-sha="$source_sha" target-sha="$target_sha"
  printf 'backup-path=%s\n' "$case_root/cutover.backup"
  printf 'backup-sha256=%s\n' "$cutover_backup_sha"
  printf '%s\n' schema-verified backup-verified writers-stopped go-writers-authorized
} >"$case_root/cutover.gate"
export ICESLAB_DIR="$legacy_root" GO_LEGACY_CUTOVER_GUARD="$case_root/cutover.gate"
export MOCK_LEGACY_ROOT="$legacy_root" MOCK_LEGACY_CHECK_COUNT="$case_root/legacy-check.count"
run_deploy; assert_status 1 legacy-migrate-race
saved=$(recovery_dir)
[[ -n "$saved" && -f "$saved/rollback-required" && -d "$base/src" ]]
assert_pending_stamp
[[ -f "$case_root/cutover.gate" && "$(<"$case_root/output")" == *'legacy writers or migrate became active before Go writer start'* ]]
assert_no_action 'compose|up|'

setup_case legacy-sha-race
legacy_root="$case_root/legacy"; mkdir -p "$legacy_root/apps/panel-backend"
touch "$legacy_root/.env.production" "$legacy_root/docker-compose.prod.yml"
printf 'verified-cutover-backup\n' >"$case_root/cutover.backup"
cutover_backup_sha=$(sha256sum "$case_root/cutover.backup" | awk '{print $1}')
{
  printf '%s\n' direction=legacy-to-go project="$project" source-sha="$source_sha" target-sha="$target_sha"
  printf 'backup-path=%s\n' "$case_root/cutover.backup"
  printf 'backup-sha256=%s\n' "$cutover_backup_sha"
  printf '%s\n' schema-verified backup-verified writers-stopped go-writers-authorized
} >"$case_root/cutover.gate"
export ICESLAB_DIR="$legacy_root" GO_LEGACY_CUTOVER_GUARD="$case_root/cutover.gate"
export MOCK_LEGACY_ROOT="$legacy_root" MOCK_LEGACY_SHA_COUNT="$case_root/legacy-sha.count"
export MOCK_LATE_LEGACY_SHA=cccccccccccccccccccccccccccccccccccccccc
run_deploy; assert_status 1 legacy-sha-race
saved=$(recovery_dir)
[[ -n "$saved" && -f "$saved/rollback-required" && -f "$case_root/cutover.gate" ]]
[[ "$(<"$case_root/output")" == *'legacy-to-Go gate changed before Go writer start'* ]]
assert_no_action 'compose|up|'

for scenario in unverified early-blocked early-unknown late-blocked late-unknown success; do
  name="legacy-queue-$scenario"
  setup_case "$name"
  legacy_root="$case_root/legacy"
  mkdir -p "$legacy_root/apps/panel-backend"
  touch "$legacy_root/.env.production" "$legacy_root/docker-compose.prod.yml"
  printf 'verified-cutover-backup\n' >"$case_root/cutover.backup"
  cutover_backup_sha=$(sha256sum "$case_root/cutover.backup" | awk '{print $1}')
  gate="$case_root/cutover.gate"
  {
    printf '%s\n' direction=legacy-to-go project="$project" source-sha="$source_sha" target-sha="$target_sha"
    printf 'backup-path=%s\n' "$case_root/cutover.backup"
    printf 'backup-sha256=%s\n' "$cutover_backup_sha"
    printf '%s\n' schema-verified backup-verified writers-stopped go-writers-authorized legacy-queue-effects-verified
  } >"$gate"
  export ICESLAB_DIR="$legacy_root" GO_LEGACY_CUTOVER_GUARD="$gate"
  export MOCK_QUEUE_EARLY_STATUS=0 MOCK_QUEUE_LATE_STATUS=0
  case $scenario in
    early-blocked) MOCK_QUEUE_EARLY_STATUS=1 ;;
    early-unknown) MOCK_QUEUE_EARLY_STATUS=2 ;;
    late-blocked) MOCK_QUEUE_LATE_STATUS=1 ;;
    late-unknown) MOCK_QUEUE_LATE_STATUS=2 ;;
  esac
  cp "$base/installed" "$case_root/old-stamp"
  cp "$MOCK_RUNNING_IDS" "$case_root/old-running"
  cp "$gate" "$case_root/old-gate"
  run_deploy
  case $scenario in
    unverified|early-*)
      assert_status 1 "$name"
      cmp "$case_root/old-stamp" "$base/installed"
      cmp "$case_root/old-running" "$MOCK_RUNNING_IDS"
      cmp "$case_root/old-gate" "$gate"
      [[ "$(<"$case_root/output")" == *'queue preflight failed before stopping Go services'* ]]
      saved=$(recovery_dir)
      [[ -n "$saved" && ! -e "$saved/rollback-required" && ! -e "$saved/pre-migration-failure" ]]
      assert_no_action 'compose|build|'
      assert_no_action 'compose|stop|'
      assert_no_action 'compose|down|'
      assert_no_action 'compose|up|'
      assert_no_action 'docker|start|'
      assert_no_action 'queue-preflight|late'
      if [[ $scenario == unverified ]]; then
        assert_no_action 'queue-preflight|'
      else
        [[ $(action_count 'queue-preflight|early') == 1 ]]
      fi
      ;;
    late-*)
      assert_status 1 "$name"
      assert_pending_stamp
      cmp "$case_root/old-gate" "$gate"
      saved=$(recovery_dir)
      has_field "$saved/rollback-required" 'phase=attempted'
      [[ "$(<"$case_root/output")" == *'gate could not be consumed'* ]]
      assert_no_action 'compose|up|'
      assert_no_action 'docker|start|'
      ;;
    success)
      assert_status 0 "$name"
      [[ ! -e "$gate" && "$(<"$base/installed")" == "$target_sha" ]]
      [[ $(action_line 'queue-preflight|late' '') -lt $(action_line 'compose|up|' '') ]]
      ;;
  esac
  if [[ $scenario == late-* || $scenario == success ]]; then
    [[ $(action_count 'queue-preflight|early') == 1 && $(action_count 'queue-preflight|late') == 1 ]]
    [[ $(action_line 'queue-preflight|early' '') -lt $(action_line 'compose|stop|' '') ]]
    [[ $(action_line 'compose|down|' '') -lt $(action_line 'queue-preflight|late' '') ]]
  fi
done
printf 'PASS deploy legacy queue preflight: verified checkout, early refusal, late refusal, success\n'

setup_case go-migrate-live; run_deploy; assert_status 1 go-migrate-live
[[ "$(<"$case_root/output")" == *'Go migrate is active; refusing update and backup'* && ! -e "$base/rollback" ]]
assert_no_action 'compose|stop|'; assert_no_action 'compose|exec|'; assert_no_action 'compose|up|'

setup_case backup-fail; run_deploy; assert_status 31 backup-fail
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/pre-migration-failure" && -f "$saved/postgres.dump.partial" ]]
has_field "$saved/pre-migration-failure" 'backup-status=not-verified'; [[ ! -e "$saved/rollback-required" && $(<"$base/installed") == "$source_sha" ]]
assert_old_helper_allowed
for old_id in 1111111111111111 1111111111111112 1111111111111113 1111111111111116 1111111111111117 1111111111111118 1111111111111119; do has_action_text 'docker|start|' "$old_id"; done
assert_no_action_text 'docker|start|' '1111111111111114'; assert_no_action_text 'docker|start|' '1111111111111115'
assert_no_action_text 'docker|start|' 'migrate'; assert_no_action 'compose|start|'; assert_no_action 'compose|up|'

setup_case signal-during-backup; run_deploy; assert_status 143 signal-during-backup
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/pre-migration-failure" && ! -e "$saved/rollback-required" ]]
has_field "$saved/pre-migration-failure" 'backup-status=not-verified'; assert_old_helper_allowed
assert_no_action 'compose|up|'; assert_no_action 'compose|start|'

setup_case replacement-after-stop; run_deploy; assert_status 31 replacement-after-stop
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/pre-migration-failure" && -f "$saved/rollback-required" ]]
has_field "$saved/rollback-required" 'reason=preflight-failed'; assert_no_action 'docker|start|'; assert_no_action 'docker|stop|'; assert_no_action 'compose|start|'; assert_no_action 'compose|up|'
assert_pending_stamp

setup_case post-start-inventory-loss; run_deploy; assert_status 31 post-start-inventory-loss
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/pre-migration-failure" && -f "$saved/rollback-required" ]]
has_field "$saved/rollback-required" 'reason=post-start-inventory-failed'; has_field "$saved/rollback-required" 'inventory=incomplete'; has_field "$saved/rollback-required" 'compensation=verified-preexisting-only'
assert_pending_stamp
for started_id in 1111111111111111 1111111111111112 1111111111111113 1111111111111116 1111111111111117 1111111111111118 1111111111111119; do has_action_text 'docker|start|' "$started_id"; done
for stopped_id in 1111111111111111 1111111111111112 1111111111111113 1111111111111116 1111111111111118 1111111111111119; do has_action_text 'docker|stop|' "$stopped_id"; done
assert_no_action_text 'docker|stop|' '1111111111111114'; assert_no_action_text 'docker|stop|' '1111111111111115'; assert_no_action_text 'docker|stop|' '1111111111111117'

setup_case inspect-after-start-fail; run_deploy; assert_status 31 inspect-after-start-fail
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/rollback-required" ]]
has_field "$saved/rollback-required" 'reason=start-failed'; has_field "$saved/rollback-required" 'compensation=inventory-incomplete'
assert_pending_stamp; has_action_text 'docker|start|' '1111111111111117'; assert_no_action_text 'docker|stop|' '1111111111111117'

setup_case partial-recovery; run_deploy; assert_status 31 partial-recovery
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/pre-migration-failure" && -f "$saved/rollback-required" ]]
has_field "$saved/rollback-required" 'reason=start-failed'; has_field "$saved/rollback-required" 'inventory=incomplete'; has_field "$saved/rollback-required" 'compensation=verified-preexisting-only'
assert_pending_stamp
for started_id in 1111111111111111 1111111111111112 1111111111111113 1111111111111116 1111111111111117; do has_action_text 'docker|start|' "$started_id"; has_action_text 'docker|stop|' "$started_id"; done
has_action_text 'docker|start|' '1111111111111117'; assert_no_action_text 'docker|start|' '1111111111111114'; assert_no_action_text 'docker|start|' '1111111111111115'
assert_no_action_text 'docker|stop|' '1111111111111114'; assert_no_action_text 'docker|stop|' '1111111111111115'; assert_no_action 'compose|start|'; assert_no_action 'compose|up|'

setup_case partial-recovery-stop-fail; run_deploy; assert_status 31 partial-recovery-stop-fail
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/rollback-required" ]]
has_field "$saved/rollback-required" 'reason=start-failed'; has_field "$saved/rollback-required" 'compensation=stop-failed'
[[ "$(<"$case_root/output")" == *'compensation could not stop every container started by this attempt'* ]]
assert_no_action_text 'docker|stop|' '1111111111111114'; assert_no_action_text 'docker|stop|' '1111111111111115'
assert_pending_stamp

setup_case health-fail; run_deploy; assert_status 1 health-fail
cmp "$case_root/old.env" "$base/go.env"
grep -Fxq 'GO_SUB_IMAGE=iceslab-sub:old' "$base/go.env"
saved=$(recovery_dir)
if [[ -z "$saved" || ! -f "$saved/rollback-required" || ! -d "$saved/failed" || ! -d "$base/src" ]]; then
  printf 'FAIL health-fail files under %s\n' "$base" >&2
  find "$base" -maxdepth 4 -print >&2
  cat "$case_root/output" >&2
  return 1 2>/dev/null || exit 1
fi
has_field "$saved/rollback-required" 'phase=attempted'; assert_pending_stamp; [[ $(action_count 'compose|down|') -ge 2 ]]

setup_case dc-down-fail; run_deploy; assert_status 44 dc-down-fail
saved=$(recovery_dir); [[ -n "$saved" && -f "$saved/rollback-required" && ! -e "$saved/src" ]]
has_field "$saved/rollback-required" 'phase=attempted'; assert_pending_stamp; [[ $(action_count 'compose|down|') -ge 1 ]]

setup_case recovery; mkdir -p "$base/rollback/pending"; touch "$base/rollback/pending/rollback-required"; run_deploy; assert_status 1 recovery
[[ ! -s "$MOCK_ACTIONS" && "$(<"$case_root/output")" == *'unfinished Go recovery'* ]]

setup_case ambiguous-inventory; run_deploy; assert_status 1 ambiguous-inventory
[[ "$(<"$case_root/output")" == *'ambiguous or missing running service inventory: api'* && ! -e "$base/rollback" ]]

setup_case missing-worker; run_deploy; assert_status 1 missing-worker
[[ "$(<"$case_root/output")" == *'ambiguous or missing running service inventory: scheduler'* && ! -e "$base/rollback" ]]
assert_no_action 'compose|stop|'; assert_no_action 'compose|start|'; assert_no_action 'docker|start|'

# GHCR is exercised through the real deploy-go.sh.  The mock git checkout
# carries the production go-images helper and both Compose files; no model-only
# shortcut is allowed to satisfy these cases.
prepare_checkout_files() {
  mkdir -p "$base/src/apps/panel" "$base/src/apps/panel-backend/node_modules" "$base/src/apps/panel-frontend/dist"
  touch "$base/src/docker-compose.go.yml" "$base/src/apps/panel/Dockerfile"
  export ICESLAB_DIR="$base/src"
}
prepare_saved_ghcr() {
  cat >"$base/go.env" <<EOF
GO_HTTP_PORT=3181
GO_IMAGE_SOURCE=ghcr
GO_IMAGE_SHA=$source_sha
GO_PANEL_IMAGE=ghcr.io/icecompany-tech/iceslab-backend@sha256:$(printf '%064d' 9)
GO_WEB_IMAGE=ghcr.io/icecompany-tech/iceslab-frontend@sha256:$(printf '%064d' 8)
GO_SUB_IMAGE=ghcr.io/icecompany-tech/iceslab-sub@sha256:$(printf '%064d' 7)
EOF
  export MOCK_INSTALLED_GHCR=1
  write_mock_state
}
assert_candidate_ghcr_env() {
  local env_file=$1
  grep -Fxq "GO_IMAGE_SHA=$target_sha" "$env_file"
  grep -Fxq 'GO_IMAGE_SOURCE=ghcr' "$env_file"
  grep -Eq '^GO_PANEL_IMAGE=ghcr.io/icecompany-tech/iceslab-backend@sha256:[0-9a-f]{64}$' "$env_file"
  grep -Eq '^GO_WEB_IMAGE=ghcr.io/icecompany-tech/iceslab-frontend@sha256:[0-9a-f]{64}$' "$env_file"
  grep -Eq '^GO_SUB_IMAGE=ghcr.io/icecompany-tech/iceslab-sub@sha256:[0-9a-f]{64}$' "$env_file"
  # An unrelated legacy setting is preserved, but the installer never pulls a node.
  if grep -q 'docker|pull|.*iceslab-node' "$MOCK_ACTIONS"; then return 1; fi
}

setup_case ghcr-explicit
prepare_checkout_files
export GO_IMAGE_SOURCE=ghcr MOCK_INSTALLED_GHCR=0
write_mock_state
run_deploy; assert_status 0 ghcr-explicit
assert_candidate_ghcr_env "$base/go.env"
[[ $(grep -c '^docker|pull|' "$MOCK_ACTIONS") == 3 ]]
assert_no_action 'compose|build|'
has_action_text 'compose|config|' 'docker-compose.go-ghcr.yml'
[[ $(action_line 'docker|pull|' '') -lt $(action_line 'compose|stop|' '') ]]

setup_case ghcr-saved
prepare_checkout_files
prepare_saved_ghcr
unset GO_IMAGE_SOURCE
run_deploy; assert_status 0 ghcr-saved
assert_candidate_ghcr_env "$base/go.env"
[[ $(grep -c '^docker|pull|' "$MOCK_ACTIONS") == 3 ]]
assert_no_action 'compose|build|'
has_action_text 'compose|config|' 'docker-compose.go-ghcr.yml'
[[ $(action_line 'docker|pull|' '') -lt $(action_line 'compose|stop|' '') ]]

setup_case ghcr-wrong-revision
prepare_checkout_files
prepare_saved_ghcr
run_deploy; assert_status 1 ghcr-wrong-revision
[[ $(grep -c '^docker|pull|' "$MOCK_ACTIONS") == 3 ]]
assert_no_action 'compose|stop|'; assert_no_action 'docker|stop|'; assert_no_action 'compose|build|'

setup_case ghcr-pull-fail
prepare_checkout_files
prepare_saved_ghcr
run_deploy; assert_status 1 ghcr-pull-fail
[[ $(grep -c '^docker|pull|' "$MOCK_ACTIONS") == 1 ]]
assert_no_action 'compose|stop|'; assert_no_action 'docker|stop|'; assert_no_action 'compose|build|'

setup_case ghcr-storage-drift
prepare_checkout_files
prepare_saved_ghcr
printf '%s\n' 'unexpected-storage-substitution' >"$base/storage.yml"
run_deploy; assert_status 1 ghcr-storage-drift
grep -Fq 'GHCR Compose changes the postgres data mount' "$case_root/output"
assert_no_action 'compose|stop|'; assert_no_action 'docker|stop|'; assert_no_action 'compose|build|'

setup_case ghcr-directory-drift
prepare_checkout_files
prepare_saved_ghcr
echo 'services: {postgres: {environment: {PGDATA: /var/lib/postgresql/data/next}}}' >"$base/storage.yml"
run_deploy; assert_status 1 ghcr-directory-drift
grep -Fq 'GHCR Compose changes the PostgreSQL data directory' "$case_root/output"
printf 'PASS I3 GHCR upgrade preserves panel images and storage\n'
assert_no_action 'compose|stop|'; assert_no_action 'docker|stop|'; assert_no_action 'compose|build|'

writer_root="$tmp/writers"; go_writer_root="$writer_root/go"; legacy_writer_root="$writer_root/legacy"
mkdir -p "$go_writer_root/src" "$legacy_writer_root/apps/panel-backend"
touch "$go_writer_root/go.env" "$go_writer_root/src/docker-compose.go.yml" "$legacy_writer_root/.env.production" "$legacy_writer_root/docker-compose.prod.yml"
MOCK_GO_BASE="$go_writer_root" MOCK_SCENARIO=writers-stopped go_writers_stopped "$go_writer_root" "$project"
if (MOCK_GO_BASE="$go_writer_root" MOCK_SCENARIO=go-live go_writers_stopped "$go_writer_root" "$project"); then exit 1; fi
MOCK_GO_BASE="$go_writer_root" MOCK_SCENARIO=writers-stopped legacy_writers_stopped "$legacy_writer_root"
if (MOCK_GO_BASE="$go_writer_root" MOCK_SCENARIO=legacy-live legacy_writers_stopped "$legacy_writer_root"); then exit 1; fi

printf 'PASS Go deploy scenarios: upgrade, TERM before stop/partial stop/after final SHA, SHA-restore and inspect uncertainty guards, pre-cutover clone/build/publish failures and retry, active migrate refusal, stale legacy SHA refusal, backup failure, replacement preflight, post-start inventory compensation, start-effect error compensation, health failure, dc down failure, recovery repeat, exact IDs, missing worker, both writer directions\n'
