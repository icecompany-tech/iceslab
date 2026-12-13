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

```text
Оператор → Панель → Go API ──┬→ PostgreSQL + Redis
                             └→ River → Воркеры → Агенты нод

Клиент → /sub → Go sub ↔ Go API
Клиент → Входная нода → [Выходная нода] → Интернет
```

**Стек** · Go, River, PostgreSQL 16, Redis 7, React, TypeScript, Vite, nginx, Caddy, Docker Compose.
