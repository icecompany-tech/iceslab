#!/usr/bin/env bash
# Ubuntu's restricted user namespaces need an explicit AppArmor userns rule.
# Scope it to one root-owned copy of the system launcher on a hosted VM.
set -euo pipefail
[[ $EUID != 0 && $# -gt 0 ]] || exit 2
if /usr/bin/unshare -Urn true 2>/dev/null; then
  exec "$@"
fi
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
[[ $(cat /proc/sys/kernel/apparmor_restrict_unprivileged_userns) == 1 ]]
test -x /usr/sbin/apparmor_parser
dir=$(sudo -n /usr/bin/mktemp -d /usr/local/bin/iceslab-ci.XXXXXXXX)
[[ $dir =~ ^/usr/local/bin/iceslab-ci\.[a-zA-Z0-9]{8}$ ]]
profile() {
  printf 'abi <abi/4.0>,\nprofile %s/unshare flags=(unconfined) {\n  userns,\n}\n' "$dir"
}
loaded=0
cleanup() {
  local rc=$?
  trap - EXIT
  if (( loaded )); then
    profile | sudo -n /usr/sbin/apparmor_parser -R || rc=1
  fi
  sudo -n /usr/bin/rm -f -- "$dir/unshare" || rc=1
  sudo -n /usr/bin/rmdir -- "$dir" || rc=1
  exit "$rc"
}
trap cleanup EXIT
sudo -n /usr/bin/install -m 0755 /usr/bin/unshare "$dir/unshare"
sudo -n /usr/bin/chmod 0755 "$dir"
profile | sudo -n /usr/sbin/apparmor_parser -a
loaded=1
export PATH="$dir:$PATH"
[[ $(command -v unshare) == "$dir/unshare" ]]
unshare -Urn true
"$@"
