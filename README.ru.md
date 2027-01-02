<div align="center">
  <img src=".github/assets/iceslab-icon.svg" width="88" alt="Iceslab">
  <h1>Iceslab</h1>
  <p>Панель для управления VPN и прокси на своих серверах.</p>
  <p>
    <a href="#установка-панели"><img src="https://img.shields.io/badge/%D0%9D%D0%B0%D1%87%D0%B0%D1%82%D1%8C_%E2%86%92-7DD3FC?style=for-the-badge" alt="Начать"></a>
  </p>
  <p>
    <a href="https://github.com/icecompany-tech/iceslab/releases/latest"><img src="https://img.shields.io/github/v/release/icecompany-tech/iceslab?label=stable" alt="Стабильная версия"></a>
    <a href="https://github.com/icecompany-tech/iceslab/releases/tag/v0.4.0-rc.2"><img src="https://img.shields.io/badge/Go_preview-v0.4.0--rc.2-7DD3FC" alt="Версия на Go 0.4.0-rc.2"></a>
    <a href="https://github.com/icecompany-tech/iceslab/stargazers"><img src="https://img.shields.io/github/stars/icecompany-tech/iceslab?style=social" alt="Звёзды на GitHub"></a>
    <a href="./LICENSE"><img src="https://img.shields.io/github/license/icecompany-tech/iceslab?color=007ec6" alt="Лицензия AGPL-3.0"></a>
    <a href="https://github.com/icecompany-tech/iceslab/releases"><img src="https://img.shields.io/github/downloads/icecompany-tech/iceslab/total?label=downloads&amp;color=007ec6" alt="Загрузки файлов релизов"></a>
    <a href="https://github.com/icecompany-tech/iceslab/issues"><img src="https://img.shields.io/github/issues/icecompany-tech/iceslab?color=dfb317" alt="Открытые задачи"></a>
  </p>
  <p><a href="./README.md">English</a> · Русский</p>
</div>

Выберите протоколы для каждого сервера и отправьте пользователю одну ссылку на подписку. После изменения настроек ему достаточно обновить подписку в приложении.

Агент на Go получает настройки от панели по mTLS, применяет их и сообщает результат. На одном сервере могут работать несколько ядер, в том числе Xray, Hysteria 2 и sing-box. Для каждого пользователя можно задать срок доступа, лимит трафика и число устройств.

**В `v0.4.0-rc.2`** добавлена [связь нод через GRE](scripts/ops/gre.md). Команда установки ниже закреплена за тегом. См. [карту документации](DOCUMENTATION.md) и [запуск интерфейса](apps/panel-web/README.md).

## Установка панели

**[v0.4.0-rc.2](https://github.com/icecompany-tech/iceslab/releases/tag/v0.4.0-rc.2)** позволяет попробовать панель на Go. Стабильная версия [v0.3.1](https://github.com/icecompany-tech/iceslab/releases/tag/v0.3.1) по-прежнему доступна. Если у вас уже работает панель 0.3.x, сохраните её. Для установки нужен чистый Linux-сервер с Docker Compose v2. [Полный список требований](scripts/ops/go-compose.md#requirements). В A-записи домена укажите IPv4-адрес сервера. Откройте TCP-порты 80 и 443.

Замените `panel.example.com` на свой домен и запустите установку от имени `root`.

```bash
export ICESLAB_RELEASE=v0.4.0-rc.2
repo=https://raw.githubusercontent.com/icecompany-tech/iceslab/$ICESLAB_RELEASE
curl -fsSL "$repo/scripts/install-go.sh" -o install-go.sh &&
  PANEL_DOMAIN=panel.example.com bash install-go.sh
```

Новая установка `blackhole` по умолчанию использует `GO_IMAGE_SOURCE=ghcr`:
панельный сервер получает три закреплённых образа GHCR и не переключается на
локальную сборку при ошибке. Закрепите передачу установщику полным SHA из
проверенного checkout. Если GHCR приватный, выполните вход под тем же
пользователем `root`; Docker сам запросит токен, поэтому не передавайте его в
команде или переменной окружения.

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

Для намеренной локальной сборки укажите `GO_IMAGE_SOURCE=build` явно. Fallback
на сборку отсутствует. При повторном запуске режим `ghcr` сохраняется только
если в `go.env` есть `GO_IMAGE_SHA` и полные значения `@sha256:` для
`GO_PANEL_IMAGE`, `GO_WEB_IMAGE` и `GO_SUB_IMAGE`; старый `go.env` без
`GO_IMAGE_SOURCE` считается режимом `build`. Образ ноды на панельном сервере
не загружается.

Откройте свой домен в браузере и войдите в панель под именем `admin`. Временный пароль хранится на сервере в файле `/opt/iceslab-go/first-admin`. После входа смените пароль и удалите файл.

Для перехода с Go RC1 используйте [скрипт обновления из RC2](scripts/ops/go-compose.md#обновление-из-терминала), который собирает отдельный образ подписок. [Что изменилось в этой версии](.github/release-notes/v0.4.0-rc.2.md).

## Какие образы нужны

Установщик ветки `blackhole` по умолчанию использует образы GHCR; для
намеренной локальной сборки укажите `GO_IMAGE_SOURCE=build`. Для готовых
образов [сверьте digest в GHCR](scripts/ops/go-images.md) с одной ревизией
проекта.

| Текущая роль | Образ |
| --- | --- |
| API, миграции и фоновые задачи | `iceslab-backend` |
| Веб-интерфейс | `iceslab-frontend` |
| Выдача подписок | `iceslab-sub` |
| Агент ноды (отдельный VPN-сервер) | `iceslab-node` |

Исторические имена для отката: RC1 `iceslab-panel` / `iceslab-panel-web` и
Fastify-схема 0.3.1. Текущий установщик их не загружает. Сохраните digest
старых образов для отката.

## Как это работает

```text
Администратор → Панель → Агенты на серверах
VPN-приложение → Ссылка на подписку → Настройки подключения

Напрямую → Входной сервер → Интернет
Каскад   → Входной сервер → Выходной сервер → Интернет
```

Панель передаёт приложению настройки подключения. Сам трафик идёт через VPN-серверы, минуя панель.

**Стек** · Go, React, TypeScript, PostgreSQL, Redis, River, nginx и Caddy.

[Установщик](scripts/install-go.sh) · [Настройка и восстановление](scripts/ops/go-compose.md) · [AGPL-3.0](LICENSE)
