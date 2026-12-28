# Система аналитики личных трат

Автор: Андрей Зеленцов. Итоговый проект дисциплины по выбору «Язык Go»; часть по нереляционным базам данных (Redis) - в разделе [Redis](#redis-экзамен-нереляционные-базы-данных). Репозиторий: golang-study-ms.

Сервис учёта личных финансов из трёх Go-сервисов. Траты и бюджеты по категориям, отчёт за период
с процентом использования бюджета, пакетный импорт, импорт и экспорт CSV, регистрация и вход по JWT, Google-таблица как клиент API.

| Сервис    | Что делает |
|-----------|------------|
| `gateway` | HTTP API на chi (`:8080`): REST-эндпоинты, проверка JWT, Swagger UI. С PostgreSQL и Redis сам не работает: данные идут в ledger, регистрация и вход - в auth, оба по gRPC. |
| `ledger`  | gRPC-сервис `ledger.v1.LedgerService` (`:50051`): транзакции и бюджеты с проверкой лимита, конкурентный отчёт, импорт пулом воркеров, CSV. PostgreSQL и кеш отчётов в Redis (ключи с ревизией пользователя; кеш списка бюджетов есть, но выключен по умолчанию, `LEDGER_CACHE_BUDGETS=on`), метрики кеша на `:9090`. |
| `auth`    | gRPC-сервис `auth.v1.AuthService` (`:50052`): регистрация, вход, выдача и проверка JWT (HS256). Пользователи в PostgreSQL, пароли - bcrypt. |

Каждый сервис - отдельный Go-модуль. `gateway` подключает `ledger` и `auth` через `replace => ../ledger` и `replace => ../auth` в `gateway/go.mod`,
`go.work` не нужен. Подробности: [ledger/README.md](ledger/README.md), [gateway/README.md](gateway/README.md), [auth/README.md](auth/README.md).

## Архитектура

```
  Google Sheets (Apps Script)      curl / Swagger UI / браузер
              │ HTTPS (туннель)             │ HTTP
              └──────────────┬──────────────┘
                             ▼
                ┌──────────────────────────┐   JWT проверяется на месте (auth/token, общий JWT_SECRET)
                │ gateway  :8080 (HTTP)    │   /ping, /ready, /swagger/, /api/auth/*, /api/* (Bearer)
                └──────┬────────────┬──────┘
               gRPC    │            │    gRPC
   ledger.v1.LedgerService          auth.v1.AuthService
                       ▼            ▼
        ┌──────────────────┐   ┌──────────────────┐
        │ ledger  :50051   │   │ auth  :50052     │
        └───┬──────────┬───┘   └────────┬─────────┘
            │          │                │
            ▼          ▼                ▼
        ┌───────┐  ┌──────────────────────────────┐
        │ Redis │  │ PostgreSQL, база cashapp     │
        │ кеш   │  │ budgets, expenses (ledger)   │
        │       │  │ user_revisions (ledger)      │
        └───────┘  │ users (auth)                 │
                   └──────────────────────────────┘
```

- HTTP-слой gateway работает с интерфейсом `ledger.Service`. В стенде его реализует gRPC-клиент `ledgerclient.New(conn)`, в тестах - сервис в памяти
  `ledgertest.NewInMemory()`. Клиент возвращает те же доменные ошибки (`ledger.ErrBudgetExceeded`, `*ledger.ValidationError`, `context.DeadlineExceeded`),
  поэтому все HTTP-эндпоинты проксируются в ledger без изменений в handlers, а ошибки gRPC переводятся в HTTP-коды:
  `INVALID_ARGUMENT` - 400, `FAILED_PRECONDITION` - 409, `DEADLINE_EXCEEDED`/`CANCELED` - 504, `UNAVAILABLE` - 503, остальное (в том числе
  `RESOURCE_EXHAUSTED` - ответ ledger больше 64 MiB) - 500.
- Регистрация и вход - вызовы `auth.v1.AuthService`. Выданный JWT gateway проверяет сам пакетом `auth/token` тем же `JWT_SECRET`, без похода в auth на каждый запрос.
  Id пользователя из токена gateway передаёт в каждый вызов ledger: данные разных пользователей изолированы ([Изоляция пользователей](#изоляция-пользователей)).
- Ledger и auth работают с одной базой `cashapp` и применяют свои миграции при старте (`-migrate`): у ledger таблица версий goose `goose_db_version`,
  у auth - `auth_goose_db_version`.
- Внутри ledger и auth - слои domain, repository, service, app и транспорт grpcserver; направление зависимостей проверяют arch-тесты (`*/arch_test.go`).

## Структура

```
docker-compose.yml             стенд: db, redis, ledger, auth, gateway
.env.example                   секрет JWT, учётные данные БД, порты, таймаут; скопировать в .env (или make env)
.dockerignore                  что не попадает в контекст сборки (в том числе .env)
Makefile                       build, test, cover, migrate-up/down, compose-up/down, logs, proto, smoke, env
proto/ledger/v1/ledger.proto   gRPC-контракт ledger (ДЗ 12: proto в корне репозитория)
proto/auth/v1/auth.proto       gRPC-контракт auth
scripts/gen-proto.sh           генерация Go-кода из proto (в контейнере golang:1.26, protoc локально не нужен)
scripts/compose-smoke.sh       проверка стенда compose от сборки до graceful shutdown
.github/workflows/ci.yml       CI (GitHub Actions): gofmt, vet, тесты с PostgreSQL и Redis в строгом режиме, -race для ledger, отдельная job со смоуком
docs/demo.md                   демо-сценарий: таблица -> API -> отчёт с анализом трат
hw1/                           ДЗ 1: отдельный модуль, имя пользователя из env, аргументы CLI, runtime.Version()
sheets/                        Google Sheets: Apps Script (Code.gs), манифест, примеры CSV (examples/)
ledger/
  ledger.go                    публичный контракт: алиасы типов, интерфейс Service, ошибки, константы, CheckValid, LoadBudgets
  ledgerapp/                   фабрики New и Open (PostgreSQL + Redis; Open ещё отдаёт обработчик метрик), Migrate, NewInMemory (отдельно, чтобы gateway не тянул драйверы БД)
  ledgertest/                  сервис в памяти для тестов gateway (без БД и Redis в зависимостях)
  api/ledgerv1/                сгенерированный код ledger.proto (go_package не менялся)
  ledgerclient/                публичный gRPC-клиент: ledger.Service поверх ledger.v1 (им пользуется gateway)
  internal/domain/             сущности, валидация, Money, ошибки, интерфейсы репозиториев, импорт и формат CSV
  internal/service/            бизнес-логика: правило бюджета, конкурентный отчёт, пул импорта, CSV, кеш-декоратор
  internal/repository/         pg (PostgreSQL), memory (в памяти), repotest (общий контракт-тест)
  internal/grpcserver/         LedgerService: перевод ошибок в коды gRPC, частичная сводка импорта, health, reflection
  internal/grpcconv/           доменные типы <-> сообщения ledger.v1 (общий для сервера и клиента)
  internal/app/                сборка: окружение, PostgreSQL, Redis, миграции
  internal/{db,cache,testdb}/  pgx, go-redis, хелперы интеграционных тестов
  internal/metrics/            счётчики кеша на prometheus/client_golang (свой Registry), обработчик GET /metrics
  internal/{loglevel,redistest}/ разбор LOG_LEVEL; общий замок и база для тестов на настоящем Redis
  migrations/                  SQL-миграции goose (00001 budgets, 00002 expenses, 00003 user_id, 00004 amount > 0, 00005 user_revisions), встроены в бинарь (embed)
  cmd/ledger/                  gRPC-сервер ledger (-migrate) и HTTP-сервер метрик (LEDGER_METRICS_ADDR)
  cmd/healthcheck/             проверка grpc.health.v1 для healthcheck контейнеров ledger и auth
  cmd/loadbench/               нагрузка на ledger и замер гистограмм кеша (раздел Redis, «Измерение»)
  cmd/demo/                    демо-программа ранних ДЗ (работает с базой напрямую, без gRPC; бюджеты - LoadBudgets из budgets.json)
  Dockerfile
auth/
  api/authv1/                  сгенерированный код auth.proto
  token/                       публичный пакет: выпуск и проверка JWT (им проверяет токены gateway)
  internal/                    domain, service, repository, grpcserver, app, db, testdb
  migrations/                  миграция таблицы users (таблица версий auth_goose_db_version)
  cmd/auth/                    gRPC-сервер auth (-migrate)
  Dockerfile
gateway/
  main.go, grpcconn.go         конфигурация из env, gRPC-клиенты ledger и auth, HTTP-сервер, graceful shutdown
  api/                         openapi.yaml, встроенная статика Swagger UI (swagger-ui-dist, без CDN)
  internal/api/                роутер, handlers, DTO, middleware (логирование, Content-Type, recover, таймаут, JWT), auth, bulk, CSV, /ready, Swagger
  README_DEPLOY.md             развертывание на VM и временный публичный адрес
  Dockerfile
```

## Быстрый старт (Docker Compose)

Нужны Docker и Docker Compose. Команды выполняются из корня репозитория.

```sh
make env                     # .env из .env.example со случайными JWT_SECRET и POSTGRES_PASSWORD (без make: cp .env.example .env и свой JWT_SECRET: openssl rand -hex 32)
docker compose up -d --build # то же: make compose-up
docker compose ps            # db, redis, ledger, auth, gateway - healthy
curl http://localhost:8080/ping
# {"message":"pong"}
curl http://localhost:8080/ready
# {"status":"ready"}
```

Compose поднимает пять сервисов: `db` (PostgreSQL 17), `redis` (Redis 7), `ledger` и `auth` (собираются из своих Dockerfile, стартуют с `-migrate`
и ждут `healthy` у db и redis) и `gateway` (ждёт `healthy` у ledger и auth). Миграции применяются автоматически, отдельный шаг с goose не нужен.
Без `JWT_SECRET` в `.env` или окружении `docker compose` откажется запускаться с подсказкой. Заглушку из `.env.example`
(`change-me-to-a-random-string-of-32-plus-bytes`) gateway и auth принимают, чтобы `cp .env.example .env && docker compose up` работал сразу,
но пишут в лог предупреждение `WARNING: JWT_SECRET is the placeholder` - для чего-либо кроме проверки замените её (`make env` делает это сам).

Регистрация, вход и защищённый вызов:

```sh
curl -X POST http://localhost:8080/api/auth/register \
  -H "Content-Type: application/json" -d '{"email":"demo@example.com","password":"secret123"}'
# 201 {"id":1,"email":"demo@example.com"}

TOKEN=$(curl -s -X POST http://localhost:8080/api/auth/login \
  -H "Content-Type: application/json" -d '{"email":"demo@example.com","password":"secret123"}' \
  | sed -E 's/.*"access_token":"([^"]+)".*/\1/')     # или: | jq -r .access_token

curl -X POST http://localhost:8080/api/budgets -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" -d '{"category":"еда","limit":500}'
# 201 {"category":"еда","limit":500}

curl -X POST http://localhost:8080/api/transactions -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" -d '{"amount":450,"category":"еда","description":"ланч","date":"2025-09-10"}'
# 201 {"id":1,"amount":450,"category":"еда","description":"ланч","date":"2025-09-10"}

curl "http://localhost:8080/api/reports/summary?from=2025-09-01&to=2025-09-30" -H "Authorization: Bearer $TOKEN"
# 200 {"from":"2025-09-01","to":"2025-09-30","total":450,"categories":[{"category":"еда","total":450,"budget":500,"percent_of_budget":90}]}

curl -i http://localhost:8080/api/transactions          # без токена
# HTTP/1.1 401 Unauthorized
# {"error":"missing or invalid token"}
```

Логи и остановка:

```sh
curl -s 127.0.0.1:9090/metrics | grep ledger_cache   # счётчики кеша: hit, miss, error, ошибки инвалидации
# hit/miss в логе - на уровне Debug: пересоздайте ledger с LEDGER_LOG_LEVEL=debug, сделайте два запроса отчёта (см. раздел Redis) и только потом смотрите лог:
#   LEDGER_LOG_LEVEL=debug docker compose up -d --wait ledger   # ждёт healthy; перезапуск стирает прежний лог контейнера и обнуляет счётчики
#   docker compose logs ledger | grep cache              # cache miss / cache hit
docker compose down                         # данные остаются в томе
docker compose down -v                      # удалить и данные
```

Порты на хосте задаются в `.env`: `GATEWAY_PORT` (8080), `LEDGER_PORT` (50051), `LEDGER_METRICS_PORT` (9090), `AUTH_PORT` (50052), `DB_PORT` (5432), `REDIS_PORT` (6379).
Db, redis, ledger и auth публикуются только на `127.0.0.1` (к ledger и auth можно обратиться через grpcurl, см. [gRPC](#grpc)), gateway - на адресе
`GATEWAY_BIND` (по умолчанию `0.0.0.0`; за reverse proxy на том же сервере - `127.0.0.1`). Развертывание на виртуальной машине, firewall и временный публичный адрес
через cloudflared для Google Sheets - в [gateway/README_DEPLOY.md](gateway/README_DEPLOY.md).

Полный сценарий с данными из Google-таблицы, отчётом и анализом трат - [docs/demo.md](docs/demo.md).

### Образы и проверка стенда

Все образы собираются из корня репозитория (контекст сборки - корень, Dockerfile выбирается ключом `-f`): gateway зависит от соседних модулей `ledger`
и `auth` через `replace`, а образ auth берёт из модуля ledger бинарь `healthcheck`.

```sh
docker build -f ledger/Dockerfile  -t cashapp-ledger .
docker build -f auth/Dockerfile    -t cashapp-auth .
docker build -f gateway/Dockerfile -t cashapp-gateway .
```

- Builder - `golang:1.26-alpine`: сначала копируются только `go.mod`/`go.sum` и выполняется `go mod download` (слой кешируется), потом исходники.
  Бинари собираются с `CGO_ENABLED=0 -trimpath -ldflags "-s -w"` и запускаются в `alpine` от непривилегированного пользователя `app`.
- Healthcheck: у ledger и auth - `/app/healthcheck -addr localhost:<порт>` (маленький Go-бинарь `ledger/cmd/healthcheck`, протокол `grpc.health.v1`,
  внешний `grpc_health_probe` не нужен), у gateway - `wget -qO- http://localhost:8080/ping`.
- `ENTRYPOINT` в exec-форме: процесс получает SIGTERM от `docker stop` и завершается штатно (`ledger stopped`, `auth stopped`, `gateway stopped`).

`bash scripts/compose-smoke.sh` (или `make smoke`) собирает образы, поднимает стенд отдельным проектом compose `finalsmoke` на портах 15432, 16379, 18080, 15051, 15052 и 19090 (метрики ledger)
(со своим случайным `JWT_SECRET`) и проверяет: healthy всех сервисов, миграции обоих сервисов, `/ping` и `/ready`, Swagger, grpc health, 401 без токена,
регистрацию и вход, все эндпоинты с токеном (в том числе 409, 400, bulk, импорт и экспорт CSV), отчёт с `percent_of_budget`, hit и miss кеша по счётчикам `/metrics` (и по логам ledger: стенд смоука запускается с `LEDGER_LOG_LEVEL=debug`),
свежий отчёт сразу после записи (новая ревизия пользователя в ключе, без ожидания TTL), помесячный бюджет (трата прошлого месяца не блокирует текущий), изоляцию данных двух пользователей, импорт банковской выписки
`sheets/examples/bank-statement.csv`, работу при остановленном Redis (запись 201 и отчёт 200 из БД), при остановленном ledger - быстрые 503 на `/api/*`
и 503 на `/ready` (в пределах нескольких секунд) и восстановление после перезапуска, graceful shutdown gateway, ledger и auth. В конце удаляет только свой проект;
`KEEP=1` оставляет стенд.

## Локальный запуск без Docker

Нужны Go 1.26+, PostgreSQL (база `cashapp`, пользователь `postgres`/`postgres`) и Redis на стандартных портах. Каждый сервис - в своём терминале,
пути от корня репозитория:

```sh
export DATABASE_URL="postgres://postgres:postgres@localhost:5432/cashapp?sslmode=disable"
export JWT_SECRET="..."                           # одна и та же строка от 32 байт у auth и gateway (openssl rand -hex 32)

cd ledger && go run ./cmd/ledger -migrate         # ledger gRPC listening on 0.0.0.0:50051
cd auth && go run ./cmd/auth -migrate             # auth gRPC listening on 0.0.0.0:50052
cd gateway && go run .                            # gateway listening on :8080
```

Gateway стартует и без ledger и auth (gRPC-соединения ленивые) и пишет их адреса в лог; пока сервис не запущен, запросы к нему получают
503 `{"error":"ledger service unavailable"}` или `{"error":"auth service unavailable"}`, а `GET /ready` - 503. Ledger стартует и без Redis
(предупреждение в логе, кеш подключится сам, когда Redis появится). Ctrl+C (SIGINT) или SIGTERM останавливают каждый сервис штатно.

Схему можно применить и goose CLI (`go install github.com/pressly/goose/v3/cmd/goose@latest`):
`goose -dir ./ledger/migrations postgres "$DATABASE_URL" up` и `goose -table auth_goose_db_version -dir ./auth/migrations postgres "$DATABASE_URL" up`.

## Переменные окружения

Секрет (`JWT_SECRET`) и настройки берутся только из окружения; в compose - из `.env` (образец - [.env.example](.env.example), его создаёт `make env`). `.env` в git не попадает.

**gateway**

| Переменная        | По умолчанию      | Описание |
|-------------------|-------------------|----------|
| `JWT_SECRET`      | —                 | **обязателен**, не короче 32 байт, тот же, что у auth; иначе gateway не стартует и пишет причину. Заглушка из `.env.example` принимается с предупреждением в логе |
| `LEDGER_ADDR`     | `localhost:50051` | адрес gRPC ledger |
| `AUTH_ADDR`       | `localhost:50052` | адрес gRPC auth |
| `HTTP_ADDR`       | `:8080`           | адрес HTTP-сервера |
| `REQUEST_TIMEOUT` | `2s`              | таймаут запроса, длительность Go (`500ms`, `2s`); неверное значение - gateway не стартует |

**ledger**

| Переменная         | По умолчанию     | Описание |
|--------------------|------------------|----------|
| `LEDGER_GRPC_ADDR` | `:50051`         | адрес gRPC-сервера |
| `LEDGER_METRICS_ADDR` | `:9090`       | адрес HTTP-сервера метрик (`GET /metrics`, формат Prometheus); пустая строка или `off` отключают; занятый порт - ошибка старта |
| `LOG_LEVEL`        | `info`           | уровень сообщений кеша (`slog`): `debug`, `info`, `warn`, `error`; на `debug` кеш пишет каждый hit и miss. Обычные строки `log.Printf` («connected to PostgreSQL», «listening») печатаются всегда. Неверное значение - ошибка старта |
| `DATABASE_URL`     | —                | полный DSN PostgreSQL, приоритетнее `DB_*` |
| `DB_HOST`, `DB_PORT`, `DB_USER`, `DB_PASS`, `DB_NAME` | `localhost`, `5432`, `postgres`, `postgres`, `cashapp` | части DSN, `sslmode=disable` |
| `REDIS_ADDR`       | `localhost:6379` | адрес Redis |
| `REDIS_DB`, `REDIS_PASSWORD` | `0`, пусто | номер базы и пароль Redis |
| `LEDGER_CACHE_BUDGETS` | `off` | кеш списка бюджетов (`ListBudgets`): `on`/`off`, `true`/`false`, `1`/`0`; по умолчанию выключен, потому что замер не показал выигрыша (раздел Redis, «Измерение»); неверное значение - ошибка старта; режим пишется в лог при старте |

**auth**

| Переменная       | По умолчанию | Описание |
|------------------|--------------|----------|
| `AUTH_GRPC_ADDR` | `:50052`     | адрес gRPC-сервера |
| `DATABASE_URL` / `DB_*` | как у ledger | PostgreSQL |
| `JWT_SECRET`     | —            | **обязателен**, не короче 32 байт |
| `JWT_TTL`        | `24h`        | время жизни токена |

**compose и Makefile** (`.env`):

| Переменная | По умолчанию | Описание |
|------------|--------------|----------|
| `JWT_SECRET` | — (обязателен) | общий секрет подписи JWT для auth и gateway |
| `JWT_TTL` | `24h` | время жизни токена |
| `REQUEST_TIMEOUT` | `2s` | таймаут запроса gateway |
| `POSTGRES_USER`, `POSTGRES_PASSWORD`, `POSTGRES_DB` | `postgres`, `postgres`, `cashapp` | учётные данные и база PostgreSQL; из них собирается `DATABASE_URL` ledger и auth. Только латинские буквы и цифры (пароль входит в URL без экранирования); смена пароля не меняет уже созданный том `pgdata` |
| `REDIS_DB` | `0` | номер базы Redis, в которой ledger хранит кеш |
| `REDIS_PASSWORD` | пусто | пусто - Redis без пароля, иначе Redis стартует с `--requirepass`, ledger подключается с этим паролем |
| `LEDGER_LOG_LEVEL` | `info` | уровень сообщений кеша ledger (`LOG_LEVEL` в контейнере, только `slog`); `debug` показывает hit и miss кеша |
| `LEDGER_CACHE_BUDGETS` | `off` | кеш списка бюджетов в ledger (`on`/`off`, `true`/`false`, `1`/`0`); по умолчанию выключен, см. раздел Redis, «Измерение» |
| `DB_PORT`, `REDIS_PORT`, `LEDGER_PORT`, `LEDGER_METRICS_PORT`, `AUTH_PORT` | `5432`, `6379`, `50051`, `9090`, `50052` | порты на хосте, публикуются только на `127.0.0.1` |
| `GATEWAY_PORT` | `8080` | порт gateway на хосте |
| `GATEWAY_BIND` | `0.0.0.0` | адрес публикации gateway: `0.0.0.0` - снаружи, `127.0.0.1` - только с самого сервера (за reverse proxy) |

Внутри сети compose сервисы обращаются друг к другу по именам: `db:5432`, `redis:6379`, `ledger:50051` (метрики - `ledger:9090`), `auth:50052`.

## Makefile

Цели запускаются из корня репозитория (нужны `make` и bash; на Windows - Git Bash или WSL). Переменные `POSTGRES_*`, `DB_PORT` и `DATABASE_URL` цели берут из `.env`.

| Цель | Что делает |
|------|------------|
| `make build` | бинари `ledger`, `auth`, `gateway` в `bin/` |
| `make test` | `go test ./...` во всех модулях (ledger, auth, gateway, hw1) |
| `make cover` | `cover.out` в каждом модуле, процент по модулям и итог по всем; общий профиль - `cover.out` в корне |
| `make migrate-up`, `make migrate-down` | миграции goose для ledger и auth на базе из `.env` (с хоста, через `127.0.0.1:<DB_PORT>`); `down` откатывает по одной миграции |
| `make compose-up`, `make compose-down` | `docker compose up -d --build` и `docker compose down` |
| `make logs` | поток логов gateway, ledger и db |
| `make proto` | генерация кода из `proto/` (`scripts/gen-proto.sh`, в контейнере golang:1.26) |
| `make smoke` | сквозная проверка стенда (`scripts/compose-smoke.sh`) |
| `make env` | создаёт `.env` из `.env.example` со случайными `JWT_SECRET` и `POSTGRES_PASSWORD`, существующий `.env` не трогает |

## API

Документация - Swagger UI: http://localhost:8080/swagger/ (спецификация - `GET /swagger/openapi.yaml`, файл [gateway/api/openapi.yaml](gateway/api/openapi.yaml)).
Подробное описание и примеры - [gateway/README.md](gateway/README.md).

| Метод  | Путь | Доступ | Описание |
|--------|------|--------|----------|
| `GET`  | `/ping` | публичный | liveness: `{"message":"pong"}` |
| `GET`  | `/ready` | публичный | readiness: 200 `{"status":"ready"}`, если отвечают ledger и auth, иначе 503 `{"error":"ledger not ready"}` или `{"error":"auth not ready"}` |
| `GET`  | `/swagger/`, `/swagger/openapi.yaml` | публичный | Swagger UI и спецификация |
| `POST` | `/api/auth/register` | публичный | регистрация `{"email","password"}`, 201 |
| `POST` | `/api/auth/login` | публичный | вход, ответ `{"access_token","token_type":"Bearer","expires_in"}` |
| `POST`, `GET` | `/api/transactions` | Bearer | добавить транзакцию (201, 409 при превышении бюджета) / список, новые сверху |
| `POST` | `/api/transactions/bulk?workers=N` | Bearer | пакетный импорт JSON-массива пулом воркеров, сводка с `index` |
| `POST` | `/api/transactions/import?workers=N` | Bearer | импорт CSV-файла (в том числе банковской выписки), сводка с номерами строк `line` |
| `GET`  | `/api/transactions/export.csv` | Bearer | экспорт транзакций пользователя в CSV |
| `POST`, `GET` | `/api/budgets` | Bearer | создать или обновить бюджет категории / список |
| `GET`  | `/api/reports/summary?from=YYYY-MM-DD&to=YYYY-MM-DD` | Bearer | суммы по категориям, итог, `budget` и `percent_of_budget` у категорий с бюджетом |

Ошибки - `{"error":"текст"}`: 400 (валидация, неверный JSON или CSV), 401 (нет токена или он неверный; при входе - неверные email или пароль), 404, 405,
409 (`budget exceeded`, `user already exists`), 500, 503 (ledger или auth недоступен; у `/ready` - не готов), 504 (`request timeout`; у bulk и импорта CSV - с частичной сводкой).

## gRPC

Контракты лежат в корне репозитория: [proto/ledger/v1/ledger.proto](proto/ledger/v1/ledger.proto) (`ledger.v1.LedgerService`: `SetBudget`, `ListBudgets`, `AddTransaction`,
`ListTransactions`, `GetReportSummary`, `ImportTransactions`, `ExportTransactionsCSV`, `ImportTransactionsCSV`; каждый запрос несёт `user_id`) и
[proto/auth/v1/auth.proto](proto/auth/v1/auth.proto) (`auth.v1.AuthService`: `Register`, `Login`, `ValidateToken`). Деньги - `double`, даты - строки `YYYY-MM-DD`.
Оба сервера отдают `grpc.health.v1.Health` и reflection, поэтому grpcurl работает без proto-файлов
(`go install github.com/fullstorydev/grpcurl/cmd/grpcurl@latest`):

```sh
grpcurl -plaintext localhost:50051 list
grpcurl -plaintext localhost:50051 grpc.health.v1.Health/Check
# {"status": "SERVING"}
grpcurl -plaintext -d '{"user_id":1,"budget":{"category":"еда","limit":500}}' localhost:50051 ledger.v1.LedgerService/SetBudget
grpcurl -plaintext -d '{"user_id":1,"transaction":{"amount":450,"category":"еда","description":"ланч","date":"2025-09-10"}}' \
  localhost:50051 ledger.v1.LedgerService/AddTransaction
# {"transaction": {"id": "1", "amount": 450, "category": "еда", "description": "ланч", "date": "2025-09-10"}}
grpcurl -plaintext -d '{"user_id":1,"transaction":{"amount":100,"category":"еда","date":"2025-09-11"}}' localhost:50051 ledger.v1.LedgerService/AddTransaction
# ERROR: Code: FailedPrecondition  Message: budget exceeded
grpcurl -plaintext -d '{"user_id":1,"from":"2025-09-01","to":"2025-09-30"}' localhost:50051 ledger.v1.LedgerService/GetReportSummary
# {"from": "2025-09-01", "to": "2025-09-30", "total": 450, "categories": [{"category": "еда", "total": 450, "budget": 500, "percentOfBudget": 90}]}

grpcurl -plaintext -d '{"email":"demo@example.com","password":"secret123"}' localhost:50052 auth.v1.AuthService/Login
```

Коды ошибок ledger: `INVALID_ARGUMENT` - ошибка валидации (в том числе `user_id <= 0`; сообщение - текст ошибки, поле - в деталях `google.rpc.BadRequest`), `FAILED_PRECONDITION` -
`budget exceeded`, `DEADLINE_EXCEEDED` и `CANCELED`, `INTERNAL` - `internal error` (подробности только в логе ledger).
Размер сообщений: сервер ledger принимает до 16 MiB и отправляет до 64 MiB, клиент gateway принимает до 64 MiB; ответ больше лимита (`RESOURCE_EXHAUSTED`) gateway
превращает в 500 `ledger message too large`. Отказы импорта по элементам приходят
в сводке с видом ошибки (`VALIDATION`, `BUDGET_EXCEEDED`, `OTHER`), и клиент восстанавливает по нему `ledger.ErrBudgetExceeded` и `*ledger.ValidationError`.

**Частичная сводка импорта через gRPC.** Ответ, отправленный после дедлайна вызова, до клиента уже не дойдёт. Поэтому `ledgerclient` передаёт в запросе
импорта мягкий дедлайн `soft_timeout_ms` - 90% оставшегося времени (не меньше 20 мс). Ledger прерывает импорт по нему и возвращает обычный ответ
со сводкой обработанного и `interrupted = true`; клиент отдаёт эту сводку вместе с `context.DeadlineExceeded`, а gateway отвечает 504 с частичной сводкой.
Принятые элементы остаются в базе.

Пересборка кода из proto: `make proto` (`scripts/gen-proto.sh`). Скрипт запускает контейнер `golang:1.26`, ставит в нём `protoc` 3.21.12 и плагины
`protoc-gen-go` v1.36.12, `protoc-gen-go-grpc` v1.6.2 и пишет код в `ledger/api/ledgerv1` и `auth/api/authv1`; локальный `protoc` не нужен.
С `protoc` и плагинами тех же версий в `PATH` - `GEN_PROTO_LOCAL=1 bash scripts/gen-proto.sh`.

## Как устроен ledger

**Правило бюджета.** Лимит бюджета действует на календарный месяц (UTC). Транзакция в категории с бюджетом принимается, только если траты пользователя
по этой категории за месяц её даты вместе с новой суммой не превышают лимит ([Помесячный бюджет](#помесячный-бюджет)). Проверка и вставка
идут в одной транзакции БД под `SELECT ... FOR UPDATE` строки бюджета, поэтому параллельные запросы не превышают лимит вместе. Деньги сравниваются
в целых центах (`domain.Money`). Категория без бюджета не ограничена.

**Кеш (Redis).** Отчёт кешируется под ключом `report:summary:<user>:r<ревизия>:<from>:<to>` на 30 секунд. Кеш списка бюджетов (`budgets:<user>:r<ревизия>`) реализован, но по умолчанию выключен: замер не показал выигрыша, включается `LEDGER_CACHE_BUDGETS=on` (раздел Redis, «Измерение»).
Ревизия пользователя - счётчик в таблице `user_revisions` (PostgreSQL), который растёт в той же транзакции, что и запись (`AddTransaction`, `SetBudget`, импорт: bulk и CSV).
Запись Redis не трогает вообще: ни `DEL`, ни `SCAN`. Следующее чтение берёт уже другую ревизию, то есть другой ключ, а старые ключи истекают по TTL.
Hit и miss пишутся в лог на уровне Debug (`LOG_LEVEL=debug`), ошибки кеша - на Warn, счётчики hit, miss, error и ошибок инвалидации отдаёт `GET /metrics`.
Ошибки Redis не ломают запрос: он выполняется напрямую через PostgreSQL, а после ошибки кеш на 2 секунды отключается ([Устойчивость](#устойчивость-503-ready-redis)).

**Конкурентный отчёт.** Без кеша: список категорий с тратами за период, затем горутина на категорию под `sync.WaitGroup` (не больше 8 одновременных
запросов к БД, каждая пишет в свой слот среза), после чего категории объединяются с бюджетами. Отмена `ctx` останавливает воркеров и прерывает запросы
в PostgreSQL; отменённый отчёт в кеш не пишется (подробно - [ledger/README.md](ledger/README.md#отчёт)). Пока идёт расчёт, фоновая горутина на `time.Ticker` пишет heartbeat в лог. Процент от бюджета =
потрачено / бюджет * 100, округление до 2 знаков; `budget` и `percent_of_budget` есть только у категорий с бюджетом, бюджет без трат даёт 0.
`budget` в отчёте - месячный лимит, умноженный на число календарных месяцев, которые задевает интервал отчёта.

**Пакетный импорт.** Пул воркеров: продюсер кладёт элементы в канал jobs, `workers` воркеров (1..32, по умолчанию 4) вызывают `AddTransaction`,
результаты собирает отдельный коллектор, счётчики - `atomic`. Каждый элемент проходит то же правило бюджета; пакет целиком не откатывается; ошибки в сводке
отсортированы по индексу. При отмене - частичная сводка и ошибка с причиной из `ctx`. Не больше 1000 элементов.

**CSV.** Экспорт - `id,date,category,amount,description`, новые сверху, только транзакции пользователя. Импорт: заголовок обязателен, колонки ищутся по имени
без учёта регистра и пробелов (обязательны дата, категория и сумма), понимаются выписки банков ([Форматы CSV-импорта](#форматы-csv-импорта)), не больше 1000 строк данных;
ошибки файла - 400, ошибки строк - в сводке с номером строки файла (`line`, заголовок - строка 1). Подробности - [ledger/README.md](ledger/README.md#csv).

**Таймауты.** Middleware gateway ставит дедлайн `REQUEST_TIMEOUT` на каждый запрос; контекст уходит в gRPC-вызов (дедлайн передаётся ledger и auth)
и дальше в запросы к PostgreSQL. Истёкший дедлайн или отключение клиента - 504 `{"error":"request timeout"}` на любом эндпоинте:

```sh
cd gateway && REQUEST_TIMEOUT=100ms JWT_SECRET=... go run .
curl -s -X POST "http://localhost:8080/api/transactions/bulk?workers=1" -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" --data-binary @big.json        # 1000 транзакций
# 504 {"error":"request timeout","accepted":201,"rejected":0,"errors":[]}
```

## Изоляция пользователей

Каждый пользователь видит и меняет только свои данные. `RequireJWT` кладёт проверенного пользователя в контекст запроса, обработчики gateway передают его id
во все вызовы ledger (без пользователя в контексте - 401 `{"error":"missing or invalid token"}`). Первый параметр после `ctx` у каждого метода `ledger.Service` - `userID`
(`userID <= 0` - ошибка валидации, поле `user_id`, по gRPC `INVALID_ARGUMENT`), каждый запрос `ledger.proto` несёт `int64 user_id`. В базе миграция
[`00003_user_scope.sql`](ledger/migrations/00003_user_scope.sql) добавила `user_id` в `budgets` и `expenses`: бюджет уникален по `(user_id, category)`,
индекс транзакций - `(user_id, category, date)`. Ключи кеша содержат пользователя и его ревизию (`report:summary:<user>:r<ревизия>:<from>:<to>`), запись поднимает ревизию только этого пользователя.
Одна и та же категория у двух пользователей - разные бюджеты и разные суммы: бюджет `еда` одного пользователя не зависит от трат другого. Изоляцию проверяют тесты
сервиса, pg-репозитория, gRPC-сервера и HTTP (`isolation_test.go`) и `scripts/compose-smoke.sh`. Данные, созданные до миграции, получили `user_id = 0`
и никому не отдаются.

## Помесячный бюджет

Лимит бюджета - это лимит на календарный месяц (по UTC), а не на всё время.

- **Проверка при добавлении.** Транзакция принимается, если `траты пользователя по категории за месяц даты транзакции + новая сумма <= лимит`, иначе 409 `budget exceeded`
  и запись не создаётся. Трата в октябре не блокирует ноябрь; транзакция задним числом проверяется по своему месяцу. Так же проверяются bulk и импорт CSV.
- **Отчёт за `[from, to]`.** `total` - траты категории за весь интервал. `budget` - лимит, умноженный на число календарных месяцев, которые задевает интервал:
  отчёт за один месяц показывает ровно лимит, за квартал - лимит x 3, за `31.10 - 01.11` - лимит x 2. `percent_of_budget = total / budget * 100`, два знака.

Пример: бюджет `monthly` = 100, траты 100 в октябре и 100 в ноябре (обе приняты, ещё 1 в любом из этих месяцев - 409).

```sh
curl "http://localhost:8080/api/reports/summary?from=2025-10-01&to=2025-10-31" -H "Authorization: Bearer $TOKEN"
# {"from":"2025-10-01","to":"2025-10-31","total":100,"categories":[{"category":"monthly","total":100,"budget":100,"percent_of_budget":100}]}
curl "http://localhost:8080/api/reports/summary?from=2025-10-01&to=2025-12-31" -H "Authorization: Bearer $TOKEN"
# {"from":"2025-10-01","to":"2025-12-31","total":200,"categories":[{"category":"monthly","total":200,"budget":300,"percent_of_budget":66.67}]}
```

## Форматы CSV-импорта

`POST /api/transactions/import` принимает и собственный формат проекта (`id?,date,category,amount,description`, его же отдаёт экспорт), и выгрузки банков:

- **кодировка:** UTF-8 (BOM в начале снимается); если данные не валидный UTF-8, они читаются как Windows-1251 (так выгружают многие банки);
- **разделитель:** `,`, `;` или табуляция, определяется по строке заголовка;
- **заголовки** без учёта регистра и пробелов, с синонимами: дата - `date`, `дата`, `дата операции`, `дата платежа`; категория - `category`, `категория`;
  сумма - `amount`, `сумма`, `сумма операции`, `сумма платежа` (при двух кандидатах берётся «сумма операции»); описание - `description`, `описание`, `назначение платежа`, `комментарий`;
- **дата:** `YYYY-MM-DD`, `DD.MM.YYYY`, `DD.MM.YYYY HH:MM[:SS]`;
- **сумма:** пробелы и неразрывные пробелы - разделители тысяч, десятичная запятая или точка, знак минус, валюта в конце (`руб`, `₽`, `RUB`);
- **знак суммы:** если в файле есть хотя бы одна отрицательная сумма, это выписка: отрицательные строки - расходы (берётся модуль), положительные - доход,
  они отклоняются с ошибкой `income row skipped` и попадают в сводку. Если отрицательных сумм нет, суммы должны быть больше 0 (формат проекта).

Пример - [sheets/examples/bank-statement.csv](sheets/examples/bank-statement.csv) (разделитель `;`, русские заголовки, `DD.MM.YYYY HH:MM:SS`, десятичная запятая, расходы со знаком минус, одна строка дохода):

```sh
curl -X POST "http://localhost:8080/api/transactions/import?workers=1" -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: text/csv" --data-binary @sheets/examples/bank-statement.csv
# 200 {"accepted":6,"rejected":1,"errors":[{"line":6,"error":"income row skipped"}]}
```

## Устойчивость: 503, /ready, Redis

- **Ledger или auth остановлен.** Соединения gRPC в gateway настроены на быстрое обнаружение обрыва (короткий `MinConnectTimeout`, быстрый backoff, keepalive),
  поэтому вызов к остановленному сервису завершается за доли секунды ошибкой `UNAVAILABLE`, а gateway отвечает 503 `{"error":"ledger service unavailable"}`
  (`{"error":"auth service unavailable"}`) вместо 504 по таймауту. Когда сервис вернётся, запросы снова проходят без перезапуска gateway.
- **`GET /ready`** (без токена) - readiness: gateway опрашивает `grpc.health.v1` у ledger и auth (до 1 секунды на каждый) и отвечает 200 `{"status":"ready"}`
  или 503 `{"error":"ledger not ready"}` / `{"error":"auth not ready"}`. `GET /ping` остаётся liveness (процесс жив) и отвечает 200 всегда.
- **Redis недоступен.** Клиент Redis работает с таймаутами около 250 мс и без повторов; ledger стартует и без Redis (предупреждение в логе), запись транзакций
  возвращает 201 (запись Redis не использует), отчёт считается из PostgreSQL, ошибки кеша только пишутся в лог и считаются в метриках. После ошибки Redis при чтении или записи
  кеш отключается на 2 секунды (простой breaker, состояние локально для каждой реплики): запросы идут сразу в базу и не ждут таймаут Redis. Потом кеш пробует ровно один запрос (half-open), остальные ещё идут в базу; удалась проба - кеш снова работает, нет - ещё одна пауза.
  `scripts/compose-smoke.sh` останавливает Redis и проверяет это.
- **Заглушка `JWT_SECRET`** из `.env.example` не мешает старту, но gateway и auth пишут предупреждение в лог.

## Redis (экзамен «Нереляционные базы данных»)

Кеш подключён в ledger декоратором `service.NewCached` ([ledger/internal/service/cached.go](ledger/internal/service/cached.go)) поверх обычного сервиса; Gateway для кеша не менялся.

| Требование задания | Как сделано | Где в коде |
|--------------------|-------------|------------|
| Пакет для работы с Redis, официальный клиент | пакет `cache` с методами `Ping`, `GetJSON`, `SetJSON`; клиент `github.com/redis/go-redis/v9`; таймауты операций около 250 мс | `ledger/internal/cache/cache.go` (`New`, `redisOptions`) |
| Конфигурация из окружения | `REDIS_ADDR` (по умолчанию `localhost:6379`), `REDIS_DB` (`0`, неверное значение - ошибка старта), `REDIS_PASSWORD` (необязателен), `LEDGER_CACHE_BUDGETS` (`off`; `on`/`off`, `true`/`false`, `1`/`0`, неверное значение - ошибка старта) | `cache.ConfigFromEnv` |
| Подключение при старте, лог | `connected to Redis (<addr>, db <n>)`, например `connected to Redis (redis:6379, db 0)` | `ledger/internal/app/app.go`, `app.New` |
| Поведение без Redis | предупреждение `WARNING: Redis unavailable at startup, running without cache ...`, сервис работает с PostgreSQL, ошибки кеша только логируются | `app.New`, `cached.lookup` |
| Кеш `GetReportSummary` | ключ `report:summary:<user>:r<ревизия>:<from>:<to>`, даты `YYYY-MM-DD`, значение - JSON, TTL 30 с. Hit - ответ из кеша (`cache hit ...`, Debug), miss - расчёт в PostgreSQL и `SET` с TTL (`cache miss ...`, Debug) | `cached.GetReportSummary`, `reportKey`, `cacheTTL` |
| Кеш `ListBudgets` | реализован, **выключен по умолчанию**: ключ `budgets:<user>:r<ревизия>` (JSON, TTL 30 с, ревизия и пауза как у отчёта), метрики с `cache="budgets"`. `LEDGER_CACHE_BUDGETS=on` включает. Причина: замер показал, что на текущих объёмах путь попадания (ревизия + `GET`, 1.57 мс) не быстрее самого списка из PostgreSQL (0.99 мс), отношение 1.60 при пороге 0.8 (подраздел «Измерение»). Выключенный `ListBudgets` идёт прямо в базу, без ревизии и Redis | `cached.ListBudgets`, `service.WithBudgetsCache`, `cache.ConfigFromEnv` |
| Сверх задания: сброс через ревизию | `SetBudget`, `AddTransaction` и импорт поднимают `user_revisions.revision` в своей транзакции; ключи не удаляются, `SCAN` и многоключевых команд нет | `RevisionRepository.Bump`, `service.SetBudget`, `service.AddTransaction`, миграция `00005_user_revisions.sql` |
| Сверх задания: метрики | `ledger_cache_reads_total{cache,result}` (hit, miss, error, bypass), `ledger_cache_writes_total{cache,result}` (ok, error, bypass), `ledger_cache_invalidation_errors_total`, `ledger_cache_revision_read_errors_total`, состояние `ledger_cache_state`, пробы `ledger_cache_probes_total`, гистограммы времени операций, чтения ревизии и расчёта из базы; `GET /metrics` на `LEDGER_METRICS_ADDR` | `internal/metrics`, `cmd/ledger` |
| Сверх задания: пауза после ошибки и half-open | после ошибки Redis (сеть, таймаут) кеш не используется 2 секунды, чтение и запись считаются как `bypass`, ревизия не читается; после паузы один пробный запрос проверяет Redis, остальные ещё идут в базу | `cached.admit`, `gate`, `openPause`, `cachePause` |

**Почему в ключах есть `<user>`.** В задании ключи выглядят как `report:summary:<from>:<to>` и `budgets:all`. Здесь данные изолированы по пользователям,
поэтому общий ключ отдал бы отчёт или бюджеты одного пользователя другому прямо из кеша. Номер пользователя в ключе исключает это, а ревизия у каждого пользователя своя:
запись одного не обесценивает кеш другого.

**Почему ревизия, а не `SCAN` + `DEL`.** Первая версия сбрасывала кеш обходом `SCAN MATCH report:summary:<user>:*` после каждой записи. У этого три проблемы.
`SCAN` идёт по всему keyspace Redis, а Redis однопоточный: на большой базе обход не укладывается в срок, обрывается, часть отчётов остаётся до TTL, а запись ждёт.
Запоздавший `SET` после сброса оставляет старый отчёт на 30 секунд. В Redis Cluster `SCAN` обходит только один узел, а ключи пользователя лежат на разных. Ревизия убирает все три.

**Почему это корректно, в том числе на нескольких репликах и в Redis Cluster.**

- Читатель берёт ревизию N (запрос к PostgreSQL по первичному ключу) до расчёта отчёта, поэтому значение под ключом `...:rN:...` отражает состояние не старее ревизии N.
- Запись коммитит ревизию N+1 в той же транзакции, что и данные: либо видны и данные, и новая ревизия, либо ни то ни другое. С этого момента все реплики ledger читают
  ключи `...:r(N+1):...`; общего состояния между репликами, кроме PostgreSQL, нет.
- Запоздавший `SET` под старой ревизией (читатель считал отчёт, пока шла запись) попадает в ключ `rN`, который уже никто не читает: он истечёт по TTL. Устаревший отчёт
  из-за этого не отдаётся ни на одной реплике (тест `TestCachedLateSetDoesNotServeStale`, две реплики на общем Redis - `TestCachedTwoReplicas`).
- Параллельные записи одного пользователя сериализуются на строке ревизии только до коммита: `Bump` - последняя операция транзакции. Порядок блокировок везде один
  (строка бюджета, затем строка ревизии), взаимных блокировок между `SetBudget` и `AddTransaction` нет.
- Запись Redis не трогает, поэтому сбой или пауза Redis во время записи ничего не ломают: данные и ревизия уже в PostgreSQL. Если не удалось поднять ревизию, транзакция откатывается,
  клиент получает ошибку, а в метрику `ledger_cache_invalidation_errors_total` добавляется единица. Если не удалось прочитать ревизию, ответ идёт из PostgreSQL без кеша
  (`ledger_cache_revision_read_errors_total`).
- Каждая операция с Redis - одноключевая (`GET` и `SET` с TTL), обходов keyspace нет, поэтому схема работает с Redis Cluster и любым шардированием: ключ целиком лежит на одном узле.
- Цена: в Redis одновременно может лежать несколько ревизий одного отчёта, но каждая живёт не дольше 30 секунд, а на чтении добавляется один быстрый запрос к PostgreSQL.
- Отмена и дедлайн запроса клиента кеш-ошибкой не считаются: `ledger_cache_invalidation_errors_total` не растёт, если дедлайн истёк внутри `Bump` (параллельные записи одного пользователя ждут друг друга на строке ревизии), а отменённое чтение или запись кеша идёт как `bypass`, а не `error`. Так метрики остаются сигналом о здоровье Redis и PostgreSQL, а не о таймаутах клиентов.

**Раскатка новой версии.** Старые реплики (сброс через `SCAN`, ключи `budgets:<user>` и `report:summary:<user>:<from>:<to>` без ревизии) и новые (ревизия в ключе, запись Redis не трогает)
не знают друг о друге, поэтому порядок такой: сначала миграция `00005` (таблица `user_revisions`, старые реплики её не используют), затем замена всех реплик ledger целиком без смешанного периода
(`Recreate`: остановить старые, запустить новые; в compose реплика одна, так и происходит). Если нужна поэтапная замена (`RollingUpdate`), надо принять устаревание не дольше TTL (30 секунд) на время раскатки:
новая реплика не сбрасывает ключи старой, а старая не поднимает ревизию, поэтому каждая отдаёт данные из своего набора ключей, пока те не истекут. Наборы ключей новой и старой версий не пересекаются
по именам (у новых в ключе есть `:r<ревизия>`), так что перепутать формат значений нельзя; после замены последней старой реплики устаревание исчезает само.

**Метрики.** `GET /metrics` на `LEDGER_METRICS_ADDR` (по умолчанию `:9090`, в compose - `127.0.0.1:9090`): собственный реестр `prometheus/client_golang` с Go- и process-коллекторами.
Все серии видны сразу, с нулями: метки (`cache` - `report` или `budgets`, серии `budgets` растут только при `LEDGER_CACHE_BUDGETS=on`; `result`) ограничены фиксированным набором, идентификаторов пользователей среди них нет.

| Метрика | Что считает |
|---------|-------------|
| `ledger_cache_reads_total{cache,result}` | чтения кеша: `hit`, `miss`, `error` (ошибка Redis, таймаут или повреждённое значение), `bypass` (чтение пропущено из-за паузы) |
| `ledger_cache_writes_total{cache,result}` | записи в кеш: `ok`, `error`, `bypass` (не пробовали после неудачного чтения или из-за паузы) |
| `ledger_cache_invalidation_errors_total` | запись не смогла поднять ревизию, транзакция откатана |
| `ledger_cache_revision_read_errors_total` | ревизию прочитать не удалось, ответ отдан из PostgreSQL без кеша |
| `ledger_cache_state` | состояние кеша (gauge): 0 - работает, 1 - пауза после ошибки Redis, 2 - идёт пробный запрос |
| `ledger_cache_probes_total{result}` | пробные запросы после паузы: `ok` (кеш снова работает), `error` (пауза началась заново), `aborted` (вердикта нет: клиент отменил запрос или сбой до обращения к Redis, слот свободен) |
| `ledger_cache_op_duration_seconds{cache,op}` | гистограмма времени `GET` и `SET` в Redis (`op` - `get`, `set`); только выполненные операции, без `bypass`, включая ошибки и таймауты |
| `ledger_cache_revision_read_duration_seconds` | гистограмма времени чтения ревизии пользователя из PostgreSQL |
| `ledger_cache_source_duration_seconds{cache}` | гистограмма времени расчёта из базы при промахе или в обход кеша; только успешные вызовы |

Бакеты всех гистограмм одни: 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 25, 50, 100, 250, 500 мс. По ним, а не по счётчикам, видно, окупается ли кеш: см. «Измерение» ниже.

**Half-open после паузы.** После ошибки сети или таймаута при `GET` или `SET` кеш открывается на `cachePause` = 2 секунды (простой breaker): чтение и запись не пробуются (`bypass` в метриках), ревизия не читается, запросы не ждут таймаут Redis. Когда пауза истекла, кеш не открывается для всех сразу (half-open): ровно один запрос (выигравший CAS по флагу `probing`) становится пробным и обращается к Redis, остальные, пока проба идёт, работают как в паузе. Успешная проба (hit, miss или ошибка декодирования значения) закрывает паузу, ошибка или таймаут Redis открывают её заново (Warn один раз). Отмена клиентом или сбой до обращения к Redis вердикта не дают: слот пробы освобождается (`defer`), паузу это не продлевает, следующий запрос сам станет пробным. Состояние хранится на `atomic`, мьютекса на горячем пути нет; оно локально для процесса, время берётся из часов, которые подменяет `WithClock` в тестах. Состояние видно в `ledger_cache_state`, исходы проб - в `ledger_cache_probes_total`.

**Запуск Redis отдельно** (ledger локально, как в разделе [Локальный запуск без Docker](#локальный-запуск-без-docker)):

```sh
docker run -p 6379:6379 --name cashcraft-redis -d redis:7-alpine
cd ledger && REDIS_ADDR=localhost:6379 go run ./cmd/ledger -migrate     # connected to Redis (localhost:6379, db 0)
```

Либо весь стенд: `make env && docker compose up -d --build` (`redis:7-alpine` уже в compose, ledger получает `REDIS_ADDR=redis:6379`; метрики - `127.0.0.1:9090`).

**Как увидеть hit и miss.** Два одинаковых запроса отчёта и счётчики:

```sh
curl -s "localhost:8080/api/reports/summary?from=2025-09-01&to=2025-09-30" -H "Authorization: Bearer $TOKEN" > /dev/null
curl -s "localhost:8080/api/reports/summary?from=2025-09-01&to=2025-09-30" -H "Authorization: Bearer $TOKEN" > /dev/null
curl -s 127.0.0.1:9090/metrics | grep ledger_cache_reads_total      # report/miss вырос на 1, report/hit на 1
```

Счётчики накапливаются с запуска ledger, а быстрый старт уже запрашивал этот отчёт, поэтому абсолютные значения зависят от числа прежних запросов (например, miss 2 и hit 1). Смотрите на прирост: запомните значения до двух запросов и сравните после (так же считает `scripts/compose-smoke.sh`).
Если с первого запроса прошло больше 30 секунд, он снова даст miss, а запись между запросами меняет ключ (ревизию).

В логах hit и miss пишутся на уровне Debug. Пересоздайте ledger с `LEDGER_LOG_LEVEL=debug` (или задайте его в `.env`), дождитесь healthy
(`--wait`), повторите два запроса отчёта и только потом смотрите лог: пересозданный контейнер начинает лог заново.

```sh
LEDGER_LOG_LEVEL=debug docker compose up -d --wait ledger
curl -s "localhost:8080/api/reports/summary?from=2025-09-01&to=2025-09-30" -H "Authorization: Bearer $TOKEN" > /dev/null
curl -s "localhost:8080/api/reports/summary?from=2025-09-01&to=2025-09-30" -H "Authorization: Bearer $TOKEN" > /dev/null
docker compose logs ledger | grep -E 'connected to Redis|cache (hit|miss)'
```

Первый запрос даёт `cache miss key=report:summary:1:r<ревизия>:2025-09-01:2025-09-30`, второй - `cache hit key=...`.

Содержимое Redis (если задан `REDIS_PASSWORD`, добавьте `-a "$REDIS_PASSWORD"` после `redis-cli`). В командах ниже `1` - id первого зарегистрированного
пользователя (см. быстрый старт), а ревизия - счётчик из таблицы `user_revisions`: быстрый старт уже сделал запись бюджета и транзакции, поэтому она не 0.
Не подставляйте номер наугад, прочитайте ревизию в `REV` перед командами (после каждой записи она на единицу больше); `docker compose exec redis` относится к стенду compose,
а для варианта `docker run` выше используйте `docker exec cashcraft-redis redis-cli ...`, логи `cache hit/miss` тогда идут в терминал, где запущен ledger:

```sh
REV=$(docker compose exec -T db psql -U postgres cashapp -Atc "select coalesce((select revision from user_revisions where user_id=1),0)")
docker compose exec redis redis-cli --scan --pattern 'report:summary:1:*'
docker compose exec redis redis-cli TTL "report:summary:1:r$REV:2025-09-01:2025-09-30"   # не больше 30
docker compose exec redis redis-cli GET "report:summary:1:r$REV:2025-09-01:2025-09-30"
curl -s -X POST localhost:8080/api/budgets -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"category":"food","limit":500}' > /dev/null
docker compose exec redis redis-cli EXISTS "report:summary:1:r$REV:2025-09-01:2025-09-30"  # 1: старый ключ остался до TTL, но его больше не читают
curl -s "localhost:8080/api/reports/summary?from=2025-09-01&to=2025-09-30" -H "Authorization: Bearer $TOKEN" > /dev/null   # miss: заполняет ключ r$((REV+1))
docker compose exec redis redis-cli --scan --pattern 'report:summary:1:*'                 # ключи r$REV и r$((REV+1)) (старый живёт до 30 с)
docker compose exec db psql -U postgres cashapp -c 'select * from user_revisions'         # ревизии пользователей
```

Кеш списка бюджетов по умолчанию выключен (`LEDGER_CACHE_BUDGETS=off`), поэтому ключей `budgets:*` в Redis нет. С флагом они появляются:

```sh
LEDGER_CACHE_BUDGETS=on docker compose up -d --wait ledger         # лог: budgets list cache: on
curl -s localhost:8080/api/budgets -H "Authorization: Bearer $TOKEN" > /dev/null   # miss
curl -s localhost:8080/api/budgets -H "Authorization: Bearer $TOKEN" > /dev/null   # hit
curl -s 127.0.0.1:9090/metrics | grep 'ledger_cache_reads_total{cache="budgets"'
REV=$(docker compose exec -T db psql -U postgres cashapp -Atc "select coalesce((select revision from user_revisions where user_id=1),0)")
docker compose exec redis redis-cli --scan --pattern 'budgets:1:*'
docker compose exec redis redis-cli GET "budgets:1:r$REV"           # список бюджетов в JSON
docker compose exec redis redis-cli TTL "budgets:1:r$REV"           # не больше 30
```

Свежесть сразу после записи: добавьте транзакцию и повторите отчёт за тот же период, не дожидаясь 30 секунд: новая трата уже в отчёте (miss, ключ с новой ревизией).

**Тесты кеша.** Без настоящего Redis работают тесты на miniredis и in-memory fakeCache: [ledger/internal/cache/cache_test.go](ledger/internal/cache/cache_test.go) (клиент: конфигурация, JSON, TTL, недоступный сервер),
[ledger/internal/service/cached_test.go](ledger/internal/service/cached_test.go) (ключи с ревизией, miss/hit, деградация без Redis, поведение при отмене),
[cached_invalidate_test.go](ledger/internal/service/cached_invalidate_test.go) (запись поднимает ревизию и не обращается к Redis; гонка запоздавшего `SET`; две реплики на общем Redis; ошибки чтения и увеличения ревизии),
[cached_pause_test.go](ledger/internal/service/cached_pause_test.go) (пауза после ошибки на подменённых часах, метрики), [cached_halfopen_test.go](ledger/internal/service/cached_halfopen_test.go) (при 20 параллельных запросах после паузы идёт ровно один `GET`, пока он заблокирован; успешная проба закрывает кеш, неудачная открывает паузу заново, отменённая и проба без вердикта освобождают слот; запись гистограмм) и [revision_test.go](ledger/internal/service/revision_test.go) (ревизия растёт на записи, отклонённая запись её не трогает, импорт поднимает на число принятых);
метрики (серии, состояние, пробы, гистограммы в реестре и в текстовом выводе) - [ledger/internal/metrics](ledger/internal/metrics). Контракт `RevisionRepository` проходят memory и pg (`repotest`), миграцию `00005` проверяют `migrations/embed_test.go`, `app/migrate_test.go` (версия 5) и `app/migrate_userscope_test.go` (`TestMigration00005UserRevisions`: up/down).
Атомарность записи и ревизии: spy-тесты порядка вызовов `TestAddTransactionIsAtomic` и `TestSetBudgetIsAtomic` (`service/service_test.go`) и `TestBumpFailureRollsBackWrite` на PostgreSQL (`repository/pg/revision_atomic_test.go`: ошибка `Bump` откатывает бюджет и расход).

Кеш бюджетов: разбор `LEDGER_CACHE_BUDGETS` - `TestConfigFromEnvBudgetsCache` (`cache_test.go`); выключенный режим - `TestCachedListBudgetsBypassesCache` (без ревизии и Redis), включённый - `TestCachedListBudgetsAndRevision`, `TestCachedLateBudgetsSetDoesNotServeStale`, `TestCachedTwoReplicas` и пауза/проба на бюджетах; оба режима через `app` на miniredis - `TestOpenBudgetsCacheModes`, неверное значение - `TestOpenBadBudgetsCacheValue`; ожидание готовности ledger в `loadbench` - `TestDialWaitsForLedgerStart`, `TestWaitReadyDeadAddressFailsWithinTimeout`.

**Тесты на настоящем Redis** ([cache_redis_test.go](ledger/internal/cache/cache_redis_test.go) и `TestCachedRealRedisPausedServer`) пропускаются, пока не задан `LEDGER_TEST_REDIS_ADDR` (в строгом режиме падают, см. [Тесты и покрытие](#тесты-и-покрытие)). Они проверяют `GET`/`SET`/TTL
на живом сервере и поведение при `CLIENT PAUSE`: операции клиента возвращают ошибку не дольше 300 мс (таймауты клиента, без повторов), декоратор отвечает из PostgreSQL и открывает паузу.
`CLIENT PAUSE` замораживает весь сервер, поэтому тесты берут файловый замок (`internal/redistest`) и работают в базе 14 (`FLUSHDB` только её):

```sh
docker run -d --name cashapp-test-redis -p 26379:6379 redis:7-alpine
cd ledger && LEDGER_TEST_REDIS_ADDR=127.0.0.1:26379 go test -count=1 ./internal/cache/ ./internal/service/ -run 'RealRedis|Cache' -v
```

### Измерение: нужен ли кеш бюджетов и отчёта

Кеш добавляет к чтению запрос ревизии в PostgreSQL и `GET` в Redis. Окупается он, только если эти два шага быстрее расчёта из базы. Правило решения записали до замера:
если у бюджетов среднее (ревизия + `GET`) не меньше 0.8 от среднего `source` (расчёт из базы через inner), то есть кеш экономит меньше 20%, кеш бюджетов выключается по умолчанию.
Для отчёта то же отношение считается, но кеш отчёта остаётся в любом случае (он требование задания): цифры только записываются.

**Как измеряли.** Не на стенде compose, а на локальных бинарях против тестовых контейнеров: ledger (`go build ./cmd/ledger`) запущен на хосте (Windows 11), PostgreSQL 17 и Redis 7 - контейнеры Docker Desktop на том же компьютере, база `cashapp_bench`.
Данные засеяны одним пользователем: 12 бюджетов и 2000 трат за 2026-01-01..2026-03-31 (отчёт за весь период). На каждый метод 3000 запросов в 8 потоков после прогрева в 200 запросов.
Два режима: Redis работает и кеш тёплый (каждый запрос - hit: ревизия + `GET`) и Redis остановлен после старта ledger (каждый запрос идёт в обход кеша: `source`). Гистограммы берутся как разность снимков `/metrics` до и после прогона,
среднее - `sum/count` (точное), p95 - оценка по бакетам с интерполяцией (точность до ширины бакета). Клиентская задержка - точная выборка, от вызова gRPC до ответа.
Машина одна, Redis на loopback и контейнере Docker Desktop, поэтому цифры показывают соотношение путей, а не абсолютные задержки продакшена.

| Метод | Режим | Клиент среднее, мс | Клиент p95, мс | Ревизия среднее / p95, мс | `GET` среднее / p95, мс | `source` среднее / p95, мс |
|-------|-------|-------------------:|---------------:|--------------------------:|------------------------:|---------------------------:|
| budgets | Redis, кеш тёплый (hit) | 1.745 | 5.837 | 0.972 / ≈5.5 | 0.601 / ≈2.0 | - |
| budgets | Redis остановлен | 1.152 | 1.635 | - | - | 0.986 / ≈2.5 |
| report | Redis, кеш тёплый (hit) | 1.734 | 5.817 | 0.967 / ≈5.6 | 0.610 / ≈2.0 | - |
| report | Redis остановлен | 8.833 | 11.657 | - | - | 8.573 / ≈20.9 |

Путь попадания (среднее ревизия + `GET`): бюджеты 1.573 мс, отчёт 1.576 мс.

Значки ≈ у p95 серверных гистограмм - оценка линейной интерполяцией внутри широкого бакета (например, 10-25 мс для `source` отчёта), поэтому такое p95 может оказаться выше точного клиентского (у отчёта 20.9 против 11.657 мс). Точное p95 - в столбце «Клиент p95»; решение опирается на средние (`sum/count`).

| Кеш | (ревизия + `GET`) / `source` | Порог 0.8 | Решение |
|-----|-----------------------------:|-----------|---------|
| бюджеты | 1.573 / 0.986 = **1.60** | не меньше 0.8 | кеш выключен по умолчанию (`LEDGER_CACHE_BUDGETS=off`) |
| отчёт | 1.576 / 8.573 = **0.18** | - | кеш остаётся: попадание быстрее расчёта примерно в 5.4 раза |

**Вывод.** Список бюджетов (12 строк по индексу `(user_id, category)`) PostgreSQL отдаёт за 0.99 мс, а один запрос ревизии (0.97 мс) уже столько же стоит: кеш бюджетов оказался медленнее базы (1.60 при пороге 0.8; клиентская задержка 1.75 мс против 1.15 мс).
Поэтому кеш бюджетов по умолчанию выключен (`LEDGER_CACHE_BUDGETS=off`): `ListBudgets` в декораторе идёт прямо в inner, без ревизии и Redis (`TestCachedListBudgetsBypassesCache`). Код кеша остаётся (он требование задания): `LEDGER_CACHE_BUDGETS=on` включает его с ключом `budgets:<user>:r<ревизия>` и метками `cache="budgets"`, тесты обоих режимов есть (`TestOpenBudgetsCacheModes` через `app` на miniredis, `TestCachedListBudgetsAndRevision` и др. в `service`). Решение стоит пересмотреть, если списки бюджетов или задержка PostgreSQL заметно вырастут: тогда тот же замер с `LEDGER_CACHE_BUDGETS=on` покажет, окупается ли кеш.
Отчёт за 3 месяца по 2000 тратам считается 8.6 мс, попадание в кеш стоит 1.6 мс (отношение 0.18): при стопроцентном попадании это в 5.4 раза дешевле расчёта. Реальная экономия зависит от доли попаданий: промах стоит ревизия + `GET` + `source` + `SET`, поэтому кеш окупается при доле попаданий выше примерно (ревизия + `GET`) / `source`, около 18%. Цифра 82% - верхняя граница при 100% попаданий, а не фактическая экономия.
Оговорка: в прогоне «Redis остановлен» по отчёту одна из проб после паузы упёрлась в таймаут 300 мс (счётчик `error=1`, остальные 2999 запросов - `bypass`); на среднее `source` это не влияет, `source` считает только расчёты из базы.

**Воспроизведение** (из каталога `ledger`; контейнеры ниже поднимаются командами из этого блока; Redis для режима «остановлен» берётся отдельный и останавливается после старта ledger).
Для замера кеша бюджетов ledger запускается с `LEDGER_CACHE_BUDGETS=on`, без него `-method budgets` покажет только клиентские задержки пути из базы:

```sh
docker start cashapp-test-pg 2>/dev/null || docker run -d --name cashapp-test-pg -p 25432:5432 -e POSTGRES_PASSWORD=postgres postgres:17-alpine   # запустить, если остановлен, или создать
docker start cashapp-test-redis 2>/dev/null || docker run -d --name cashapp-test-redis -p 26379:6379 redis:7-alpine                                 # Redis режима 1
docker start bench-redis 2>/dev/null || docker run -d --name bench-redis -p 26380:6379 redis:7-alpine                                               # Redis режима 2
until docker exec cashapp-test-pg pg_isready -h 127.0.0.1 -U postgres -q; do sleep 1; done                        # дождаться готовности PostgreSQL
docker exec cashapp-test-pg psql -U postgres -c "create database cashapp_bench"
go build -o /tmp/ledger ./cmd/ledger && go build -o /tmp/loadbench ./cmd/loadbench
export DATABASE_URL="postgres://postgres:postgres@127.0.0.1:25432/cashapp_bench?sslmode=disable" REDIS_ADDR=127.0.0.1:26379 \
  LEDGER_GRPC_ADDR=127.0.0.1:50951 LEDGER_METRICS_ADDR=127.0.0.1:59090 LEDGER_CACHE_BUDGETS=on
/tmp/ledger -migrate &                                                  # режим 1: Redis работает
until curl -sf http://127.0.0.1:59090/metrics > /dev/null; do sleep 1; done   # дождаться запуска ledger (после миграций)
/tmp/loadbench -addr 127.0.0.1:50951 -metrics 127.0.0.1:59090 -seed      # 12 бюджетов и 2000 трат, пользователь 9001
for m in budgets report; do /tmp/loadbench -addr 127.0.0.1:50951 -metrics 127.0.0.1:59090 -method $m -n 3000 -c 8 -warmup 200; done
# режим 2: второй ledger на своём Redis, после старта остановить этот Redis и повторить цикл с адресами второго ledger
REDIS_ADDR=127.0.0.1:26380 LEDGER_GRPC_ADDR=127.0.0.1:50952 LEDGER_METRICS_ADDR=127.0.0.1:59091 /tmp/ledger &
until curl -sf http://127.0.0.1:59091/metrics > /dev/null; do sleep 1; done
docker stop bench-redis
for m in budgets report; do /tmp/loadbench -addr 127.0.0.1:50952 -metrics 127.0.0.1:59091 -method $m -n 3000 -c 8 -warmup 200; done
```

`loadbench` печатает клиентские задержки, приращения счётчиков чтений кеша (по ним видно режим: `hit=3000` или `bypass=3000`) и по гистограммам `ledger_cache_*` число наблюдений, среднее, p50 и p95. Перед нагрузкой `loadbench` один раз ждёт готовности ledger не дольше `-timeout` (30 с по умолчанию), поэтому запуск сразу после старта ledger не падает с `Unavailable`, а при недоступном ledger завершается за один `-timeout` (запросы нагрузки без ожидания падают сразу). Флаги: `-h`.
Цифры режима «кеш тёплый» по бюджетам воспроизводит цикл с `LEDGER_CACHE_BUDGETS=on`; в режиме 2 бюджеты и отчёт идут в обход Redis (`bypass`), поэтому там измеряется путь из базы.

## Тесты и покрытие

```sh
cd ledger  && go test -race ./...
cd auth    && go test -race ./...
cd gateway && go test -race ./...
```

Юнит-тесты работают без внешних сервисов: сервис ledger - на репозиториях в памяти (`ledgertest.NewInMemory()`), gRPC - на `bufconn`, Redis в тестах
`internal/app` - `miniredis`. Интеграционные тесты с PostgreSQL пропускаются, пока не задан DSN отдельной тестовой базы с применёнными миграциями
(таблицы очищаются перед каждым тестом). Интеграционные тесты Redis ledger пропускаются без `LEDGER_TEST_REDIS_ADDR`. `-race` требует cgo, поэтому на Windows без gcc удобно гонять тесты в контейнере `golang:1.26`.

```sh
createdb -h localhost -U postgres ledger_test
goose -dir ./ledger/migrations postgres "postgres://postgres:postgres@localhost:5432/ledger_test?sslmode=disable" up
cd ledger && LEDGER_TEST_DATABASE_URL="postgres://postgres:postgres@localhost:5432/ledger_test?sslmode=disable" go test -race ./...

createdb -h localhost -U postgres auth_test
goose -table auth_goose_db_version -dir ./auth/migrations postgres "postgres://postgres:postgres@localhost:5432/auth_test?sslmode=disable" up
cd auth && AUTH_TEST_DATABASE_URL="postgres://postgres:postgres@localhost:5432/auth_test?sslmode=disable" go test -race ./...
```

То же без локального Go, в Docker (из корня репозитория; без БД-тестов обойдитесь без переменных `*_TEST_DATABASE_URL`):

```sh
docker run --rm -v "$PWD:/src" -w /src/ledger -e CGO_ENABLED=1 golang:1.26 go test -race -count=1 ./...
docker run --rm -v "$PWD:/src" -w /src/gateway -e CGO_ENABLED=1 golang:1.26 go test -race -count=1 ./...
```

**Строгий режим.** Молчаливый пропуск в CI опасен: забытая переменная или недоступная база дали бы зелёный прогон без проверок. Поэтому при `LEDGER_TEST_REQUIRE_INTEGRATION=1` (ledger) и `AUTH_TEST_REQUIRE_INTEGRATION=1` (auth) отсутствие `*_TEST_DATABASE_URL` или `LEDGER_TEST_REDIS_ADDR` проваливает тест (`t.Fatal`), а `testdb.Main` завершает пакет с кодом 1 (ledger: `internal/testenv` и `internal/testdb`, `internal/redistest`; auth: `internal/testdb`). В gateway и hw1 интеграционных тестов нет. Тесты самого режима запускают тестовый бинарь подпроцессом: без режима `SKIP` и код 0, с режимом `FAIL` и код 1 (`testenv_test.go`, `testdb_test.go`, `redistest_test.go`).

**CI.** [.github/workflows/ci.yml](.github/workflows/ci.yml) (GitHub Actions) идёт на каждый pull request и на push в `main`; права только `contents: read`, устаревшие прогоны PR отменяются. Job `test`: сервисы `postgres:17-alpine` и `redis:7-alpine` с health-проверками, `gofmt -l` (вывод должен быть пустым), `go vet`, миграции тестовой базы goose `v3.30.2` (ledger и auth, как в Makefile), `go test -count=1 ./...` во всех четырёх модулях в строгом режиме и отдельно `go test -race ./...` для ledger. Job `smoke` (`scripts/compose-smoke.sh`, таймаут 20 минут) идёт отдельно, чтобы её падение было видно само по себе.

Что проверяется:

- **ledger**: домен и валидация; контракт-тест репозиториев (memory и pg проходят один набор); правило бюджета при параллельных вставках в PostgreSQL;
  конкурентный отчёт (отмена, отсутствие утечек горутин); пул импорта; CSV; кеш с ревизией пользователя (ключи, гонка запоздавшего `SET`, две реплики, пауза после ошибки Redis, метрики); `/metrics` и `LOG_LEVEL` в `cmd/ledger`; миграции (включая `00005_user_revisions`). gRPC-сервер на bufconn: все методы,
  коды ошибок с полем валидации, частичная сводка по мягкому дедлайну. **Контрактный тест** `ledgerclient/contract_test.go`: одни и те же сценарии
  (бюджеты, превышение, валидация, отчёт с процентом, bulk, CSV, отмена) выполняются против сервиса в процессе и против пары gRPC-сервер + клиент,
  результаты должны совпасть. Клиент: обратный перевод кодов, `ErrUnavailable` при недоступном сервере. `cmd/ledger` (сервер, health, остановка,
  миграции до старта), `cmd/healthcheck`; тест полноты proto: каждому методу `ledger.Service` соответствует RPC.
- **auth**: регистрация, вход, JWT (`token`), gRPC-сервер, репозитории memory и pg.
- **gateway**: все маршруты на сервисе в памяти и на fake-сервисе (коды 400/409/500/503/504, передача контекста, частичные сводки), JWT-middleware,
  auth-эндпоинты на fake-клиенте, Swagger и сверка `openapi.yaml` с роутером, конфигурация из env и сборка обработчика с ledger по gRPC (`main_test.go`).
- **arch-тесты** всех модулей: направление зависимостей; gateway импортирует из ledger только корневой пакет, `api/ledgerv1` и `ledgerclient`,
  из auth - только `api/authv1` и `token`, и (транзитивно, `go list -deps -test`) не тянет pgx, Redis, goose и `database/sql`.
- **изоляция и помесячный бюджет**: тесты сервиса, pg-репозитория, gRPC и HTTP (`isolation_test.go`, `repotest/monthly.go`), конкурентное добавление не превышает месячный лимит.
- **CSV выписок**: cp1251, BOM, `;` и табуляция, синонимы заголовков, форматы дат и сумм, пример `sheets/examples/bank-statement.csv`.
- **устойчивость**: ledger без Redis (в том числе на настоящем Redis под `CLIENT PAUSE`), быстрый 503 при молчащем ledger, `/ready`, предупреждение о заглушке `JWT_SECRET`, маппинг `RESOURCE_EXHAUSTED`.
- **hw1**: тест программы ДЗ 1.

Покрытие:

```sh
make cover                                  # cover.out в каждом модуле и в корне, процент по модулям и итог по всем
cd ledger  && go test ./... -coverprofile=cover.out && go tool cover -func=cover.out | tail -1
cd gateway && go test ./... -coverprofile=cover.out && go tool cover -html=cover.out -o cover.html
```

Профили `cover.out` лежат в репозитории: общий по всем модулям - [cover.out](cover.out) (68.2% операторов), по модулям - [ledger](ledger/cover.out) (67.7%), [auth](auth/cover.out) (52.0%),
[gateway](gateway/cover.out) (91.6%), [hw1](hw1/cover.out) (90.0%). Они сняты с тестовыми PostgreSQL и Redis; `make cover` их перезаписывает, `cover.html` - в `.gitignore`.

Покрытие по пакетам (`go test -cover`; ledger и auth - с тестовыми базами PostgreSQL, ledger - ещё и с тестовым Redis; значения ledger обновлены после доработки кеша):

| Пакет | Покрытие |
|-------|----------|
| `ledger` (публичный пакет) | 87.5% |
| `ledger/ledgertest` | 100.0% |
| `ledger/internal/loglevel`, `ledger/internal/metrics` | 100.0% |
| `ledger/internal/repository/memory` | 99.1% |
| `ledger/internal/service` | 97.2% |
| `ledger/ledgerclient` | 96.5% |
| `ledger/internal/grpcserver` | 96.5% |
| `ledger/internal/cache` | 97.5% |
| `ledger/internal/domain` | 93.9% |
| `ledger/cmd/healthcheck` | 92.0% |
| `ledger/internal/app` | 92.6% |
| `ledger/internal/repository/pg` | 91.6% |
| `ledger/internal/grpcconv` | 90.4% |
| `ledger/cmd/ledger` | 77.9% |
| `auth/internal/{domain,grpcserver,repository/memory,repository/pg}` | 100.0% |
| `auth/internal/service` | 93.6% |
| `auth/token` | 95.0% |
| `gateway/internal/api` | 98.3% |
| `gateway` (main, сборка обработчика) | 55.8% |
| `hw1` | 90.0% |

Сгенерированный код `api/ledgerv1` исполняют тесты сервера и клиента, а не тесты самого пакета (1.4% у пакета), поэтому итог `go tool cover -func` по модулю ledger
без `-coverpkg` ниже суммы по пакетам: `make cover` печатает фактические проценты по модулям.

## Google Sheets

Google-таблица с Apps Script - клиент API (UI проекта): вход по email и паролю, отправка трат и бюджетов, загрузка транзакций, построение отчёта с подсветкой
перерасхода и диаграммой. Скрипт - [sheets/Code.gs](sheets/Code.gs) (манифест - [sheets/appsscript.json](sheets/appsscript.json)), примеры данных - `sheets/examples/`
(`budgets.csv`, `transactions.csv`, `bank-statement.csv`).

Как получить рабочую таблицу за несколько минут (подробно - [sheets/README.md](sheets/README.md)):

1. Поднять стенд и открыть gateway наружу: Apps Script работает на серверах Google и до `localhost` не достучится. Нужен VPS либо временный туннель
   `cloudflared tunnel --url http://localhost:8080` ([gateway/README_DEPLOY.md](gateway/README_DEPLOY.md#временный-публичный-адрес-для-google-sheets)).
2. Создать таблицу, **Расширения - Apps Script**, вставить `Code.gs` и `appsscript.json`, обновить страницу: появится меню **Cashapp**.
3. **Cashapp - Настройки API** (адрес стенда), **Зарегистрироваться**, **Создать листы-шаблоны**, затем **Отправить транзакции**, **Отправить бюджеты**, **Построить отчёт**.

Операции таблицы: создать транзакции и бюджеты (`POST /api/transactions/bulk`, `POST /api/budgets`), получить отчёт в лист (`GET /api/reports/summary`),
выгрузить транзакции (`GET /api/transactions/export.csv`). Пошаговая демонстрация сценария «внёс траты в таблицу - нажал «Построить отчёт» - получил лист с отчётом
и анализом трат» с ожидаемыми числами - [docs/demo.md](docs/demo.md).

## Живая демонстрация для проверки

- Публичный адрес API на VPS: https://go-cashapp.zelentsov.dev (`/ping`, `/ready`, Swagger UI `/swagger/`).
- Настроенная Google-таблица (просмотр по ссылке): [Cashapp - аналитика личных трат](https://docs.google.com/spreadsheets/d/1FR-KRaI957M_2bIwwMBAu-0fTwpA8M2wwSZyqtRIymw/edit?usp=sharing). Apps Script в ней подключён к API на VPS. Чтобы нажимать пункты меню Cashapp, сделайте копию: Файл → Создать копию (скрипт копируется вместе с таблицей), затем Cashapp → Настройки API: `https://go-cashapp.zelentsov.dev` (адрес хранится в свойствах документа и при копировании может не перенестись), затем Cashapp → Зарегистрироваться.
- Сценарий «внёс бюджеты и траты - отправил - построил отчёт» прогнан в этой таблице на стенде VPS, скриншоты каждого шага - в [docs/demo.md](docs/demo.md#живая-таблица-на-стенде-vps).

## Демо

[docs/demo.md](docs/demo.md): стенд, регистрация и вход, 401 без токена, загрузка 22 трат за сентябрь (из таблицы или CSV) и 6 бюджетов,
отчёт с процентом использования бюджета и анализом трат, `cache miss`/`cache hit` в логах ledger (`LEDGER_LOG_LEVEL=debug`) и в `/metrics`, экспорт CSV, 409 при превышении бюджета.

## Соответствие критериям итогового проекта

Формулировки критериев - из правил приёма итогового проекта; в колонке «Как проверить» - команды из этого README (`$TOKEN` получен как в [быстром старте](#быстрый-старт-docker-compose)).

| # | Критерий | Где сделано | Как проверить |
|---|----------|-------------|---------------|
| 1 | **Репозиторий и запуск.** README и `.env`(`.example`); локально поднимается Docker Compose (db + gateway); `GET /ping` отвечает; в README Swagger/OpenAPI либо чёткие cURL-примеры основных эндпоинтов | этот README ([быстрый старт](#быстрый-старт-docker-compose)), [.env.example](.env.example), [docker-compose.yml](docker-compose.yml) (db, redis, ledger, auth, gateway с healthcheck), [gateway/README.md](gateway/README.md#примеры-curl) (cURL-примеры), Swagger UI `/swagger/` ([openapi.yaml](gateway/api/openapi.yaml)), [gateway/README_DEPLOY.md](gateway/README_DEPLOY.md) | `make env && docker compose up -d --build`, `curl localhost:8080/ping`, `curl localhost:8080/ready`, `bash scripts/compose-smoke.sh` |
| 2 | **Базовое API.** POST/GET `/api/budgets` и POST/GET `/api/transactions` с валидацией и единым JSON-форматом ошибок; корректные коды (201, 400, 500) | `gateway/internal/api` (handlers, DTO, `respond.go`), валидация в `ledger/internal/domain`; ошибки везде `{"error":"..."}` | cURL из [gateway/README.md](gateway/README.md#примеры-curl); `POST /api/transactions` с `"amount":-1` - 400 `amount must be positive`; `cd gateway && go test ./...` |
| 3 | **PostgreSQL + миграции.** Схема миграциями Goose, данные реально в БД, upsert бюджета по категории, данные переживают перезапуск | [ledger/migrations](ledger/migrations) и [auth/migrations](auth/migrations) (goose, встроены в бинари, `-migrate` при старте; `make migrate-up`/`migrate-down`), `ledger/internal/repository/pg` (`ON CONFLICT (user_id, category)`) | `docker compose down && docker compose up -d` - данные в томе `pgdata` на месте; повторный `POST /api/budgets` меняет лимит, а не создаёт строку; `docker compose exec db psql -U postgres cashapp -c 'select * from budgets'` |
| 4 | **Бизнес-правило, отчёт и CSV-экспорт.** Превышение лимита - транзакция отклоняется (конфликтный код, запись не создаётся); `GET /api/reports/summary?from=YYYY-MM-DD&to=YYYY-MM-DD`; простой экспорт в CSV | правило бюджета в `ledger/internal/service` (проверка и вставка под `FOR UPDATE`, [помесячный лимит](#помесячный-бюджет)); отчёт с `total`, `budget`, `percent_of_budget`; `GET /api/transactions/export.csv` | `POST /api/transactions` сверх лимита - 409 `budget exceeded`, в `GET /api/transactions` записи нет; `curl "localhost:8080/api/reports/summary?from=2025-09-01&to=2025-09-30" -H "Authorization: Bearer $TOKEN"`; `curl -o transactions.csv localhost:8080/api/transactions/export.csv -H "Authorization: Bearer $TOKEN"` |
| 5 | **Тестирование.** Table-driven unit-тесты домена и базовые HTTP-тесты хендлеров; тесты зелёные, сформирован `cover.out` | табличные тесты на testify во всех модулях, интеграционные с PostgreSQL, bufconn, контрактные; [Тесты и покрытие](#тесты-и-покрытие), таблица покрытия | `make test`, [cover.out](cover.out) в корне и в каждом модуле, `make cover` создаёт их заново, `go test -race ./...` в docker |
| 6 | **Redis-кеш отчёта.** В Ledger кешируется результат отчёта по периоду с TTL; демонстрируется cache hit/miss (повторный вызов/логи) | `ledger/internal/service/cached.go`, `ledger/internal/cache` ([раздел Redis](#redis-экзамен-нереляционные-базы-данных)): ключ `report:summary:<user>:r<ревизия>:<from>:<to>`, TTL 30 секунд, сброс записью через ревизию пользователя (без `SCAN`), метрики hit/miss/error | дважды `GET /api/reports/summary` с теми же датами, затем `curl 127.0.0.1:9090/metrics \| grep ledger_cache` (miss и hit растут на 1 за первый и второй запрос) или, при `LEDGER_LOG_LEVEL=debug`, `docker compose logs ledger \| grep cache` |
| 7 | **gRPC-разделение.** Ledger - отдельный процесс (gRPC-сервер), Gateway - gRPC-клиент; все HTTP-эндпоинты проксируются в Ledger; корректный маппинг gRPC-ошибок в HTTP; ledger в compose | [proto/ledger/v1/ledger.proto](proto/ledger/v1/ledger.proto), `ledger/internal/grpcserver`, `ledger/cmd/ledger`, `ledger/ledgerclient` (контрактный тест), `gateway/main.go`, `gateway/internal/api/respond.go` (400/409/503/504/500), сервис `ledger` в compose; [раздел gRPC](#grpc) | `docker compose ps` (ledger healthy), `grpcurl -plaintext localhost:50051 list`; `docker compose stop ledger` - 503 `ledger service unavailable` и `/ready` 503 |
| 8 | **JWT.** Минимальный поток получения токена и middleware проверки в Gateway; защищены прикладные эндпоинты; секреты и настройки из env; в README пример вызова защищённого API | auth (`/api/auth/register`, `/api/auth/login`, bcrypt, JWT HS256), `gateway/internal/api/jwt.go` (`RequireJWT`), `JWT_SECRET` только из env (обязателен, от 32 байт), `.env` в `.gitignore` и `.dockerignore`; пример с `Authorization: Bearer $TOKEN` - в [быстром старте](#быстрый-старт-docker-compose) | `curl -i localhost:8080/api/transactions` - 401 `missing or invalid token`; с токеном - 200 |
| 9 | **Google Таблицы.** Рабочая таблица с Apps Script, минимум две операции (например, создать транзакцию и получить отчёт в лист); скрипты и шаги подключения описаны в README | [sheets/Code.gs](sheets/Code.gs), [sheets/README.md](sheets/README.md), раздел [Google Sheets](#google-sheets); операции: отправить транзакции, отправить бюджеты, построить отчёт в лист, загрузить транзакции | [живая таблица](https://docs.google.com/spreadsheets/d/1FR-KRaI957M_2bIwwMBAu-0fTwpA8M2wwSZyqtRIymw/edit?usp=sharing) со скриншотами в [docs/demo.md](docs/demo.md#живая-таблица-на-стенде-vps): внести траты в таблицу, **Cashapp - Построить отчёт** |
| 10 | **CSV-импорт или bulk.** Импорт CSV-транзакций (валидация, отчёт об ошибках) или конкурентный `/api/transactions/bulk` (worker-pool без гонок под `-race`, корректная отмена через context) со сводкой результата | реализованы оба: `POST /api/transactions/import` (в том числе банковские выписки, [форматы](#форматы-csv-импорта)) и `POST /api/transactions/bulk?workers=N`; пул воркеров `ledger/internal/service/import.go` | `curl -X POST "localhost:8080/api/transactions/import" -H "Authorization: Bearer $TOKEN" --data-binary @sheets/examples/bank-statement.csv` - сводка `accepted/rejected/errors` с номерами строк; `go test -race` в ledger; отмена по `ctx` - `import_test.go` и 504 с частичной сводкой |

## Домашние задания

| ДЗ | Что сделано |
|----|-------------|
| 1  | [hw1/](hw1/README.md): отдельный модуль, программа печатает имя пользователя из переменной окружения, аргументы CLI и `runtime.Version()`, тест |
| 2-3 | транзакции и бюджеты в памяти, проверка лимита, `LoadBudgets(ctx, svc, userID, r io.Reader)` (JSON-массив бюджетов через `SetBudget`; демо `ledger/cmd/demo` читает `budgets.json` через `os.Open` и `bufio.NewReader`) |
| 4  | интерфейс `Validatable`, `Validate()` у `Transaction` и `Budget`, `CheckValid`, валидация перед сохранением |
| 5  | HTTP-слой gateway: DTO, маршруты `/api`, коды 400/409/500, middleware логирования и `Content-Type` |
| 6  | unit-тесты домена и тесты HTTP через `httptest`, покрытие |
| 7  | PostgreSQL и миграции goose, кеш Redis для отчёта и списка бюджетов, эндпоинт `/api/reports/summary` |
| 8  | чистая архитектура: domain, repository, service, app; интерфейсы репозиториев и `ledger.Service`, фабрики `ledgerapp.New` и `ledgerapp.NewInMemory`, gateway работает через интерфейс сервиса и не тянет драйверы БД (arch-тесты по `go list -deps`) |
| 9  | конкурентный отчёт по категориям (горутины, `sync.WaitGroup`, `ctx`), heartbeat на `time.Ticker`, middleware таймаута (504), `REQUEST_TIMEOUT` |
| 10 | worker-pool пакетного импорта: каналы jobs/results, `sync.WaitGroup`, отдельный коллектор, счётчики на `atomic`, отмена по `ctx`, `POST /api/transactions/bulk` с частичной сводкой и 504 |
| 11 | Docker: multi-stage Dockerfile, docker-compose, healthcheck, `depends_on` с `service_healthy`, `.dockerignore`, скрипт проверки стенда |
| 12 | gRPC (вместо `Empty` из задания `ListTransactions` и `ListBudgets` принимают сообщения с `user_id`: так данные изолированы по пользователям): [proto/ledger/v1/ledger.proto](proto/ledger/v1/ledger.proto) и [proto/auth/v1/auth.proto](proto/auth/v1/auth.proto) в корне, сервер ledger и клиент в gateway, маппинг кодов gRPC в HTTP, `GET /ready` и graceful shutdown, [Makefile](#makefile) (build, test, migrate-up/down, compose-up/down, logs, proto), env в [README](#переменные-окружения), [gateway/README_DEPLOY.md](gateway/README_DEPLOY.md) |
| итоговый проект | сервис auth (gRPC, JWT, bcrypt) и JWT-middleware в gateway; ledger - отдельный gRPC-сервер, gateway - его клиент (`ledgerclient`, частичная сводка импорта, 503); изоляция данных пользователей; помесячный бюджет и отчёт с процентом от бюджета; импорт (в том числе банковских выписок) и экспорт CSV; Swagger UI без CDN; Google Sheets; стенд compose из пяти сервисов с миграциями при старте; `.env.example`; демо-сценарий |
