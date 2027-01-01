<div align="center">
  <img src=".github/assets/iceslab-icon.svg" width="88" alt="Iceslab">
  <h1>Iceslab</h1>
  <p>A self-hosted panel for managing VPN and proxy servers.</p>
  <p>
    <a href="#install-the-panel"><img src="https://img.shields.io/badge/Get_started_%E2%86%92-7DD3FC?style=for-the-badge" alt="Get started"></a>
  </p>
  <p>
    <a href="https://github.com/icecompany-tech/iceslab/releases/latest"><img src="https://img.shields.io/github/v/release/icecompany-tech/iceslab?label=stable" alt="Stable release"></a>
    <a href="https://github.com/icecompany-tech/iceslab/releases/tag/v0.4.0-rc.2"><img src="https://img.shields.io/badge/Go_preview-v0.4.0--rc.2-7DD3FC" alt="Go preview 0.4.0-rc.2"></a>
    <a href="https://github.com/icecompany-tech/iceslab/stargazers"><img src="https://img.shields.io/github/stars/icecompany-tech/iceslab?style=social" alt="GitHub stars"></a>
    <a href="./LICENSE"><img src="https://img.shields.io/github/license/icecompany-tech/iceslab?color=007ec6" alt="AGPL-3.0 license"></a>
    <a href="https://github.com/icecompany-tech/iceslab/releases"><img src="https://img.shields.io/github/downloads/icecompany-tech/iceslab/total?label=downloads&amp;color=007ec6" alt="Release asset downloads"></a>
    <a href="https://github.com/icecompany-tech/iceslab/issues"><img src="https://img.shields.io/github/issues/icecompany-tech/iceslab?color=dfb317" alt="Open issues"></a>
  </p>
  <p>English · <a href="./README.ru.md">Русский</a></p>
</div>

Choose which protocols each server offers and give each user one subscription link. When you change their settings, they can refresh the same link in their app.

A Go agent on each server receives configuration updates over mTLS, applies them and reports back to the panel. You can run multiple cores on the same server, including Xray, Hysteria 2 and sing-box. Set an expiry date, traffic quota and device limit for each user.

**Go preview `v0.4.0-rc.2`** includes [GRE links](scripts/ops/gre.md). The installation example below targets the tagged preview. See the [documentation map (RU)](DOCUMENTATION.md) and [web development guide](apps/panel-web/README.md).

## Install the panel

**[v0.4.0-rc.2](https://github.com/icecompany-tech/iceslab/releases/tag/v0.4.0-rc.2)** is the Go preview. [v0.3.1](https://github.com/icecompany-tech/iceslab/releases/tag/v0.3.1) is the stable release. Keep your 0.3.x installation intact. Use a fresh Linux server with [Docker Compose v2 and the required tools](scripts/ops/go-compose.md#requirements). Point your domain’s DNS A record to the server’s IPv4 address and open TCP ports 80 and 443.

Replace `panel.example.com` with your domain and run the commands below as `root`.

```bash
export ICESLAB_RELEASE=v0.4.0-rc.2
repo=https://raw.githubusercontent.com/icecompany-tech/iceslab/$ICESLAB_RELEASE
curl -fsSL "$repo/scripts/install-go.sh" -o install-go.sh &&
  PANEL_DOMAIN=panel.example.com bash install-go.sh
```

For a new `blackhole` installation, the default is `GO_IMAGE_SOURCE=ghcr`: the
panel host pulls the three pinned GHCR images and never falls back to a local
build. Pin the installer handover to a full SHA from the reviewed checkout.
Run the optional GHCR login as the same `root` user; Docker prompts for the
token, so do not put it in a command or environment variable.

```bash
export ICESLAB_RELEASE=blackhole
export ICESLAB_REF_SHA=REPLACE_WITH_40_HEX_SHA
set -euo pipefail
repo=https://raw.githubusercontent.com/icecompany-tech/iceslab/$ICESLAB_REF_SHA
installer=$(mktemp)
trap 'rm -f -- "$installer"' EXIT
[[ $ICESLAB_REF_SHA =~ ^[0-9a-f]{40}$ ]] &&
  curl -fsSL "$repo/scripts/install-go.sh" -o "$installer" &&
  docker login ghcr.io &&
  PANEL_DOMAIN=panel.example.com GO_IMAGE_SOURCE=ghcr \
    ICESLAB_RELEASE="$ICESLAB_RELEASE" ICESLAB_REF_SHA="$ICESLAB_REF_SHA" \
    bash "$installer"
```

To deliberately build locally, set `GO_IMAGE_SOURCE=build` explicitly. There
is no automatic fallback. On a repeat, keep `GO_IMAGE_SOURCE=ghcr` only when
`go.env` also has `GO_IMAGE_SHA` and full `@sha256:` values for
`GO_PANEL_IMAGE`, `GO_WEB_IMAGE` and `GO_SUB_IMAGE`; a legacy `go.env` without
`GO_IMAGE_SOURCE` is treated as the old `build` mode. The node image is not
pulled on the panel host.

Open your domain in a browser and sign in as `admin`. You’ll find the temporary password in `/opt/iceslab-go/first-admin` on the server. Change it after you sign in, then delete the file.

For a Go RC1 upgrade, use the [deployment helper from RC2](scripts/ops/go-compose.md#обновление-из-терминала) to build the separate subscription image. [Read the release notes](.github/release-notes/v0.4.0-rc.2.md#what-changed).

## Which packages do I need?

The `blackhole` installer uses the GHCR images by default; set
`GO_IMAGE_SOURCE=build` for an intentional local build. To use prebuilt images,
[verify the GHCR digests](scripts/ops/go-images.md) against one commit. Earlier
releases use different image names or commands.

| Current role | Image |
| --- | --- |
| API, migrations and workers | `iceslab-backend` |
| Web interface | `iceslab-frontend` |
| Subscriptions | `iceslab-sub` |
| Node agent (separate VPN host) | `iceslab-node` |

Historical rollback references are the RC1 `iceslab-panel` / `iceslab-panel-web`
names and the 0.3.1 Fastify layout. The current installer does not pull those
names. Preserve their old digests for rollback.

## How it works

```text
Admin       → Panel → Node agents
VPN app     → Subscription link → Connection settings

Direct      → Entry server → Internet
Cascade     → Entry server → Exit server → Internet
```

The panel tells the app how to connect. User traffic goes through the VPN servers without passing through the panel.

**Built with** Go, React, TypeScript, PostgreSQL, Redis, River, nginx and Caddy.

[Install script](scripts/install-go.sh) · [Setup and recovery](scripts/ops/go-compose.md) · [AGPL-3.0](LICENSE)
