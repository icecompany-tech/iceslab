# IceSLab · Go

English · [Русский](README.ru.md) · [AGPL-3.0](LICENSE) · `blackhole`

Self-hosted control panel for nodes, user access and subscriptions.

## Install

Start on a fresh Linux host as root with Docker Compose v2, Git, curl, OpenSSL 3 and Python 3. Point the DNS A record at the host, open ports 80/443 and replace the domain.

```bash
PANEL_DOMAIN=panel.example.com bash <(curl -fsSL https://raw.githubusercontent.com/icecompany-tech/iceslab/blackhole/scripts/install-go.sh)
```

Sign in → [https://panel.example.com](https://panel.example.com) · `admin` · password in `/opt/iceslab-go/first-admin`. Change the password and delete the file after login.

[Installer](scripts/install-go.sh) · [Configuration and rollback](scripts/ops/go-compose.md)

## How it works

```mermaid
flowchart LR
  O[Operator] -->|HTTPS| P[Caddy + nginx]
  U[Client] -->|/sub| P
  P --> UI[React]
  P --> API[Go API]
  P --> S[Go sub]
  S <-->|mTLS| API
  API --> DB[(PostgreSQL)]
  API --> R[(Redis)]
  W[Go workers] <--> DB
  W --> R
  W <-->|mTLS| N[Node agent]
  N --> C[Cores]
  U -->|Traffic| C
  C -.->|Cascade| E[Exit node]
```

**Stack** · Go, River, PostgreSQL 16, Redis 7, React, TypeScript, Vite, nginx, Caddy, Docker Compose.
