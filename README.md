# statsservice

Агент статистики ноды на Go. Раз в `INTERVAL` (по умолчанию 1с) собирает метрики хоста и Remnawave-ноды и отдаёт один JSON-снапшот по **WebSocket** и/или в **Redis**.

## Что собирается

| Блок | Источник | Поля |
|---|---|---|
| `cpu` | `/proc/stat`, `/proc/loadavg` | usage, user/system/iowait/irq/softirq, **steal**, per-core, load avg |
| `memory` | `/proc/meminfo` | total/used/free/available, buffers/cache, swap |
| `disks` | `statfs` по `DISK_PATHS` | total / **used** / **free**, inodes |
| `network` | `/proc/net/dev` | байты/пакеты/ошибки/дропы и **скорость** (B/s, pps) по интерфейсам + total |
| `peers` | AF_PACKET-сниффер + `/proc/net/tcp*` | по каждому **IP клиента**: трафик rx/tx, **скорость**, pps, кол-во TCP-соединений, пользователи remnanode |
| `processes` | `/proc/<pid>/stat` | топ по CPU и по памяти: **CPU %**, **RSS**, потоки, контейнер |
| `remnanode` | Docker API, Xray gRPC, access log | состояние контейнера (CPU/RAM/health/рестарты), пользователи с трафиком, скоростью и **их IP** |

### Трафик по IP

Сниффер открывает `AF_PACKET` сокеты (по `SNIFFER_WORKERS` на интерфейс, балансировка через `PACKET_FANOUT`), читает только первые 128 байт каждого пакета и берёт полную длину через `MSG_TRUNC`, поэтому нагрузка небольшая. Считаются **только пакеты на слушающие порты ноды** (TCP LISTEN / UDP) — исходящие соединения Xray к сайтам не попадают в статистику, остаются только подключающиеся к серверу клиенты. IP без активности дольше `PEER_TTL` удаляются.

Если сниффер выключен или нет `CAP_NET_RAW`, `peers` строится только по числу TCP-соединений (`source: "connections"`).

## Интеграция с remnanode

remnanode — отдельный контейнер (Xray + API для панели). statsservice работает с ним тремя способами:

1. **Docker API** (`/var/run/docker.sock`) — статус, health, uptime, рестарты, CPU/RAM контейнера `REMNANODE_CONTAINER`. Опционально `POST /api/v1/remnanode/restart` (`REMNANODE_ALLOW_CONTROL=true`).
2. **Xray StatsService gRPC** (`XRAY_API_ADDR`, у remnanode Xray API слушает `127.0.0.1`, по умолчанию порт `61000`) — трафик пользователей (`user>>>…>>>traffic`) и список онлайн-IP (`GetAllOnlineUsers` + `GetStatsOnlineIpList`). Проверить порт: `ss -ltnp | grep xray`.
3. **Access log Xray** (`XRAY_ACCESS_LOG`) — строки `from IP:port accepted … email: user` дают связку пользователь ↔ IP даже без online-статистики.

Сопоставление: IP из Xray/лога сшивается с данными сниффера — у каждого пира появляется `users`, у каждого пользователя — `ips[]` с трафиком и скоростью по каждому IP.

Чтобы всё это заработало, в **профиле конфигурации Xray в панели Remnawave** нужно:

```jsonc
{
  "log": { "access": "/var/log/remnanode/access.log", "loglevel": "warning" },
  "policy": {
    "levels": { "0": { "statsUserUplink": true, "statsUserDownlink": true, "statsUserOnline": true } }
  }
}
```

и в `docker-compose.yml` remnanode пробросить папку логов: `- /var/log/remnanode:/var/log/remnanode`.

> Панель Remnawave забирает счётчики Xray с `reset=true`, поэтому сырые значения постоянно обнуляются. statsservice это учитывает: `uplink`/`downlink` у пользователя — накопленный трафик **с момента старта statsservice**, `*_bps` — текущая скорость.

## Запуск

Готовый образ (amd64 и arm64) собирает GitHub Actions при пуше в `main` и кладёт в `ghcr.io/axetuz/statsservice`, поэтому на сервере ничего компилировать не нужно:

```bash
cp .env.example .env   # поменяйте NODE_ID и AUTH_TOKEN
docker compose pull
docker compose up -d
# вместе с локальным Redis:
docker compose --profile redis up -d
# обновление:
docker compose pull && docker compose up -d
```

Если репозиторий приватный, пакет в GHCR тоже приватный: на сервере один раз `docker login ghcr.io` (логин GitHub + PAT с правом `read:packages`). Другой образ можно задать через `STATSSERVICE_IMAGE`.

Собрать на самом сервере тоже можно: `docker compose up -d --build`. Dockerfile по умолчанию собирает в экономном режиме (один пакет за раз, `GOGC=50`), а кэш модулей и сборки сохраняется между сборками, так что пересборка компилирует только изменённое. Пик памяти при этом около 0,9 ГБ вместо ~2,6 ГБ (самый тяжёлый пакет, go-redis, компилируется один): на VPS с 512 МБ–1 ГБ всё равно добавьте swap (`fallocate -l 2G /swapfile && chmod 600 /swapfile && mkswap /swapfile && swapon /swapfile`). На мощной машине ограничения можно снять: `docker compose build --build-arg BUILD_JOBS=4 --build-arg BUILD_GOGC=100`.

Контейнеру нужны `network_mode: host`, `pid: host`, `cap_add: NET_RAW, NET_ADMIN` и тома из `docker-compose.yml`. Монтирование `docker.sock` даёт полный доступ к Docker, даже с `:ro` — если это неприемлемо, уберите том, блок `container` просто пропадёт.

## Получение данных

**WebSocket** — сразу после подключения приходит последний снапшот, далее по одному на интервал. Медленные клиенты пропускают промежуточные снапшоты и не тормозят остальных; включено permessage-deflate.

```bash
websocat "ws://NODE:8777/ws?token=change-me"
# с TLS_CERT_FILE/TLS_KEY_FILE: wss://NODE:8777/ws
```

**Redis**

| Команда | Ключ |
|---|---|
| `SUBSCRIBE` | `nodestats:<NODE_ID>` — каждый снапшот |
| `GET` | `nodestats:<NODE_ID>:latest` — последний (TTL `REDIS_LATEST_TTL`) |
| `XRANGE` | `nodestats:<NODE_ID>:stream` — история, если `REDIS_STREAM_MAXLEN > 0` |

Несколько нод на один Redis: `PSUBSCRIBE nodestats:*`.

**HTTP**: `GET /api/v1/snapshot` (последний снапшот), `GET /healthz`.

## Формат (сокращённо)

```json
{
  "node_id": "node-de-1", "ts": 1761771234000, "interval_ms": 1000,
  "cpu": { "cores": 4, "usage": 37.5, "steal": 2.1, "iowait": 0.3, "per_core": [40.1, 35.2, 38, 36.7], "load1": 1.2 },
  "memory": { "total": 8221065216, "used": 3120000000, "used_percent": 37.95 },
  "disks": [{ "path": "/", "total": 80000000000, "used": 21000000000, "free": 55000000000, "used_percent": 27.6 }],
  "network": { "total": { "rx_bps": 12500000, "tx_bps": 13100000 }, "interfaces": [ ... ] },
  "peers": {
    "source": "sniffer", "count": 214,
    "list": [{ "ip": "203.0.113.7", "rx_bytes": 1048576, "tx_bytes": 52428800, "rx_bps": 21000, "tx_bps": 950000,
               "connections": 6, "users": ["alice"] }]
  },
  "processes": [{ "pid": 1234, "name": "xray", "container": "remnanode", "cpu": 85.3, "cpu_norm": 21.3, "rss": 210763776 }],
  "remnanode": {
    "container": { "name": "remnanode", "state": "running", "cpu": 80.1, "mem_usage": 230000000, "restart_count": 0 },
    "xray": { "api_available": true, "online_users": 37,
      "users": [{ "user": "alice", "online": true, "uplink": 1048576, "downlink": 52428800, "downlink_bps": 950000,
                  "ips": [{ "ip": "203.0.113.7", "source": "xray", "tx_bps": 950000 }] }] }
  }
}
```

Байты — в байтах, скорости — байт/с (`*_bps`), проценты — 0..100. `cpu` у процесса — % одного ядра (может быть > 100), `cpu_norm` — % всех ядер. При ошибке отдельного коллектора снапшот всё равно отправляется, причина — в `errors`.

## Ограничения

- `rx_pps`/`tx_pps` по IP занижены при GRO/TSO (ядро склеивает пакеты); байты считаются точно.
- Если клиенты ходят через CDN/реверс-прокси, сниффер и Xray видят IP прокси, а не клиента.
- REST API самой remnanode не используется: он закрыт JWT, который подписывает панель.

## Разработка

```bash
go test ./...
GOOS=linux go build ./cmd/statsservice
```
