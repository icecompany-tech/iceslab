# Go GHCR images

## Current `blackhole` panel host: three images

The panel host uses exactly three roles: `iceslab-backend`, `iceslab-frontend`,
and `iceslab-sub`. `iceslab-node` is installed separately on VPN servers and is
not pulled by the panel host. A new `blackhole` install defaults to
`GO_IMAGE_SOURCE=ghcr`; `GO_IMAGE_SOURCE=build` is an explicit local-build
choice. There is no fallback from a failed GHCR operation to a build.

On a repeat, retain GHCR mode only when the saved `go.env` has
`GO_IMAGE_SOURCE=ghcr`, the requested `GO_IMAGE_SHA`, and full `@sha256:` values
for `GO_PANEL_IMAGE`, `GO_WEB_IMAGE`, and `GO_SUB_IMAGE`. A legacy `go.env`
without `GO_IMAGE_SOURCE` is treated as `build`. Never decide from a mutable tag.

Authenticate before a private pull as the same root user that runs the
installer. `docker login ghcr.io` must prompt for the token; do not put a token
in a command, environment variable, log, or report.

From the reviewed checkout, use the panel-only helper. `pull-panel` creates a
new, absent env file and installs it atomically; it does not overwrite an
existing path:

```sh
checkout=/opt/iceslab-checkout
sha=0123456789abcdef0123456789abcdef01234567
new_file=/etc/iceslab/go.env.new
docker login ghcr.io
bash "$checkout/scripts/ops/go-images.sh" pull-panel "$sha" "$new_file"
bash "$checkout/scripts/ops/go-images.sh" verify-panel "$sha" "$new_file"
```

`pull-panel` pulls and verifies only backend, frontend, and sub. It writes
exactly these four lines, in this order:

```text
GO_PANEL_IMAGE=...
GO_WEB_IMAGE=...
GO_SUB_IMAGE=...
GO_IMAGE_SHA=...
```

The target path must be an absolute regular non-symlink path accepted by the
helper. `verify-panel` accepts an env file containing other fields, checks the
three full digest references and their requested revision, and prints exactly
three local image IDs on one space-separated line in backend, frontend, sub
order (`sha256:... sha256:... sha256:...`). A non-zero result is a hard
refusal. Repeat/update checks must compare these immutable IDs and the full
SHA, never a tag. A failed pull or verification leaves the prior installation
untouched; it must not trigger a local-build fallback. Do not delete GHCR
packages or pull `iceslab-node` on the panel host.

## CI/manual verification of four current images

CI publishes four Go-era images as `ghcr.io/icecompany-tech/iceslab-backend`,
`iceslab-frontend`, `iceslab-sub`, and `iceslab-node`. A successful Docker job
on the supported branch/tag pushes `sha-<7>` from the commit; a pull request,
failed/skipped Docker job, or arbitrary commit does not create that tag. Release
tags also receive semver tags. A semver or branch tag is not an acceptable
deployment pin.

The normal `docker-compose.go.yml` path builds `iceslab-backend:local`,
`iceslab-frontend:local` and the separate `iceslab-sub:local` target locally.
The node image is the fourth independently verified agent image. This is the
full manual/CI check used for the current four-image bundle and rollback; it is
not the panel-only `blackhole` install above:

```sh
bash scripts/ops/go-images.sh pull "$FULL_COMMIT_SHA" /etc/iceslab/go-images.env
bash scripts/ops/go-images.sh verify "$FULL_COMMIT_SHA"
```

The command fails if any image is absent, has another
`org.opencontainers.image.revision`, or has no `ghcr.io/...@sha256:` digest. It
writes digest references only after all four pass. `GO_PANEL_IMAGE` names the
backend image for compatibility; `GO_WEB_IMAGE`, `GO_SUB_IMAGE` and
`GO_NODE_IMAGE` name the frontend, sub and node images.

Create a protected Compose env file from the existing protected `go.env` and
the five verified fields written by `pull`; do not export another value over
them and do not let a parent shell override them. The `config` command reads
that file directly under a clean environment and checks its full SHA and all
four immutable digest refs before asking Compose to parse it.

For example, remove only the old image fields and append the helper output into
a private temporary file. The target directory and target path must not be
symlinks; the final rename is checked and does not follow a symlink. This does
not print or source the secret values:

```sh
set -euo pipefail
umask 077
target=/etc/iceslab/go-ghcr.env
parent=${target%/*}
[[ -d $parent && ! -L $parent && $(readlink -f -- "$parent") == "$parent" ]]
[[ ! -L $target && (! -e $target || -f $target) ]]
[[ -f /etc/iceslab/go.env && ! -L /etc/iceslab/go.env ]]
[[ -f /etc/iceslab/go-images.env && ! -L /etc/iceslab/go-images.env ]]
tmp=$(mktemp "$parent/.go-ghcr.env.XXXXXXXX")
trap 'rm -f -- "$tmp"' EXIT
awk '!/^(GO_PANEL_IMAGE|GO_WEB_IMAGE|GO_SUB_IMAGE|GO_NODE_IMAGE|GO_IMAGE_SHA)=/' \
  /etc/iceslab/go.env > "$tmp"
cat /etc/iceslab/go-images.env >> "$tmp"
chmod 600 "$tmp"
mv -T -- "$tmp" "$target"
trap - EXIT
[[ ! -L $target && $(stat -c '%a' "$target") == 600 ]]
```

Use the GHCR override with the resulting protected env file:

```sh
bash scripts/ops/go-images.sh config iceslab-go /etc/iceslab/go-ghcr.env
```

The helper is the only approved config gate here. It re-inspects all four
immutable digest refs and their OCI revision labels before Compose parsing. The
images therefore need to be present locally from the preceding `pull`. Do not
source `go.env`, export another env file, or run a separate `compose up` from
this note: those actions could override the verified digest. After owner
approval, the same protected file must be passed unchanged to the operational
Compose command, under the existing install/backup/writer gates. Compose
parsing itself does not need a daemon, but this helper's preflight does: it must
inspect the four locally pulled immutable digests and their OCI revisions.
`docker-compose.go-ghcr.yml` removes all build keys, sets `pull_policy: never`
for every service, preserves the existing loopback API port, healthchecks,
named `pgdata`/`redisdata` volumes, TLS mounts, one-shot `migrate`, and the four
workers. `sub` uses the independent Dockerfile `sub` target and shares only the
API network namespace; it has its own image and healthcheck. It has no legacy
backend service or legacy image. The helper prints only PASS/diagnostics and
never prints config or secret values. If the requested full SHA was not
published by a successful CI Docker job, `pull` fails at the missing `sha-<7>`
tag and writes no env file.

The helper does not alter `install-go.sh`, legacy Compose, or rollback. The
same project/volume inventory, backup, migrate, writer, and recovery gates
remain mandatory. Do not point this override at existing legacy volumes or run
legacy and Go writers together. A failed verification leaves the existing
installation untouched. Preserve RC1/RC2 historical procedures and old
packages until RC3; do not make an image-size promise before measurements.

Offline regression harness (no daemon, pull, build or services):

```sh
bash scripts/ops/go-images-test.sh
```
