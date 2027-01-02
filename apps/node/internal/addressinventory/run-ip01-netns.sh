#!/usr/bin/env bash
# Optional argument: an absolute path to a prebuilt Linux test binary.
# Without it, compile and run the test using only the local Go cache.
set -euo pipefail

if (( EUID == 0 || $# > 1 )); then
  printf '%s\n' 'Run as an unprivileged Linux user, optionally with a Linux test binary.' >&2
  exit 2
fi
for utility in bash ip readlink unshare; do
  command -v "$utility" >/dev/null
done
here="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
parent_user="$(readlink /proc/self/ns/user)"
parent_net="$(readlink /proc/self/ns/net)"
binary=""
if (( $# == 1 )); then
  binary="$(readlink -f -- "$1")"
  test -f "$binary" && test -x "$binary"
fi

exec unshare --user --map-root-user --net --fork --kill-child -- bash -c '
  set -euo pipefail
  export ICESLAB_IP01_PARENT_USER_NS="$1" ICESLAB_IP01_PARENT_NET_NS="$2"
  export ICESLAB_IP01_TEST_USER_NS="$(readlink /proc/self/ns/user)"
  export ICESLAB_IP01_TEST_NET_NS="$(readlink /proc/self/ns/net)"
  test "$ICESLAB_IP01_TEST_USER_NS" != "$ICESLAB_IP01_PARENT_USER_NS"
  test "$ICESLAB_IP01_TEST_NET_NS" != "$ICESLAB_IP01_PARENT_NET_NS"
  export ICESLAB_IP01_NAMESPACE_TEST=1
  export GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off
  if [[ -n "$4" ]]; then
    exec "$4" -test.v -test.run "^TestIP01LinuxNamespaces$" -test.timeout=45s
  fi
  cd -- "$3"
  exec go test -count=1 -v -run "^TestIP01LinuxNamespaces$" -timeout=45s .
' ip01 "$parent_user" "$parent_net" "$here" "$binary"
