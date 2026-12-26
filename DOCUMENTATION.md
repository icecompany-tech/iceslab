# Документация IceSLab

Срез ветки `blackhole` от 26.12.2026, коммит `4a486195`. Здесь разрабатывается Go-панель 0.4.0. Установщик из [README](README.ru.md) по приведённой там команде устанавливает версию из тега. Для воспроизводимой проверки изменений ветки зафиксируйте полный SHA и используйте [инструкцию Go Compose](scripts/ops/go-compose.md).

## Эксплуатация

| Задача | Документ |
|---|---|
| Установить панель и проверить сервисы | [Установка на русском](README.ru.md) · [English](README.md) · [Go Compose](scripts/ops/go-compose.md) · [Проверка образов GHCR](scripts/ops/go-images.md) |
| Собрать агент и проверить связь | [Агент ноды](apps/node/README.md) · [Ключи агента](.github/agent-keys/README.md) |
| Собрать исходники Go Compose по SHA | [Генератор архива](scripts/ops/go-source-bundle.py) · [Инструкция](scripts/ops/go-compose.md#архив-исходников-go-compose) |
| Настроить связь двух нод | [GRE, допуск и диагностика](scripts/ops/gre.md) |
| Проверить обновление и восстановление | [Репетиция миграции](scripts/ops/test-go-migration-rehearsal.md) · [Восстановление Redis](scripts/ops/test-go-redis-recovery.md) |
| Проверить клиентскую выдачу | [Подписка v1](apps/panel/api/subscription-v1.md) · [Зависимости страницы](apps/panel/internal/delivery/subpage/dependency-map.md) |
| Сообщить о проблеме | [Безопасность](SECURITY.md) · [Конфиденциальность](PRIVACY.md) |

## Разработка и проверка

- Начните с [правил репозитория](AGENTS.md), [стандарта разработки](CONTRIBUTING.ru.md) и [выбора ветки](CONTRIBUTING.md). Сверяйте команды с [CI](.github/workflows/ci.yml).
- **Go-панель** — [исходники](apps/panel/), [сценарии](apps/panel/features/README.md), [контракт API оператора](apps/panel/api/operator-openapi.md), [проверка соединения профиля](apps/panel/api/profile-test-connect.md).
- **Интерфейс** — [запуск panel-web и проверки](apps/panel-web/README.md). При изменении API сверяйте сгенерированные типы.
- **Стенды** — [нагрузочные испытания](scripts/loadstand/README.md), [фиксированные примеры GRE R1](apps/panel/parity/testdata/gre-r1-panel-apply/README.md). Границы проверки каждого стенда описаны в его инструкции.
- **Ревью и выпуск** — [шаблон PR](.github/pull_request_template.md), [порядок публикации](.github/release-notes/README.md), [история изменений](CHANGELOG.md), [условия использования марки](TRADEMARK.md).

## Совместимость и история

Для линии 0.3.x сохранены [панель Fastify](apps/panel-backend/README.md), [адаптеры](apps/panel-backend/src/core-adapters/README.md), [старый интерфейс](apps/panel-frontend/README.md) и [dev container](.devcontainer/README.md). Сверяйте общие типы в [packages/shared](packages/shared/README.md).

Описание [0.4.0-rc.1](.github/release-notes/v0.4.0-rc.1.md) относится к своему тегу. История 0.3.x — [rc.1](.github/release-notes/v0.3.0-rc.1.md), [rc.2](.github/release-notes/v0.3.0-rc.2.md), [0.3.0](.github/release-notes/v0.3.0.md), [0.3.1](.github/release-notes/v0.3.1.md).
