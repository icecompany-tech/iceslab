# Go GHCR images

CI publishes four Go-era images as `ghcr.io/icecompany-tech/iceslab-backend`,
`iceslab-frontend`, `iceslab-sub`, and `iceslab-node`. A successful Docker job on the
supported branch/tag pushes receives `sha-<7>` from the commit; a pull request,
failed/skipped Docker job, or an arbitrary commit does not create that tag.
Release tags also receive semver tags. A semver or branch tag is not an
acceptable deployment pin.

The normal `docker-compose.go.yml` path builds `iceslab-backend:local`,
`iceslab-frontend:local` and the separate `iceslab-sub:local` target locally.
The node image is the fourth independently verified agent image. For an
image-only run, first pull all four images for the
same full lowercase commit SHA and verify their OCI revision labels and GHCR
RepoDigests:

```sh
bash scripts/ops/go-images.sh pull "$FULL_COMMIT_SHA" /etc/iceslab/go-images.env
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
immutable digest refs and their OCI revision labels before Compose parsing.
The images therefore need to be present locally from the preceding `pull`.
Do not source `go.env`,
export another env file, or run a separate `compose up` from this note:
those actions could override the verified digest. After owner approval, the
same protected file must be passed unchanged to the operational Compose
command, under the existing install/backup/writer gates. Compose parsing itself
does not need a daemon, but this helper's preflight does: it must inspect the
four locally pulled immutable digests and their OCI revisions. `docker-compose.go-ghcr.yml` removes all build keys, sets `pull_policy: never`
for every service, preserves the existing loopback API port, healthchecks,
named `pgdata`/`redisdata` volumes, TLS mounts, one-shot `migrate`, and the
four workers. `sub` uses the independent Dockerfile `sub` target and shares
only the API network namespace; it has its own image and healthcheck. It has no
legacy backend service or legacy image. The helper
prints only PASS/diagnostics and never prints config or secret values. If the
requested full SHA was not published by a successful CI Docker job, `pull`
fails at the missing `sha-<7>` tag and writes no env file.

The helper does not alter `install-go.sh`, legacy Compose, or rollback. The
same project/volume inventory, backup, migrate, writer, and recovery gates
remain mandatory. Do not point this override at existing legacy volumes or run
legacy and Go writers together. A failed verification leaves the existing
installation untouched.

Offline regression harness (no daemon, pull, build or services):

```sh
bash scripts/ops/go-images-test.sh
```
