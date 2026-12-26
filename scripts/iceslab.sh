#!/usr/bin/env bash
# iceslab.sh: the single entry point for operating an Iceslab panel host.
#
#   bash scripts/iceslab.sh              # interactive menu: explains each action, runs your pick
#   bash scripts/iceslab.sh deploy       # run an action directly (flags pass through)
#   bash scripts/iceslab.sh deploy --cache
#   bash scripts/iceslab.sh help         # just print what each action does + when
#
# One menu instead of remembering ten script names. Each action routes to the
# matching, individually-tested script in scripts/; this file only explains and
# dispatches, so the deploy/backup logic stays in one place and stays stable.

set -euo pipefail
LIB_PREFIX="iceslab"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "$SCRIPT_DIR/ops/go-route.sh"

go_root="${GO_INSTALL_ROOT:-/opt/${GO_PROJECT:-iceslab-go}}"
legacy_root=$(go_route_inventory_root) || { printf 'iceslab: ICESLAB_DIR and ICESLAB_LEGACY_DIR disagree.\n' >&2; exit 3; }
install_base=$(cd "$SCRIPT_DIR/../.." && pwd -P)
if [[ "$install_base" =~ ^/opt/(iceslab-go(-[a-z0-9]+)*)$ ]]; then
    go_root="$install_base"
    export GO_PROJECT=${BASH_REMATCH[1]}
fi

primary_deploy() {
    local state
    state=$(go_route_state "$go_root" "$legacy_root") || return 3
    case "$state" in
        go)
            export GO_PROJECT=${go_root##*/}
            exec bash "$SCRIPT_DIR/ops/deploy-go.sh" "$@"
            ;;
        legacy)
            printf 'iceslab: legacy installation detected at %s; automatic Go cutover is blocked.\n' "$legacy_root" >&2
            printf 'Complete schema/backup/writer-stop acceptance first; use legacy-deploy only for an approved rollback.\n' >&2
            return 3
            ;;
        go-incomplete)
            printf 'iceslab: incomplete Go installation at %s; resume that installation before deploying.\n' "$go_root" >&2
            return 3
            ;;
        clean)
            printf 'iceslab: no completed Go installation found. Run scripts/install-go.sh for a clean install.\n' >&2
            return 2
            ;;
    esac
}

# A plain deploy is the Go path. Legacy deployment is available only as an
# explicitly named action, so a host cannot switch writers by accident.
if [[ ${1:-} == deploy ]]; then
    shift
    primary_deploy "$@"
fi

# Route a Go-only checkout to Go commands even outside its default install path.
checkout=$(cd "$SCRIPT_DIR/.." && pwd -P)
installed_checkout=0
if [[ $install_base =~ ^/opt/iceslab-go(-[a-z0-9]+)*$ && $SCRIPT_DIR == "$install_base/src/scripts" ]]; then
    installed_checkout=1
fi
if (( installed_checkout )) || go_only_checkout "$checkout"; then
    if (( installed_checkout )); then
        export GO_PROJECT=${install_base##*/}
    fi
    case ${1:-help} in
        deploy|deploy-go) shift; exec bash "$SCRIPT_DIR/ops/deploy-go.sh" "$@" ;;
        recover|enable-recovery)
            if (( ! installed_checkout )); then
                printf 'iceslab: run %s from the installed Go checkout.\n' "$1" >&2
                exit 2
            fi
            if [[ $1 == recover ]]; then exec python3 -I "$SCRIPT_DIR/ops/go-recover.py"; fi
            exec bash "$SCRIPT_DIR/ops/enable-go-recovery.sh"
            ;;
        help|-h|--help) echo 'Go panel: bash scripts/iceslab.sh {deploy [--cache|--no-cache]|recover|enable-recovery}'; exit 0 ;;
        legacy-deploy|legacy-deploy-backend|legacy-deploy-frontend|first-admin|logs|cleanup|backup|restore)
            printf 'iceslab: %s is a legacy operation. Use the separate v0.3.1 checkout pinned to 5db461a9bb486d67992abec21a69ee7e04ab7950.\n' "$1" >&2
            exit 2
            ;;
        *) printf 'iceslab: unknown Go operation: %s\n' "$1" >&2; exit 2 ;;
    esac
fi
if [[ ${1:-} == deploy-go ]]; then
    shift
    exec bash "$SCRIPT_DIR/ops/deploy-go.sh" "$@"
fi
# shellcheck source=ops/_lib.sh
source "$SCRIPT_DIR/ops/_lib.sh"

# Parallel arrays; index order = menu order. KEYS also accepted as direct args.
KEYS=(deploy deploy-go legacy-deploy legacy-deploy-backend legacy-deploy-frontend first-admin logs cleanup backup restore)
RUN=(deploy.sh deploy-go.sh deploy.sh deploy-backend.sh deploy-frontend.sh first-admin.sh logs.sh cleanup.sh iceslab-backup.sh iceslab-restore.sh)
WHAT=(
    "Go deploy: guarded update with backup, health and rollback."
    "Explicit Go deploy command for a completed Go installation."
    "Legacy deploy: rollback/maintenance only after the cutover gate."
    "Legacy backend only: explicit rollback/maintenance path."
    "Legacy frontend only: explicit rollback/maintenance path."
    "Create the first admin with a generated password; refuses if one exists."
    "Tail service logs (backend/frontend/postgres/redis/caddy); -f follows."
    "Prune dangling Docker images + build cache left by past deploys."
    "Back up Postgres + Redis + .env.production into one tarball."
    "Restore a backup tarball. DESTRUCTIVE: overwrites the DB + redis."
)
WHEN=(
    "after a Go release is accepted and the rollback window is open."
    "when the Go installation path is explicit."
    "only during an approved legacy rollback; never with Go writers."
    "you changed only the backend, or added a Prisma migration."
    "you changed only the panel UI."
    "a compose install by hand: after up -d backend, before the frontend."
    "debugging a running service."
    "the panel-host disk fills up after several deploys."
    "before a risky op or restore, or on a schedule."
    "recovery, or moving the panel to a new host."
)

print_guide() {
    printf '%bIceslab ops%b - choose an action; it explains each one and runs it.\n' "$C_INFO" "$C_RST"
    printf '%bruns from the panel root; each action also takes -h for its own flags.%b\n' "$C_DIM" "$C_RST"
    local i
    for i in "${!KEYS[@]}"; do
        printf '  %b%2d)%b %b%-16s%b %s\n' \
            "$C_OK" "$((i + 1))" "$C_RST" "$C_INFO" "${KEYS[$i]}" "$C_RST" "${WHAT[$i]}"
        printf '      %bwhen:%b %s\n' "$C_DIM" "$C_RST" "${WHEN[$i]}"
    done
    printf '  %b q)%b quit\n' "$C_OK" "$C_RST"
    printf '\nfresh host? run scripts/install-go.sh (panel) or install-iceslab-node.sh (node) instead.\n' \
        "$C_DIM" "$C_RST"
}

run_action() {
    local key="$1"
    shift || true
    if [[ "$key" == legacy-deploy ]]; then
        export ICESLAB_LEGACY_DEPLOY=1
        exec bash "$SCRIPT_DIR/ops/deploy.sh" "$@"
    fi
    if [[ "$key" == legacy-deploy-backend ]]; then
        export ICESLAB_LEGACY_DEPLOY=1
        exec bash "$SCRIPT_DIR/ops/deploy-backend.sh" "$@"
    fi
    if [[ "$key" == legacy-deploy-frontend ]]; then
        export ICESLAB_LEGACY_DEPLOY=1
        exec bash "$SCRIPT_DIR/ops/deploy-frontend.sh" "$@"
    fi
    local i
    for i in "${!KEYS[@]}"; do
        if [[ "${KEYS[$i]}" == "$key" ]]; then
            log_info "running: ops/${RUN[$i]} $*"
            exec bash "$SCRIPT_DIR/ops/${RUN[$i]}" "$@"
        fi
    done
    log_err "unknown action: ${key}"
    log_err "valid actions: ${KEYS[*]}"
    exit 2
}

# ── Direct mode: iceslab.sh <action> [args...] ──
if [[ $# -gt 0 ]]; then
    case "$1" in
        -h | --help | help) print_guide; exit 0 ;;
        legacy-deploy)
            shift
            export ICESLAB_LEGACY_DEPLOY=1
            exec bash "$SCRIPT_DIR/ops/deploy.sh" "$@"
            ;;
        legacy-deploy-backend)
            shift
            export ICESLAB_LEGACY_DEPLOY=1
            exec bash "$SCRIPT_DIR/ops/deploy-backend.sh" "$@"
            ;;
        legacy-deploy-frontend)
            shift
            export ICESLAB_LEGACY_DEPLOY=1
            exec bash "$SCRIPT_DIR/ops/deploy-frontend.sh" "$@"
            ;;
        *) run_action "$@" ;;
    esac
fi

# ── Interactive menu (needs a terminal) ──
if [[ ! -t 0 ]]; then
    print_guide
    log_err "no terminal for the menu; pass an action directly, e.g. iceslab.sh deploy"
    exit 2
fi

# Loop the menu: show it, run the pick, come back. Accept a number OR an action
# name; q (or Ctrl-D) quits. A bad pick just re-prompts, and an action's failure
# or a Ctrl-C drops back to the menu instead of killing this launcher.
while true; do
    print_guide
    printf '\n'
    read -rp "$(printf '%b[iceslab]%b number or name (q to quit): ' "$C_INFO" "$C_RST")" choice \
        || { printf '\n'; break; }

    case "$choice" in
        q | Q | quit | exit) break ;;
        '') continue ;;
    esac

    # Resolve the choice to an action key: 1..N, or the action name itself.
    key=""
    if [[ "$choice" =~ ^[0-9]+$ ]] && (( choice >= 1 && choice <= ${#KEYS[@]} )); then
        key="${KEYS[$((choice - 1))]}"
    else
        for k in "${KEYS[@]}"; do
            if [[ "$k" == "$choice" ]]; then key="$k"; fi
        done
    fi
    if [[ -z "$key" ]]; then
        log_warn "unknown choice: ${choice} (pick 1-${#KEYS[@]}, an action name, or q)"
        continue
    fi

    # Run as a child (not exec) so control returns here. Ignore INT in the
    # launcher while it runs so Ctrl-C stops the action, not the menu; tolerate
    # a non-zero exit.
    for i in "${!KEYS[@]}"; do
        if [[ "${KEYS[$i]}" == "$key" ]]; then
            printf '\n'
            log_info "running: ops/${RUN[$i]}"
            case "$key" in
                legacy-deploy|legacy-deploy-backend|legacy-deploy-frontend)
                    export ICESLAB_LEGACY_DEPLOY=1
                    ;;
            esac
            trap ':' INT
            set +e
            bash "$SCRIPT_DIR/ops/${RUN[$i]}"
            rc=$?
            set -e
            trap - INT
            if (( rc == 0 )); then
                log_ok "${key} finished"
            else
                log_warn "${key} stopped (exit ${rc})"
            fi
            break
        fi
    done

    read -rp "$(printf '\n%b[iceslab]%b Enter for the menu, q to quit: ' "$C_INFO" "$C_RST")" cont \
        || { printf '\n'; break; }
    case "$cont" in
        q | Q | quit | exit) break ;;
    esac
done
log_info "bye"
