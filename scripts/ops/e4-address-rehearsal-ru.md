# E4: безопасный локальный smoke T02–T05 и T27

Краткая инструкция для синтетического стенда. Она не заменяет полный план
T02/T05 и не разрешает запуск на рабочем узле, реальную публикацию адресов или
внешние сетевые пробы. Все наблюдатели, адреса, сертификаты и записи должны
быть одноразовыми синтетическими фикстурами.

## Что проверяется

- T02–T03: реальный Go-контракт `AddressSnapshot`, стабильные поля/массивы,
  исключение container/internal адресов и согласованная оценка NAT.
- T03–T05: реальный `UserTransport` панели, mTLS к двум синтетическим HTTPS
  агентам, отсутствие query/legacy endpoint, повторное наблюдение и fail-closed
  статусы. Внешний reflector не вызывается самим runner.
- T27: реальный offline CLI `apps/panel/cmd/iceslab-migration-preview` на
  копии фикстуры: create → replay (idempotent) → допустимый delta; повторяемый
  redacted report и отказ malformed/duplicate/unsafe input.

Статус адреса в операторской форме только диагностический: `confirmed`,
`unverified`, `conflict`, `excluded`. `confirmed` не является разрешением на
продажу или выдачу ресурса. Любой `conflict`, неполное наблюдение, stale/empty
snapshot или недоступный агент оставляет результат не подтверждённым.

## Два выхода и `NODE_ADDRESS_REFLECTORS`

Для стенда с двумя независимыми выходами нужны две синтетические HTTPS-фигуры:

```json
[
  {"id":"observer-a","url":"https://<fixture-host-a>/peer","ipv4":"<fixture-ip-a>"},
  {"id":"observer-b","url":"https://<fixture-host-b>/peer","ipv4":"<fixture-ip-b>"}
]
```

В рабочем запуске значения выше не использовать: это только форма фикстуры;
runner подставляет адреса своих одноразовых HTTPS-серверов, а не внешние
адреса.
`NODE_ADDRESS_REFLECTORS` обязан быть JSON-массивом ровно из двух элементов.
Каждый элемент должен иметь уникальные `id`, host и фиксированные destination
IP для используемой семьи адресов; URL — только HTTPS, без userinfo, query,
fragment и redirect. Ответ observer — HTTP 200 с одним plain-text IP нужной
семьи. Повтор host или destination, неизвестные поля и отсутствие fixed IP
отклоняются. Публичный IP не добавлять в документацию или журнал.

Если `NODE_ADDRESS_REFLECTORS` не задан, агент намеренно делает только
локальный census и отдаёт пустые `observations`; это полезный negative smoke,
но не проверка двух выходов. Два выхода засчитываются лишь когда обе
синтетические наблюдательные ответы получены и согласованы для eligible
адреса. `container`, `internal`, `tunnel`, down/link-local адреса исключаются;
разные ответы дают `conflict`, missing/failed observer — `unverified`.

## T02 локальная модель двух NAT mappings

Запускать только в отдельной Linux-среде, где `unshare` доступен обычному
пользователю:

```bash
bash scripts/ops/test-e4-nat-lab.sh
```

Runner создаёт одноразовые user, network и mount namespace, затем четыре
дочерних network namespace и veth. В маршрутизирующем namespace включается
только локальный IPv4 forwarding и настоящий `iptables -t nat` SNAT. Два
локальных источника `10.77.0.2` и `10.77.0.6` обращаются к обоим HTTP observer,
а observer видят синтетические адреса TEST-NET `198.51.100.11` и
`198.51.100.12`. Все четыре пары проверяются до и после изменения
правила SNAT первого источника. Второй адрес при этом не меняется.
Затем первый наблюдатель останавливается, а второй должен ответить
на запросы с обоих адресов.

Это модель поведения двух отображений внутри изолированного namespace, а не
доказательство внешнего NAT или измерение публичного адреса. Runner не требует
`sudo`, не добавляет default route, не меняет сеть хоста и не открывает внешние
соединения.

## Безопасные DSN-gates

Runner не поднимает PostgreSQL и не меняет окружение автоматически. Перед
mTLS-прогоном владелец стенда должен создать отдельную пустую migrated БД и
передать только её loopback DSN:

```text
ICESLAB_ADDRESS_INVENTORY_TEST_DATABASE_URL=postgres://127.0.0.1:<port>/iceslab_address_inventory_test
```

Фактический Go-тест дополнительно требует схему `postgres` или `postgresql`,
loopback hostname, путь `/iceslab_address_inventory_test`, пустые query и
fragment. БД должна быть отдельной и свежей: тест вставляет только свои node/CA
фикстуры и удаляет их через cleanup. Не использовать production, Unix/remote
socket, DSN из файла или пароль в argv.

Для операторского HTTP-read используется другой отдельный migrated DSN:

```text
PANEL_TEST_DATABASE_URL=postgres://127.0.0.1:<port>/iceslab_panel_test
```

У него тот же loopback/точный путь/пустые query и fragment, плюс явный numeric
port. Не объединять две БД и не подставлять одну вместо другой. Если DSN не
задан или guard не проходит, это `BLOCKED/NOT RUN`, не PASS.

## Воспроизводимые команды

Команды запускают только реальные Go-тесты/CLI из текущего checkout. Они не
запускают node, panel, PostgreSQL, Docker или внешнюю сеть:

```powershell
python -B scripts/ops/test-e4-address-lab.py
python -B scripts/ops/test-e4-rehearsal.py
```

Первый runner обязан показать `PASS TestAddressInventoryContract: exactly one
run/pass, no skip`. Он читает `go test -json`, поэтому один только exit 0 не
засчитывается: отсутствие события, повторный `run/pass`, `skip` или `fail`
делают прогон FAIL. Без `ICESLAB_ADDRESS_INVENTORY_TEST_DATABASE_URL` он
должен завершиться с `BLOCKED T03-T05 ...` и ненулевым кодом. При loopback DSN
он запускает ровно `go test -json -count=1 ./parity -run
^TestAddressInventoryMTLSRead$` из `apps/panel`; два mTLS observer-сервера и
legacy/query refusal проверяются реальным тестом, а Python-моделью не
подменяются. Успех mTLS допускается только после `PASS
TestAddressInventoryMTLSRead: exactly one run/pass, no skip`.

Второй runner сам собирает `./cmd/iceslab-migration-preview` с
`go build -buildvcs=false -mod=readonly`, подаёт JSON через stdin и чистит свой
`TemporaryDirectory`. Он выполняет T27 create/replay/delta и дополнительно
проверяет malformed schema, duplicate owner, redaction/repeatability и
nonzero wave gate. Реестр runner требует, чтобы T25, T27, T28, T29 и T30
выполнились каждый ровно один раз; пустой или дублированный набор — FAIL.
`invoke` запускает только бинарник migration-preview с JSON stdin: успешный
preview не является apply и не переводит клиентов; apply/migrate/worker и
legacy entrypoint не вызываются. Одноразовый каталог создаётся в разрешённом
checkout-root и удаляется после прогона, чтобы Windows sandbox не подменял
проверку ошибкой доступа к системным `%TEMP%`.

Для адресной проверки node без reflectors допустим текущий offline CLI:

```powershell
Push-Location apps/node
go test -count=1 -v ./internal/addressinventory ./internal/server -run 'Address|Inventory'
Pop-Location
```

Для панели без БД — только контрактные и mTLS-guard тесты:

```powershell
Push-Location apps/panel
go test -count=1 -v ./internal/fleet/contract ./parity -run 'AddressInventory|Address'
Pop-Location
```

Перед командами разрешены только offline-настройки toolchain (`GOWORK=off`,
`GOPROXY=off`, `GOSUMDB=off`). Если локального Go/toolchain или модулей нет,
прогон останавливается; скачивание зависимостей, `go run` с сетью и обход
guard запрещены.

## Что остаётся непокрытым

Эти smoke не доказывают реальный NAT/маршрутизацию, kernel interface, внешний
DNS/TLS, живой node/panel process, host firewall, миграцию на стенде или
фактическое сохранение клиентского потока при смене IP. Они также не дают
разрешения на T25 apply. Для такого acceptance нужен отдельный disposable
стенд с двумя изолированными egress, двумя реальными observer-процессами,
мTLS-материалом и независимой проверкой cleanup; до его подготовки результат
остаётся синтетическим/неполным.

## T08B · Выдача личного адреса через mTLS

Из корня репозитория на Linux запустить от обычного пользователя с локальным
архивом Xray 26.3.27. Нужны Go 1.27.3 с заполненным кешем, PostgreSQL 16
и разрешение на создание отдельных пространств имён пользователя, сети и PID.
Условия проверки архива и временной БД те же, что у T08A ниже.

```bash
LOCAL_XRAY_ZIP=/absolute/path/to/Xray-linux-64.zip \
  bash scripts/ops/test-e4-personal-source.sh --bridge
```

1. Стенд регистрирует локальный адрес управления агента до измерения IP.
   Смена адреса после измерения обесценивает ранее собранные доказательства.
2. Панель получает синтетические наблюдения и активную тестовую аренду.
   Администратор назначает её через `PUT /api/product-access/assignments/{id}/personal-source`.
   Конфликт версий, отсутствие `personalSourceV1` и несовместимый обычный вход
   того же пользователя на той же ноде должны дать 409 без изменения версии.
3. Подписка скрывает 443 до подтверждения. Тест вызывает штатное согласование
   напрямую. Панель передаёт команду по mTLS через локальный ретранслятор в
   `/v2/reconcilePersonalSource`. Сервис подписок выдаёт новый VLESS-профиль.
   Каталог стенда используется для тестовых сертификатов, идентификаторов,
   клиентского профиля и сигналов готовности. Адрес источника и команда
   отзыва проходят по mTLS.
4. Локальный HTTP-сервер должен увидеть исходящий адрес `10.77.0.11`.
   После отзыва тот же клиент дважды не достигает сервера. Обычный
   контрольный клиент работает на том же Xray до, во время и после выдачи.
   В подписке остаётся 444 на отдельной ноде.

Ожидаются ровно по одному успешному результату без пропусков для
`TestResolvePersonalSourcePostgres`, `TestE4PersonalDeliveryPostgres` и
`TestLivePersonalDeliveryBridge`. Отдельный тест `TestLivePersonalExpiryDuringPush`
запускает новый экземпляр Xray. Запрос обычного пользователя должен остаться
открытым при повторной выдаче с тем же сроком и при продлении на пять секунд.
Клиент читает вторую часть того же ответа после первоначального срока.
При занятой блокировке применения конфигурации
целевая сторона открытого потока должна увидеть разрыв в течение секунды
после истечения права. Отдельно проверяются последний байт на клиенте
(допуск 250 мс на доставку) и закрытие локального SOCKS (до трёх секунд).
Контрольный пользователь должен восстановить доступ.
Стенд проверяет один персональный слот на
агенте. Период запуска River, оплата, фактический внешний NAT и повторная
продажа после карантина требуют самостоятельных проверок.

## T08A · Персональный источник с тестовым файлом

Это отдельная локальная проверка выделенного исходящего IP на существующем
прямом VLESS Xray. Она не меняет обычную выдачу приватного выхода и не
включает общий Direct. Все решения допуска проходят через настоящий sub и
через проверки `product access` и `personal source`.

До назначения персонального IP сервис `sub` выдаёт в подписке вход
443 и вход 444. После персонального назначения обычный доступ к
443 скрывается. Xray получает сохранённый URI и выбранный исходящий IP из тестового файла.
Локальный HTTP-сервер видит исходящий адрес Xray `10.77.0.11`. Контроль
проверяет, что этот путь не расширяет доступ другим клиентам.

Обмен между PANEL и NODE выполняется только через временный файл передачи.
NODE записывает `transfer.json.applied`. После отзыва PANEL записывает
`transfer.json.withdraw`. Нода вызывает собственный HTTP-обработчик
`/reconcileUser` сначала с ревизией 2. Запоздалая ревизия 1 получает
`409 STALE_REVISION`. Повтор с ревизией 2 принимается.

На Linux запускать только от непривилегированного пользователя из корня
checkout, с локальным Go без сети, `unshare`, `ip`, PostgreSQL 16 и уже
имеющимся Xray ZIP 26.3.27. ZIP передаётся как абсолютный
`LOCAL_XRAY_ZIP`. Программа сверяет закреплённый SHA, собирает исполняемый
файл NODE с `GOWORK=off`, а оба исполняемых файла PANEL с корневым
`GOWORK="$root/go.work"` и `-mod=readonly`. Она поднимает только свой
локальный кластер PG16 и создаёт временные БД сама. DSN не задаётся снаружи и
не содержит параметров запроса.

```bash
cd /path/to/checkout
LOCAL_XRAY_ZIP=/absolute/path/to/Xray-linux-64.zip \
  bash scripts/ops/test-e4-personal-source.sh
```

Программа синхронно ждёт `$TMP/transfer.json` от panel parity, затем запускает
NODE только в новом пространстве имён пользователя и сети с одним `lo` и без
маршрутов по умолчанию. После
проверки изоляции добавляется лишь `10.77.0.11/32`. Три именованных теста
должны дать ровно по одному PASS без SKIP и FAIL. Это
`TestResolvePersonalSourcePostgres`, `TestE4SubscriptionSourcePostgres` и
`TestLivePersonalSourceSubscription`. Между PANEL и NODE нет автоматической
доставки. Проверка не измеряет внешний NAT и не переводит реальную NODE.
Логи и секреты наружу не печатаются. Очистка удаляет только собственный
временный каталог.

## T10 · Общий пул IPv4

### Оператор и хранилище

Сценарий `TestE4SharedPoolOperatorPostgres` использует отдельную пустую базу
`iceslab_product_access_test`. Создайте её в одноразовом локальном кластере
PostgreSQL 16. Укажите в `ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL` URL
на 127.0.0.1 с портом и именем этой БД без параметров запроса. Тест сам
выполняет миграции. Для каждого повторения нужна свежая БД.

```bash
set -euo pipefail
: "${ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL:?missing isolated product access database}"
go test -count=1 -timeout=3m -v ./apps/panel/parity -run '^TestE4SharedPoolOperatorPostgres$'
```

Проверьте явный PASS родителя и `admin_session_and_same_origin` без SKIP.
Резерв требует прямой вход Xray, разрешённый протокол, права на продукт
и группу и актуальное наблюдение адреса. При изменении инвентаря под
блокировкой ожидается 409 без занятого места. Обычная подписка сохраняет
прежний вход до запрета продукта. Резерв сам по себе не выдаёт новых прав.

### Транспорт

Из корня репозитория на Linux запустите от обычного пользователя с локальным
Go, заполненным кэшем модулей и архивом Xray 26.3.27 для Linux amd64.
Укажите абсолютный путь в `LOCAL_XRAY_ZIP`. Скрипт проверяет SHA256 архива и
бинарника, создаёт отдельные пространства имён пользователя, сети и процессов.
Внутри разрешён только loopback. Внешний маршрут не нужен.

```bash
bash scripts/ops/test-e4-shared-source.sh
```

Требуется строка `PASS TestLiveSharedSourceRenderer` и код выхода 0.
Локальный HTTP-сервер проверяет исходный адрес TCP трёх клиентов VLESS.
У двоих один адрес, у третьего другой. После пересборки без первого клиента
два оставшихся подключаются с прежних адресов, а отозванный не достигает
сервера. Это отдельный тест конфигурации и Xray. Он не подтверждает
автоматическую доставку общих назначений, работу внешнего NAT или
непрерывность уже открытых соединений при смене конфигурации.

### T10B · Подтверждение общего адреса

Используйте те же локальные зависимости, что в T08B. Запуск из корня
репозитория создаёт одноразовый PostgreSQL 16 и изолированную сеть.

```bash
: "${LOCAL_XRAY_ZIP:?missing verified local Xray archive}"
export LOCAL_XRAY_ZIP
bash scripts/ops/test-e4-personal-source.sh --shared-bridge
```

Проверьте код выхода 0, `PASS TestE4SharedDeliveryPostgres bridge`
и `PASS: T08 live expiry under push lock`. Для одного синтетического
пользователя проверяются выдача через сервис подписки, команда по mTLS,
локальный исходный адрес Xray и отзыв. Проверка истечения срока запускает
отдельного клиента. При закрытии общего процесса Xray соседние потоки
могут прерваться. Внешний адрес за NAT здесь не измеряется.

### T10C · Перенос с потерянного адреса

Для каждого из тестов `TestE4SharedRecoveryPostgres` и
`TestE4SharedRecoveryBatchPostgres` подготовьте новую пустую БД по правилам
раздела «Оператор и хранилище». Запустите их по отдельности с точным именем.
Проверьте, что каждый тест выполнился без пропуска.

При исчезновении адреса или отключении интерфейса проверьте свежесть
инвентаря и откройте предпросмотр. Расхождение внешних наблюдателей
само по себе не даёт права переместить пользователя. Сверьте список,
старые и новые адреса и количество свободных мест. Подтвердите до 25
переносов. Между партиями выдержите 30 секунд и повторите предпросмотр.
При 409 перечитайте состояние. Для остановки не подтверждайте следующую
партию. Уже записанные перемещения сохраняются. Обычный выход напрямую
не подставляется. Для действующего общего доступа дождитесь новой
квитанции агента до проверки подписки.

## T20 · Проверка прежнего адреса подписки

Для проверки совместимых ссылок используйте T08A без `--bridge`. Понадобится
локальный Caddy 2.11.7. Проверьте его по доверенному источнику и передайте
ожидаемый SHA256 в нижнем регистре. Тест не скачивает программы.

```bash
: "${LOCAL_XRAY_ZIP:?}"
: "${ICESLAB_E4_CADDY_BIN:?}"
: "${ICESLAB_E4_CADDY_SHA256:?}"
export LOCAL_XRAY_ZIP ICESLAB_E4_CADDY_BIN ICESLAB_E4_CADDY_SHA256
bash scripts/ops/test-e4-personal-source.sh
```

Ожидается отдельная строка `PASS: T20 Caddy legacy paths, owners and query handling`.
Если оба параметра Caddy отсутствуют, проходит только T08A. При частичной
настройке, неверном SHA256 или отсутствии именованного результата запуск
завершается ошибкой.

В тесте Caddy принимает HTTP только на loopback. Два синтетических владельца
имеют разные права. Для каждого прежний путь `/{shortUuid}` разрешён лишь
при совпадении владельца и токена. Клиент получает тот же ответ, что на
`/sub/{token}?format=raw&protocols=xray`, без перенаправления. Повтор параметра
формата должен вернуть 400. Несогласованный короткий адрес, прямой путь
к API и путь с дополнительным префиксом должны вернуть 404.

Домен оператора проверяет подтест
`TestE4ProductAccessOperatorReadWrite/subscription_origin_owner_links_and_clear`.
До получения параметров AWG3 каталог закрыт с 503. После подготовки выдача
настроенного HTTPS-домена и возврат к исходному адресу проверяются
по ссылкам двух пользователей и через `/api/auth/status`.

Тест не переносит реальные токены и не устанавливает правила на внешнем
прокси. До переезда нужны проверенная таблица соответствий прежних владельцев,
отдельная проверка TLS и импорт в поддерживаемый клиент. При несовместимых
токенах требуется передача новой ссылки и QR по независимому каналу.

## T17: безопасный переход XHTTP

Эта процедура нужна отдельно от address smoke. Она закрывает случай, когда
`xhttp_preflight.sql` уже даёт ноль строк, но офлайн-агент всё ещё хранит на
диске старую XHTTP-конфигурацию (`tcpUserTimeout=15000`) и не переживёт cold
start.

1. Зафиксировать текущую revision профиля и список его bindings, сохранив
   старую revision как rollback-точку. Выполнить только read-only preflight:

   ```text
   psql -X -v ON_ERROR_STOP=1 -f apps/panel/internal/catalog/xhttp_preflight.sql
   ```

   SQL проверяет профили и привязки, включая отключённые. Если в
   `binding.overrides` нет ключа параметра TCP, привязка наследует значение
   из профиля. Явный `null` для этого ключа очищает параметр. В таком случае
   агент подставляет значение по умолчанию для XHTTP. Так обрабатывают
   параметры и `profileinput.XHTTPIssue`, и `xhttp_preflight.sql`.
   Даже если запрос вернул ноль строк, нужно проверить, что каждая нода,
   которая была офлайн, получила исправленную конфигурацию и записала её на диск.

2. До восстановления ревизии проверьте итоговые настройки каждой привязки.
   Исправьте несовместимые значения через панель. Для профиля используйте
   `PUT /api/profiles/{id}`, для привязки — `PUT /api/bindings/{id}`.
   После изменения перечитайте профиль и привязки. В итоговой серверной
   конфигурации XHTTP/splithttp должны быть `tcpUserTimeout=120000`,
   `tcpKeepAliveIdle=120` и `tcpKeepAliveInterval=30`.

   Если текущий транспорт — `raw`, а в привязке осталось
   `tcpUserTimeout=15000`, восстановление совместимой ревизии XHTTP
   вернёт **400** `VALIDATION_ERROR`. Проверка `hostcreate.CheckXHTTP`
   в `hostcreate/gates.go` укажет поле в `overrides`. Сначала исправьте
   привязку. Отказ **409** `PROFILE_REVISION_INCOMPATIBLE` означает,
   что несовместима сама целевая ревизия. Не обходите проверку правкой
   SQL или файла Xray на ноде.

3. До перехода следующей ноды применить revision на текущей ноде штатным
   panel/node pipeline и дождаться успешного ACK. Затем сделать bounded cold
   start штатного Xray supervisor’а. Проверка должна проходить приватно по
   структурированным полям сгенерированного server config: для каждого
   XHTTP/splithttp inbound подтвердить три exact sockopt и успешный health/start.
   Не печатать JSON-конфиг, пути ключей, Reality key, user data или значения
   секретов; наружу выдавать только обезличенный PASS/FAIL с node ID.

   Техническая граница этого шага в node — `Adapter.ApplyInbound`, затем
   `Adapter.Start`; полный render вызывает `validateXHTTPSockopt` и отклоняет
   missing/wrong/zero значения до запуска. Поэтому старый `15000` на диске не
   считается исправленным только потому, что SQL preflight пуст.

4. Только после cold-start PASS на всех затронутых nodes разрешать дальнейшую
   раскатку. При любом timeout, старом значении, invalid render или failed
   health немедленно остановить wave и не переводить следующую node. Сохранить
   прежнюю revision и состояние до попытки; не пытаться чинить файл Xray вручную.

5. После исправления overrides, непосредственно перед rollback ещё раз
   перечитать текущую revision и все effective bindings, удостовериться в
   отсутствии конкурирующей правки и только затем использовать штатный panel
   history API к заранее проверенной совместимой revision:

   ```text
   POST /api/profiles/{id}/revisions/{revision}/restore
   {"expectedCurrentRevision": <current-revision>}
   ```

   Если выбранная старая revision содержит `tcpUserTimeout=15000` или другой
   старый XHTTP sockopt, restore обязан вернуть HTTP **409** с
   `PROFILE_REVISION_INCOMPATIBLE`; это проверяется в
   `profilehistory.restoreInput` и `TestXHTTPInheritedAndRestoredOptionsRefusedBeforeEffects`.
   Такой restore не считать rollback и не пытаться обходить отказ.

   После успешного CAS-restore совместимой revision повторно перечитать
   revision и effective bindings, затем отправить restored profile на уже
   затронутые nodes через panel pipeline и пройти тот же cold-start/health
   check. Restore профиля не восстанавливает отдельные
   `profile_node_bindings.overrides`, поэтому их проверка и исправление должны
   быть завершены до CAS-restore; любое вновь обнаруженное старое значение
   означает остановку wave, а не пост-фактум исправление и не успешный rollback.

   Если совместимой исторической revision нет, старую revision не поднимать:
   оставить wave остановленной с `rollback required`, сохранить текущий
   подтверждённый снимок и попросить владельца панели создать новую
   совместимую revision с exact sockopt, исправить все binding overrides и
   повторить per-node apply/cold-start. Это резервный план через панель, а не
   SQL update, ручная запись Xray-файла или запуск legacy writers. При отказе
   restore, исправления binding или хотя бы одной проверки не расходовать
   новую попытку и не продолжать раскатку.

Фактические offline проверки контракта: `TestXHTTPFinalServerConfig` проверяет
apply и restart, `TestXHTTPRejectsInvalidPublication` проверяет отказ без
подмены рабочего состояния, а `TestXHTTPExplicitZeroAndTransportAliases`
проверяет zero и оба имени транспорта. Panel-side guards покрыты
`TestXHTTPCreateAndEditRejectExplicitMismatch`,
`TestXHTTPBindingEffectiveOptions`, `TestXHTTPHostRefusesInvalidProfile` и
`TestXHTTPInheritedAndRestoredOptionsRefusedBeforeEffects`. Эти тесты не
заменяют cold start каждой реальной node.

### Точные T17 smoke

Оба следующих теста уже выполнены ARCH с PASS без SKIP. Для воспроизведения
собирать и запускать только именованный тест, не `./...`:

```bash
cd apps/node
GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off \
  go test -mod=readonly -count=1 -v ./internal/server \
  -run '^TestXHTTPRestoreRejectsLegacyTimeoutUntilCorrectedPush$' \
  -timeout=45s
```

Этот тест сначала подаёт синтетический legacy push с `15000`, убеждается, что
restore его не принимает и не публикует файл, затем принимает только
исправленный push и проверяет свежий render после следующего boot. Это не
разрешает использовать старый файл на настоящей node.

Live-тест запускается только opt-in в отдельном disposable Linux user/net
namespace. Нужен уже имеющийся локальный ZIP Xray 26.3.27; download/curl,
registry и внешний DNS запрещены. SHA ZIP закреплён тем же CI asset:

```text
Xray-linux-64.zip
sha256: 23cd9af937744d97776ee35ecad4972cf4b2109d1e0fe6be9930467608f7c8ae
```

Перед блоком задайте `LOCAL_XRAY_ZIP` как существующий локальный абсолютный путь
к ZIP; это не URL и не значение из production. Проверка binary выполняется из
bytes ZIP до запуска. Блок запускается из корня checkout и сам явно переходит в
`apps/node`:

```bash
set -euo pipefail
test "$(id -u)" != 0                 # launcher не root на хосте
: "${LOCAL_XRAY_ZIP:?set LOCAL_XRAY_ZIP to an existing local Xray-linux-64.zip}"
case "$LOCAL_XRAY_ZIP" in
  /*) ;;
  *) printf '%s\n' 'LOCAL_XRAY_ZIP must be an absolute path' >&2; exit 2 ;;
esac
xray_zip=$LOCAL_XRAY_ZIP
test -f "$xray_zip"
test "$(sha256sum "$xray_zip" | awk '{print $1}')" = \
  23cd9af937744d97776ee35ecad4972cf4b2109d1e0fe6be9930467608f7c8ae
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
cd apps/node
zip_binary_sha=$(
  python3 -I - "$xray_zip" "$tmp/xray" <<'PY'
import hashlib
import pathlib
import sys
import zipfile

archive, output = map(pathlib.Path, sys.argv[1:])
with zipfile.ZipFile(archive) as zf:
    info = zf.getinfo("xray")
    if info.is_dir() or info.filename != "xray":
        raise SystemExit("ZIP member xray is not a regular file")
    data = zf.read(info)
output.write_bytes(data)
print(hashlib.sha256(data).hexdigest())
PY
)
chmod 0755 "$tmp/xray"
test -x "$tmp/xray"
test "$(sha256sum "$tmp/xray" | awk '{print $1}')" = "$zip_binary_sha"

GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off CGO_ENABLED=0 \
  go test -mod=readonly -c -o "$tmp/xhttp-live.test" ./internal/core/xray

parent_user=$(readlink /proc/self/ns/user)
parent_net=$(readlink /proc/self/ns/net)
test -n "$parent_user" -a -n "$parent_net"
unshare --user --map-root-user --net --fork --kill-child \
  bash -eu -s -- "$parent_user" "$parent_net" "$tmp/xhttp-live.test" \
  "$tmp/xray" "$zip_binary_sha" <<'INNER'
parent_user=$1 parent_net=$2 test_bin=$3 xray_bin=$4 xray_sha=$5
active_user=$(readlink /proc/self/ns/user)
active_net=$(readlink /proc/self/ns/net)
test "$active_user" != "$parent_user" -a "$active_net" != "$parent_net"
test "$(id -u)" = 0
set -- $(cat /proc/self/uid_map)
test "$#" = 3 -a "$1" = 0 -a "$2" != 0 -a "$3" = 1
test "$(ip -o link show | awk -F': ' '{print $2}' | sed 's/@.*//' | sort | paste -sd, -)" = lo
test -z "$(ip -4 route show default)"
test -z "$(ip -6 route show default)"
ip link set lo up                 # only after all isolation checks above
export ICESLAB_XHTTP_LIVE=1
export ICESLAB_XHTTP_PARENT_USER_NS="$parent_user"
export ICESLAB_XHTTP_PARENT_NET_NS="$parent_net"
export XRAY_BIN="$xray_bin"
export ICESLAB_XHTTP_XRAY_SHA256="$xray_sha"
exec "$test_bin" -test.v \
  -test.run '^TestLiveXHTTPKeepsWorkingAfterRefusedSocketOptions$' \
  -test.timeout=45s
INNER
```

Любой отказ `unshare`, namespace-ID, UID map, интерфейса, default route,
архивного SHA или binary SHA — BLOCKED/FAIL, не SKIP и не PASS. Этот запуск не
делает `sudo`, не грузит модули, не создаёт host firewall/routes и не запускает
полный пакет тестов. `TestLiveXHTTPKeepsWorkingAfterRefusedSocketOptions`
сам проверяет marker через loopback XHTTP/REALITY, затем отвергает три плохих
sockopt, убеждается, что PID/config не изменились и marker остаётся доступен;
секреты и полный конфиг наружу не печатаются.

### Alias-проверка subscription

Отдельно, на одноразовой уже migrated PG16 с loopback-only DSN, без запуска
служб из этой инструкции:

```bash
cd apps/panel
PANEL_TEST_DATABASE_URL='postgres://127.0.0.1:<port>/iceslab_panel_test' \
GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off \
  go test -mod=readonly -count=1 -v ./internal/delivery/snapshot \
  -run '^TestXHTTPBindingAliasesReachSubscription$' -timeout=45s
```

Ожидается один PASS без SKIP. Тест проверяет четыре alias-формы
`xhttp/splithttp` в projection и raw/plain/mihomo/stash/xrayjson subscription;
DSN должен быть только локальным, база — отдельной и очищаемой владельцем
стенда. Этот alias-тест не заменяет live cold-start Xray.

### T10C, T11–T12 и T21–T23 · Дополнительная проверка

Из корня checkout на Linux запустите от обычного пользователя

```bash
bash scripts/ops/test-e4-extra.sh
```

Нужны PostgreSQL 16 с pg_virtualenv и createdb, Python 3 с libseccomp.so.2,
совместимый локальный Go и уже заполненный кэш модулей. Скрипт создаёт
два отдельных временных кластера на loopback. Подключения к действующей
панели не нужны. Дождитесь кода 0 и семи строк PASS для верхнеуровневых тестов.

* При восстановлении общего IP оператор просматривает 75 переносов и подтверждает
  25. Тест сверяет версии прав всех 75 пользователей. Повтор до срока получает
  409. Вторая партия выполняется после наступления срока по часам PostgreSQL.
* Для GRE проверяются три сценария конкуренции двух заявок, в том числе при замене
  обоих узлов одной пары. Для журнала выполняется восстановление через River.
  Доставка пользовательских пакетов проверяется отдельно.
* Для IP проверяются версия, история, отсутствие прав у анонимного клиента,
  отказ для постороннего Origin, откат при сбое аудита и неизменность выдачи.
  Шесть запусков на Linux используют только примеры из `scripts/ops/e4-checks`
  с синтетическим вводом. Seccomp запрещает работу с сетью, открытие файлов
  и запуск процессов после загрузки доверенной обвязки. Не используйте этот
  тестовый запускатель для произвольных файлов.

### T11 и T13 · Лаборатория нативного GRE

Используйте одноразовую Linux-машину с доступным `ip_gre`, правом непривилегированного
пользователя на создание изолированных пространств имён и сетевыми инструментами.
Запускайте от обычного пользователя. Сценарии не загружают модуль на рабочем хосте.

```bash
bash scripts/ops/test-e4-native-gre.sh
bash scripts/ops/test-e4-native-gre-idle.sh --long
```

Код 77 означает, что стенд недоступен. Учитывайте результат только при коде 0.
Длинная проверка по умолчанию занимает минимум 600 секунд с интервалом 60 секунд.
Стенд самостоятельно настраивает маршруты в изолированной сети. Это проверка
сетевой схемы. Для приёмки продукта дополнительно нужен прогон через панель и
два агента с проверкой выхода, отзыва и отсутствия прямого обхода.
