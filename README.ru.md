# Iceslab

[![Лицензия](https://img.shields.io/github/license/icecompany-tech/iceslab?color=97ca00)](./LICENSE)
[![Загрузки файлов релизов](https://img.shields.io/github/downloads/icecompany-tech/iceslab/total?label=downloads&color=007ec6)](https://github.com/icecompany-tech/iceslab/releases)
[![Версия](https://img.shields.io/github/v/release/icecompany-tech/iceslab?include_prereleases&label=release)](https://github.com/icecompany-tech/iceslab/releases)
[![Звёзды](https://img.shields.io/github/stars/icecompany-tech/iceslab?style=social)](https://github.com/icecompany-tech/iceslab/stargazers)
[![Открытые задачи](https://img.shields.io/github/issues/icecompany-tech/iceslab?color=dfb317)](https://github.com/icecompany-tech/iceslab/issues)

[English](README.md) · Русский

Iceslab объединяет ваши VPN-серверы и прокси в одной панели. Добавьте сервер, выберите протоколы и отправьте каждому пользователю одну ссылку на подписку. Если вы измените настройки, пользователю достаточно обновить подписку в приложении.

## Установка панели

**[v0.4.0-rc.1](https://github.com/icecompany-tech/iceslab/releases/tag/v0.4.0-rc.1)** позволяет попробовать панель на Go. Стабильная версия [v0.3.1](https://github.com/icecompany-tech/iceslab/releases/tag/v0.3.1) по-прежнему доступна. Если у вас уже работает панель 0.3.x, сохраните её. Для установки нужен чистый Linux-сервер с Docker Compose v2. [Полный список требований](scripts/ops/go-compose.md#requirements). В A-записи домена укажите IPv4-адрес сервера. Откройте TCP-порты 80 и 443.

Замените `panel.example.com` на свой домен и запустите установку от имени `root`.

```bash
export ICESLAB_RELEASE=v0.4.0-rc.1
repo=https://raw.githubusercontent.com/icecompany-tech/iceslab/$ICESLAB_RELEASE
curl -fsSL "$repo/scripts/install-go.sh" -o install-go.sh &&
  PANEL_DOMAIN=panel.example.com bash install-go.sh
```

Откройте свой домен в браузере и войдите в панель под именем `admin`. Временный пароль хранится на сервере в файле `/opt/iceslab-go/first-admin`. После входа смените пароль и удалите файл.

Когда выйдет следующая версия Go-панели, укажите её тег в `ICESLAB_RELEASE` и выполните `bash /opt/iceslab-go/src/scripts/iceslab.sh deploy` от имени `root`. [Что изменилось в этой версии](.github/release-notes/v0.4.0-rc.1.md).

## Какие образы нужны

Установщик собирает панель и интерфейс из исходников. Если вы скачиваете готовые образы, может потребоваться вход в GitHub Container Registry.

| Компонент | Версия на Go (0.4.0 RC 1) | Стабильная версия (0.3.1) |
| --- | --- | --- |
| API и фоновые задачи | `iceslab-panel` | `iceslab-backend` |
| Веб-интерфейс | `iceslab-panel-web` | `iceslab-frontend` |
| Агент ноды | `iceslab-node` | `iceslab-node` |

Используйте один тег версии для всех компонентов. Агент устанавливается на каждый VPN-сервер.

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
