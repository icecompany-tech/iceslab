# Iceslab

[![License](https://img.shields.io/github/license/icecompany-tech/iceslab?color=97ca00)](./LICENSE)
[![Release asset downloads](https://img.shields.io/github/downloads/icecompany-tech/iceslab/total?label=downloads&color=007ec6)](https://github.com/icecompany-tech/iceslab/releases)
[![Release](https://img.shields.io/github/v/release/icecompany-tech/iceslab?include_prereleases&label=release)](https://github.com/icecompany-tech/iceslab/releases)
[![Stars](https://img.shields.io/github/stars/icecompany-tech/iceslab?style=social)](https://github.com/icecompany-tech/iceslab/stargazers)
[![Open issues](https://img.shields.io/github/issues/icecompany-tech/iceslab?color=dfb317)](https://github.com/icecompany-tech/iceslab/issues)

English · [Русский](README.ru.md)

Manage your VPN and proxy servers from one dashboard. Add a server, choose which protocols it offers, and share a single subscription link with each user. When you change their settings, they can refresh the same link in their app.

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

For the next Go release, set `ICESLAB_RELEASE` to its tag and run `bash /opt/iceslab-go/src/scripts/iceslab.sh deploy` as root. [Read the release notes](.github/release-notes/v0.4.0-rc.1.md#english).

## Which packages do I need?

The installer builds the panel and web interface from source. If you pull images directly, you may need to sign in to GitHub Container Registry.

| Component | Go preview (0.4.0 RC 1) | Stable (0.3.1) |
| --- | --- | --- |
| API and background jobs | `iceslab-panel` | `iceslab-backend` |
| Web interface | `iceslab-panel-web` | `iceslab-frontend` |
| Node agent | `iceslab-node` | `iceslab-node` |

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
