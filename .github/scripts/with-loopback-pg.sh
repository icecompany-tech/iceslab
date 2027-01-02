#!/usr/bin/env bash
# Run one stdin-fed PostgreSQL fixture in a disposable unprivileged netns.
set -euo pipefail
[[ $EUID != 0 && $# == 0 && -n ${GITHUB_WORKSPACE:-} ]]
with_userns="$GITHUB_WORKSPACE/.github/scripts/with-userns.sh"
[[ -f "$with_userns" && ! -L "$with_userns" ]]
export GOPROXY=off GOSUMDB=off
parent_net=$(readlink /proc/self/ns/net)
socket_dir=$(mktemp -d /tmp/iceslab-loopback-pg.XXXXXXXX)
export parent_net socket_dir
cleanup() {
    local rc=$?
    trap - EXIT
    if [[ -d "$socket_dir" && ! -L "$socket_dir" ]]; then
        rmdir -- "$socket_dir" || rc=1
    elif [[ -e "$socket_dir" || -L "$socket_dir" ]]; then
        rc=1
    fi
    exit "$rc"
}
trap cleanup EXIT

bash "$with_userns" unshare --map-current-user --keep-caps --net --fork --kill-child \
    /bin/bash -euc '
        [[ $(readlink /proc/self/ns/net) != "$parent_net" ]]
        [[ $(/usr/sbin/ip -o link show | wc -l) == 1 && -d /sys/class/net/lo ]]
        /usr/sbin/ip link set lo up
        ipv4_routes=$(/usr/sbin/ip -4 route show table all default)
        [[ -z $ipv4_routes ]]
        ipv6_routes=$(/usr/sbin/ip -6 route show table all default)
        [[ -z $ipv6_routes ]]
        PGPORT=15432 setpriv --no-new-privs --inh-caps=-all --ambient-caps=-all --bounding-set=-all \
            pg_virtualenv -t -v 16 -o listen_addresses=localhost \
            -o "unix_socket_directories=$socket_dir" bash -euo pipefail -s
    '
