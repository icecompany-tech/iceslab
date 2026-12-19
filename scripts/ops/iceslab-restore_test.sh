#!/usr/bin/env bash
# Load only the rebuild function. No Docker daemon or production volume is used.
set -euo pipefail
REDIS_CONTAINER=fixture
log_err() { :; }
sleep() { :; }
docker() {
    case "$*" in
        'inspect --format '*) echo fixture ;;
        'ps -a '*)
            [[ "$scenario" != daemon_error ]] || return 1
            if [[ "$scenario" == hung ]]; then echo iceslab-restore-redis; fi ;;
        'rm -f '*) return 0 ;;
        'run --rm '*) [[ "$scenario" != cleanup_error ]] ;;
        'run -d '*) [[ "$scenario" != start_error ]] ;;
        *'redis-cli ping') echo PONG ;;
        *'CONFIG SET appendonly yes')
            if [[ "$scenario" == rejected ]]; then echo ERR; else echo OK; fi ;;
        *'INFO persistence')
            if [[ "$scenario" == unavailable ]]; then return 1; fi
            printf 'aof_enabled:1\r\naof_rewrite_scheduled:0\r\naof_rewrite_in_progress:0\r\n'
            case "$scenario" in
                failed) echo 'aof_last_bgrewrite_status:err' ;;
                *) echo 'aof_last_bgrewrite_status:ok' ;;
            esac
            if [[ "$scenario" == write_error ]]; then echo 'aof_last_write_status:err'
            else echo 'aof_last_write_status:ok'; fi
            if [[ "$scenario" == never_started ]]; then echo 'aof_base_size:0'
            else echo 'aof_base_size:124'; fi ;;
        *'redis-cli SHUTDOWN') return 0 ;;
        *) return 1 ;;
    esac
}
source <(sed -n '/^rebuild_redis_aof() {$/,/^}$/p' "$(dirname "$0")/iceslab-restore.sh")
declare -F rebuild_redis_aof >/dev/null
for scenario in ok failed write_error never_started unavailable rejected cleanup_error start_error hung daemon_error; do
    if rebuild_redis_aof; then
        [[ "$scenario" == ok ]] || { echo "unexpected success: $scenario"; exit 1; }
    else
        [[ "$scenario" != ok ]] || { echo 'valid rewrite rejected'; exit 1; }
    fi
    echo "PASS $scenario"
done
