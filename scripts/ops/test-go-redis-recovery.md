# Redis 7 RDB/AOF recovery smoke

Локальная проверка Go-17 от 2026-12-15. Доступен уже установленный образ
`redis:7-alpine`; pull не выполнялся. Все контейнеры запускались с
`--network none`, без `-p` и без подключения к существующим volumes. Имена
ниже должны быть уникальными для запуска.

## Воспроизводимая последовательность

В PowerShell задайте уникальные имена и удалите их в `finally` даже при ошибке:

```powershell
$tag = "iceqa-go17-$([guid]::NewGuid().ToString('N').Substring(0,12))"
$srcVol = "$tag-src"
$rdbVol = "$tag-rdb"
$src = "$tag-src"
$rdb = "$tag-rdb"
$aof = "$tag-aof"
docker image inspect redis:7-alpine --format '{{.Id}}'
docker volume create $srcVol
docker volume create $rdbVol
```

1. Запустите исходный Redis только на Unix socket и положите синтетические
   данные:

```powershell
docker run -d --network none --name $src -v "${srcVol}:/data" redis:7-alpine `
  redis-server --dir /data --dbfilename dump.rdb --appendonly no `
  --unixsocket /tmp/redis.sock --unixsocketperm 700 --port 0
docker exec $src redis-cli -s /tmp/redis.sock SET scalar go17-scalar
docker exec $src redis-cli -s /tmp/redis.sock SET ttl go17-ttl
docker exec $src redis-cli -s /tmp/redis.sock EXPIRE ttl 120
docker exec $src redis-cli -s /tmp/redis.sock RPUSH ordered first second third
docker exec $src redis-cli -s /tmp/redis.sock SAVE
docker run --rm --network none -v "${srcVol}:/data:ro" redis:7-alpine `
  redis-check-rdb /data/dump.rdb
```

2. Скопируйте только RDB в новый volume, запустите чистый Redis с
   `appendonly no` и проверьте `GET scalar`, `TTL ttl > 0` и
   `LINDEX ordered 0/1/2` как `first/second/third`:

```powershell
docker rm -f $src
docker run --rm --network none -v "${srcVol}:/src:ro" -v "${rdbVol}:/dst" `
  redis:7-alpine sh -ec 'cp /src/dump.rdb /dst/dump.rdb && chown 999:999 /dst/dump.rdb && redis-check-rdb /dst/dump.rdb'
docker run -d --network none --name $rdb -v "${rdbVol}:/data" redis:7-alpine `
  redis-server --dir /data --dbfilename dump.rdb --appendonly no `
  --unixsocket /tmp/redis.sock --unixsocketperm 700 --port 0
docker exec $rdb redis-cli -s /tmp/redis.sock GET scalar
docker exec $rdb redis-cli -s /tmp/redis.sock TTL ttl
docker exec $rdb redis-cli -s /tmp/redis.sock LINDEX ordered 0
docker exec $rdb redis-cli -s /tmp/redis.sock LINDEX ordered 1
docker exec $rdb redis-cli -s /tmp/redis.sock LINDEX ordered 2
```

3. На уже загруженном RDB включите AOF штатно, дождитесь manifest и
   убедитесь, что marker записан в AOF:

```powershell
docker exec $rdb redis-cli -s /tmp/redis.sock CONFIG SET appendonly yes
docker exec $rdb redis-cli -s /tmp/redis.sock SET aof-marker go17-aof
docker exec $rdb redis-cli -s /tmp/redis.sock BGREWRITEAOF
docker exec $rdb sh -ec 'test -s /data/appendonlydir/appendonly.aof.manifest'
docker exec $rdb redis-cli -s /tmp/redis.sock CONFIG GET appendonly
```

4. Для доказательства именно AOF-load, а не повторной загрузки RDB, удалите
   этот контейнер и создайте новый на том же изолированном volume с исходным
   аргументом `--appendonly yes`. Все проверки выполняются после старта нового
   контейнера:

```powershell
docker rm -f $rdb
docker run -d --network none --name $aof -v "${rdbVol}:/data" redis:7-alpine `
  redis-server --dir /data --dbfilename dump.rdb --appendonly yes `
  --unixsocket /tmp/redis.sock --unixsocketperm 700 --port 0
docker exec $aof redis-cli -s /tmp/redis.sock CONFIG GET appendonly
docker exec $aof redis-cli -s /tmp/redis.sock GET scalar
docker exec $aof redis-cli -s /tmp/redis.sock TTL ttl
docker exec $aof redis-cli -s /tmp/redis.sock GET aof-marker
docker exec $aof redis-cli -s /tmp/redis.sock LINDEX ordered 0
docker exec $aof redis-cli -s /tmp/redis.sock LINDEX ordered 1
docker exec $aof redis-cli -s /tmp/redis.sock LINDEX ordered 2
```

Зачёт полного сценария возможен только если новый `$aof` сообщает
`appendonly=yes`, marker присутствует, `TTL ttl > 0`, а три `LINDEX` сохраняют
порядок `first/second/third`. Сам по себе `docker restart $rdb` после
`CONFIG SET` и совпадение данных не являются доказательством AOF-load.

Завершение и cleanup:

```powershell
docker rm -f $src $rdb $aof 2>$null
docker volume rm $srcVol $rdbVol 2>$null
```

Ранее подтверждённая граница: `PASS Redis 7 RDB restore, RDB-only validation,
live AOF enable, restart, TTL and list order`. Она не закрывает новый критерий
отдельного `$aof`-контейнера; до такого прогона результат нельзя выдавать за
доказательство восстановления из AOF.

## Граница проверки

Это smoke только синтетического Redis 7. RDB-only шаг подтверждает целостность
RDB и загрузку в новый Redis; отдельный `$aof`-контейнер с
`--appendonly yes` нужен для подтверждения загрузки из AOF. Проверка не
является Compose rollback и не проверяет `deploy-go.sh`, production
credentials/ACL, реальные volumes, backup encryption, сетевой proxy,
PostgreSQL или совместимость приложения.
