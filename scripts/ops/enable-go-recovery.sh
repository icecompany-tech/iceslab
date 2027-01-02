#!/usr/bin/env bash
# Enable one installed project on a local systemd-managed Docker host.
set -euo pipefail
ops=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
base=$(cd "$ops/../../.." && pwd -P)
[[ $EUID == 0 && $base =~ ^/opt/iceslab-go(-[a-z0-9]+)*$ && $ops == "$base/src/scripts/ops" ]]
[[ -f $base/installed && -f $ops/go-recover.py ]]
[[ -z ${DOCKER_HOST:-} && $(docker context show) == default ]]
systemctl is-active --quiet docker.service
unit=iceslab-recover@.service
dest=/etc/systemd/system/$unit
if [[ -e $dest || -L $dest ]]; then
    # Other projects can use the same template. Never overwrite local edits.
    [[ ! -L $dest ]] && cmp -s "$ops/$unit" "$dest" || {
        echo "Inspect existing $dest before enabling recovery." >&2
        exit 1
    }
else
    install -m 0644 "$ops/$unit" "$dest"
fi
systemctl daemon-reload
systemctl enable "iceslab-recover@${base##*/}.service"
