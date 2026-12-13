# IceSLab

English · [Русский](README.ru.md)

Manage your VPN and proxy servers from one dashboard. Add a server, choose which protocols it offers, and share a single subscription link with each user. When you change their settings, they can refresh the same link in their app.

## Install the panel

Use a fresh Linux server with [Docker Compose v2 and the required tools](scripts/ops/go-compose.md#requirements). Point your domain’s DNS A record to the server’s IPv4 address and open TCP ports 80 and 443.

Replace `panel.example.com` with your domain and run the commands below as `root`.

```bash
repo=https://raw.githubusercontent.com/icecompany-tech/iceslab/blackhole
PANEL_DOMAIN=panel.example.com bash <(curl -fsSL "$repo/scripts/install-go.sh")
```

Open your domain in a browser and sign in as `admin`. You’ll find the temporary password in `/opt/iceslab-go/first-admin` on the server. Change it after you sign in, then delete the file.

To update an installation made with this script, run `bash /opt/iceslab-go/src/scripts/iceslab.sh deploy` as root.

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
