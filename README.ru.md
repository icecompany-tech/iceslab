# IceSLab · Go

[English](README.md) · Русский · [AGPL-3.0](LICENSE) · `blackhole`

Панель управления нодами, доступом пользователей и подписками.

## Установка

Чистый сервер Linux, root, Docker Compose v2, Git, curl, OpenSSL 3 и Python 3. Направьте DNS A на сервер, откройте 80/443 и замените домен.

```bash
PANEL_DOMAIN=panel.example.com bash <(curl -fsSL https://raw.githubusercontent.com/icecompany-tech/iceslab/blackhole/scripts/install-go.sh)
```

Вход → [https://panel.example.com](https://panel.example.com) · `admin` · пароль в `/opt/iceslab-go/first-admin`. После входа смените пароль и удалите файл.

[Установщик](scripts/install-go.sh) · [Настройка и откат](scripts/ops/go-compose.md)

## Как это работает

```mermaid
flowchart LR
  O[Оператор] -->|HTTPS| P[Caddy + nginx]
  U[Клиент] -->|/sub| P
  P --> UI[React]
  P --> API[Go API]
  P --> S[Go sub]
  S <-->|mTLS| API
  API --> DB[(PostgreSQL)]
  API --> R[(Redis)]
  W[Go workers] <--> DB
  W --> R
  W <-->|mTLS| N[Агент ноды]
  N --> C[Ядра]
  U -->|Трафик| C
  C -.->|Каскад| E[Выходная нода]
```

**Стек** · Go, River, PostgreSQL 16, Redis 7, React, TypeScript, Vite, nginx, Caddy, Docker Compose.
