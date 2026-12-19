#!/usr/bin/env bash
# Install the three programs for Telegram WEB side by side with existing cores.
# Publishing a site, its TLS certificate and its proxy secret is a separate action.
set -euo pipefail
umask 022

root=/opt/iceslab/telegram-web
default_commit=acc252ece3a25c29e9b83f608499a5567a33ab2a
mtproxy_commit=f36d8af769ffaeac36978d38c2c0f6d1104c2137
caddy_version=2.11.4
caddy_sha512=8220d1f013b6f27510247b2360c9e0ca9f018feebd82515f07635318b34ff9777ccc8fd0b6e6f2486ce3a33fe389fbb7db12d05baa474f4587509fb4f5ebf1c9
go_bin=/usr/local/go/bin/go
[[ -x "$go_bin" ]] || go_bin=$(command -v go || true)

fail() { printf '[telegram-web] %s\n' "$*" >&2; exit 1; }

installed_version() {
  local dir="$root/current" commit vcs
  [[ -r "$dir/revision" && -x "$go_bin" && -x "$dir/mtproto-proxy" && -x "$dir/caddy" && -x "$dir/tproxy-server" ]] || return 1
  read -r commit <"$dir/revision" || return 1
  [[ "$commit" =~ ^[0-9a-f]{40}$ ]] || return 1
  (cd "$dir" && sha256sum --quiet --check SHA256SUMS) || return 1
  vcs=$("$go_bin" version -m "$dir/tproxy-server" | awk -F= '/build[[:space:]]+vcs.revision=/{print $2}') || return 1
  [[ "$vcs" == "$commit" ]] || return 1
  printf '%s\n' "$commit"
}
remove_kit() {
  [[ ! -L "$root" && ! -L "$root/releases" ]] || fail 'unexpected kit directory'
  [[ -d "$root" ]] || return 0
  local dir name entry proc binary current='' found=0
  local -a dirs=() files=()
  shopt -s nullglob dotglob
  if [[ -L "$root/current" ]]; then current=$(readlink -- "$root/current")
  elif [[ -e "$root/current" ]]; then fail 'current is not an installer symlink'; fi
  for dir in "$root/releases"/*; do
    name=${dir##*/}
    [[ "$name" =~ ^[0-9a-f]{40}-[[:alnum:]]{8}$ && -d "$dir" && ! -L "$dir" ]] || continue
    files=("$dir"/*)
    [[ ${#files[@]} == 5 ]] || fail 'release has additional or missing files; keeping it'
    for entry in revision SHA256SUMS caddy tproxy-server mtproto-proxy; do
      [[ -f "$dir/$entry" && ! -L "$dir/$entry" ]] || fail 'unexpected release contents'
    done
    [[ "$(<"$dir/revision")" == "${name%%-*}" ]] || fail 'invalid release receipt'
    (cd "$dir" && sha256sum caddy tproxy-server mtproto-proxy | cmp -s SHA256SUMS -) || fail 'installed files were modified; keeping them'
    if [[ "$dir" == "$current" ]]; then found=1; fi
    dirs+=("$dir")
  done
  [[ -z "$current" || $found == 1 ]] || fail 'current points to an unmanaged release'
  for proc in /proc/[0-9]*/exe; do
    for dir in "${dirs[@]}"; do
      for binary in caddy tproxy-server mtproto-proxy; do
        [[ ! "$proc" -ef "$dir/$binary" ]] || fail 'a process is using the WEB kit; stop it before removing the kit'
      done
    done
  done
  if [[ -n "$current" ]]; then rm -- "$root/current"; fi
  for dir in "${dirs[@]}"; do
    rm -- "$dir/caddy" "$dir/tproxy-server" "$dir/mtproto-proxy" "$dir/revision" "$dir/SHA256SUMS"
    rmdir -- "$dir"
  done
  rmdir --ignore-fail-on-non-empty -- "$root/releases" "$root" 2>/dev/null || true
}

case "${1:-}" in
  --print-default-recipe) [[ $# == 1 ]] || exit 2; printf '{"engine":"tproxy-server","commit":"%s"}\n' "$default_commit"; exit 0 ;;
  --installed-version) [[ $# == 1 ]] && installed_version; exit $? ;;
  --remove) [[ $# == 1 && $EUID == 0 ]] || exit 2; exec 9>/run/lock/iceslab-telegram-web.lock; flock -x 9; remove_kit; exit 0 ;;
  ''|--restart-agent) ;; # No inbound adapter needs restarting after the kit is installed.
  *) fail 'usage: bootstrap-telegram-web.sh [--installed-version|--remove]' ;;
esac
[[ $# -le 1 && $EUID == 0 ]] || fail 'the installer must run as root'
[[ "$(uname -s):$(uname -m)" == Linux:x86_64 ]] || fail 'upstream MTProxy requires Linux amd64'
[[ -n "$go_bin" ]] || fail 'install the node Go toolchain first'
commit="${TELEGRAM_WEB_COMMIT:-$default_commit}"
[[ "$commit" =~ ^[0-9a-f]{40}$ ]] || fail 'expected a full Git commit from telegramdesktop/tproxy-server'
exec 9>/run/lock/iceslab-telegram-web.lock
flock -x 9
if [[ "$(installed_version || true)" == "$commit" ]]; then
  printf '[telegram-web] already installed %s\n' "$commit"
  exit 0
fi

# The upstream combined installer owns ports 80/443 and the global Caddyfile.
# Here only the binaries are installed; existing services and sites keep running.
export DEBIAN_FRONTEND=noninteractive
apt-get update -q
apt-get install -y --no-install-recommends ca-certificates curl git make build-essential libssl-dev zlib1g-dev util-linux
builder=iceslab-web-build
if ! id "$builder" >/dev/null 2>&1; then
  useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin "$builder"
fi
work=$(mktemp -d)
stage=''
trap 'rm -rf -- "$work"; if [[ -n "$stage" ]]; then rm -rf -- "$stage"; fi' EXIT
install -d -m 0755 -o root -g root "$root" "$root/releases"
stage=$(mktemp -d "$root/.install.XXXXXXXX")
# Only the build user accesses its temporary tree. Root publishes ordinary files
# into a separate directory and never runs a build from an operator-selected commit.
chown "$builder" "$work"
build() {
  runuser -u "$builder" -- env -i HOME="$work" PATH="$(dirname "$go_bin"):/usr/bin:/bin" GOTOOLCHAIN=local "$@"
}
checkout() {
  local name="$1" repo="$2" revision="$3"
  build git init -q "$work/$name"
  build git -C "$work/$name" fetch -q --depth=1 "$repo" "$revision"
  build git -C "$work/$name" checkout -q --detach FETCH_HEAD
  [[ "$(build git -C "$work/$name" rev-parse HEAD)" == "$revision" ]] || fail "commit mismatch for $name"
}
checkout relay https://github.com/telegramdesktop/tproxy-server.git "$commit"
checkout mtproxy https://github.com/TelegramMessenger/MTProxy.git "$mtproxy_commit"
build "$go_bin" -C "$work/relay" build -mod=readonly -buildvcs=true -trimpath -o "$work/tproxy-server" ./cmd/tproxy-server
build make -C "$work/mtproxy" -j"$(nproc)"
copy_product() {
  # Read in the builder's privilege context (including symlink resolution).
  build cat "$1" >"$stage/$2"
  [[ -s "$stage/$2" ]] || fail "empty build product $2"
  chmod 0755 "$stage/$2"
}
copy_product "$work/tproxy-server" tproxy-server
copy_product "$work/mtproxy/objs/bin/mtproto-proxy" mtproto-proxy
curl -q --proto '=https' --proto-redir '=https' -fsSL --max-time 300 \
  "https://github.com/caddyserver/caddy/releases/download/v${caddy_version}/caddy_${caddy_version}_linux_amd64.tar.gz" -o "$stage/caddy.tar.gz"
printf '%s  %s\n' "$caddy_sha512" "$stage/caddy.tar.gz" | sha512sum --status -c -
member=$(tar -tzf "$stage/caddy.tar.gz" | awk '$0=="caddy" || $0=="./caddy" { n++; name=$0 } END { if(n!=1) exit 1; print name }')
tar -xzOf "$stage/caddy.tar.gz" -- "$member" > "$stage/caddy"
rm -- "$stage/caddy.tar.gz"
chmod 0755 "$stage/caddy"
vcs=$("$go_bin" version -m "$stage/tproxy-server" | awk -F= '/build[[:space:]]+vcs.revision=/{print $2}')
[[ "$vcs" == "$commit" ]] || fail 'compiled relay revision mismatch'
printf '%s\n' "$commit" >"$stage/revision"
(cd "$stage" && sha256sum caddy tproxy-server mtproto-proxy >SHA256SUMS)
chmod 0755 "$stage"
release="$root/releases/${commit}-${stage##*.}"
mv -T -- "$stage" "$release"
stage=$(mktemp -d "$root/.activate.XXXXXXXX")
ln -s -- "$release" "$stage/current"
mv -Tf -- "$stage/current" "$root/current"
printf '[telegram-web] installed kit %s in %s/current\n' "$commit" "$root"
