#!/usr/bin/env bash
# Exercise the backup script with synthetic files and a shell-only Docker double.
set -euo pipefail
script="$(cd "$(dirname "$0")" && pwd)/iceslab-backup.sh"
root="$(mktemp -d)"
trap 'rm -rf -- "$root"' EXIT
cd "$root"
touch docker-compose.prod.yml
printf 'POSTGRES_USER=fixture\nPOSTGRES_DB=fixture\n' > .env.production

sleep() { touch tick; }
docker() {
    case "$*" in
        ps*) printf 'iceslab-prod-postgres\niceslab-prod-redis\n' ;;
        exec*pg_dump*) echo fixture ;;
        exec*LASTSAVE)
            if [[ ! -e started || "$scenario" == stale ]]; then echo 100
            elif [[ "$scenario" == invalid ]]; then echo ERR
            elif [[ "$scenario" == delayed && ! -e waited ]]; then touch waited; echo 100
            else echo 101; fi ;;
        exec*TIME)
            if [[ "$scenario" == same_second && ! -e tick ]]; then printf '100\n500\n'
            else printf '101\n500\n'; fi ;;
        exec*BGSAVE)
            if [[ "$scenario" == refused ]]; then echo 'ERR Background save already in progress'; return; fi
            if [[ "$scenario" == same_second && ! -e tick ]]; then return 1; fi
            touch started
            echo 'Background saving started' ;;
        exec*'INFO persistence')
            if [[ "$scenario" == busy ]]; then echo 'rdb_bgsave_in_progress:1'
            else printf 'rdb_bgsave_in_progress:0\r\n'; fi
            if [[ "$scenario" == failed ]]; then echo 'rdb_last_bgsave_status:err'
            else echo 'rdb_last_bgsave_status:ok'; fi ;;
        cp*) touch copied; echo fixture > "$3" ;;
        *) return 1 ;;
    esac
}
export -f docker sleep
for scenario in immediate same_second delayed busy stale refused invalid failed; do
    export scenario
    echo "RUN $scenario"
    mkdir "$scenario"
    (
        cd "$scenario"
        if bash "$script" --compose-file "$root/docker-compose.prod.yml" --env-file "$root/.env.production" --out . >log 2>&1; then
            [[ "$scenario" == immediate || "$scenario" == same_second || "$scenario" == delayed ]]
            [[ -e copied ]]
            tar -xOzf ./iceslab-backup-*.tar.gz redis.rdb | grep -x fixture >/dev/null
        else
            if [[ "$scenario" == immediate ]]; then tail -5 log; fi
            [[ "$scenario" == busy || "$scenario" == stale || "$scenario" == refused || "$scenario" == invalid || "$scenario" == failed ]]
            [[ -e started || "$scenario" == refused ]]
            [[ ! -e copied ]]
        fi
    )
    echo "PASS $scenario"
done
