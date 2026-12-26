<div align="center">
  <img src=".github/assets/iceslab-icon.svg" width="88" alt="Iceslab">
  <h1>Iceslab</h1>
  <p>A self-hosted panel for managing VPN and proxy servers.</p>
  <p>
    <a href="#install-the-panel"><img src="https://img.shields.io/badge/Get_started_%E2%86%92-7DD3FC?style=for-the-badge" alt="Get started"></a>
  </p>
  <p>
    <a href="https://github.com/icecompany-tech/iceslab/releases/latest"><img src="https://img.shields.io/github/v/release/icecompany-tech/iceslab?label=stable" alt="Stable release"></a>
    <a href="https://github.com/icecompany-tech/iceslab/releases/tag/v0.4.0-rc.1"><img src="https://img.shields.io/badge/Go_preview-v0.4.0--rc.1-7DD3FC" alt="Go preview 0.4.0-rc.1"></a>
    <a href="https://github.com/icecompany-tech/iceslab/stargazers"><img src="https://img.shields.io/github/stars/icecompany-tech/iceslab?style=social" alt="GitHub stars"></a>
    <a href="./LICENSE"><img src="https://img.shields.io/github/license/icecompany-tech/iceslab?color=007ec6" alt="AGPL-3.0 license"></a>
    <a href="https://github.com/icecompany-tech/iceslab/releases"><img src="https://img.shields.io/github/downloads/icecompany-tech/iceslab/total?label=downloads&amp;color=007ec6" alt="Release asset downloads"></a>
    <a href="https://github.com/icecompany-tech/iceslab/issues"><img src="https://img.shields.io/github/issues/icecompany-tech/iceslab?color=dfb317" alt="Open issues"></a>
  </p>
  <p>English · <a href="./README.ru.md">Русский</a></p>
</div>

Choose which protocols each server offers and give each user one subscription link. When you change their settings, they can refresh the same link in their app.

A Go agent on each server receives configuration updates over mTLS, applies them and reports back to the panel. You can run multiple cores on the same server, including Xray, Hysteria 2 and sing-box. Set an expiry date, traffic quota and device limit for each user.

**Working branch `blackhole`** contains changes after `v0.4.0-rc.1`, including [GRE links](scripts/ops/gre.md). The installation example below targets the tagged preview. See the [documentation map (RU)](DOCUMENTATION.md) and [web development guide](apps/panel-web/README.md).

## Install the panel

**[v0.4.0-rc.1](https://github.com/icecompany-tech/iceslab/releases/tag/v0.4.0-rc.1)** is the Go preview. [v0.3.1](https://github.com/icecompany-tech/iceslab/releases/tag/v0.3.1) is the stable release. Keep your 0.3.x installation intact. Use a fresh Linux server with [Docker Compose v2 and the required tools](scripts/ops/go-compose.md#requirements). Point your domain’s DNS A record to the server’s IPv4 address and open TCP ports 80 and 443.

Replace `panel.example.com` with your domain and run the commands below as `root`.

```bash
export ICESLAB_RELEASE=v0.4.0-rc.1
repo=https://raw.githubusercontent.com/icecompany-tech/iceslab/$ICESLAB_RELEASE
curl -fsSL "$repo/scripts/install-go.sh" -o install-go.sh &&
  PANEL_DOMAIN=panel.example.com bash install-go.sh
```

Open your domain in a browser and sign in as `admin`. You’ll find the temporary password in `/opt/iceslab-go/first-admin` on the server. Change it after you sign in, then delete the file.

For the next Go release, set `ICESLAB_RELEASE` to its tag and run `bash /opt/iceslab-go/src/scripts/iceslab.sh deploy` as root. [Read the release notes](.github/release-notes/v0.4.0-rc.1.md#what-changed).

## Which packages do I need?

The `blackhole` installer builds the API, subscription service and interface from source. To use prebuilt images, [verify the GHCR digests](scripts/ops/go-images.md) against one commit. Earlier releases use different image names or commands.

| Component | `blackhole` | 0.4.0 RC 1 | 0.3.1 |
| --- | --- | --- | --- |
| API, migrations and workers | `iceslab-backend` | `iceslab-panel` | `iceslab-backend` |
| Web interface | `iceslab-frontend` | `iceslab-panel-web` | `iceslab-frontend` |
| Subscriptions | `iceslab-sub` | `iceslab-panel` | `iceslab-backend` |
| Node agent | `iceslab-node` | `iceslab-node` | `iceslab-node` |

The `0.3.1` and `blackhole` backend tags run different applications. Preserve the old digests for rollback.

Use matching version tags across components. The node agent runs on each VPN server.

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
