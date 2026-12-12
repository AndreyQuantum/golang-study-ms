# golang-study

Итоговый проект курса «Язык Go»: сервис учёта личных финансов из трёх Go-сервисов. Траты и бюджеты по категориям, отчёт за период
с процентом использования бюджета, пакетный импорт, импорт и экспорт CSV, регистрация и вход по JWT, Google-таблица как клиент API.

| Сервис    | Что делает |
|-----------|------------|
| `gateway` | HTTP API на chi (`:8080`): REST-эндпоинты, проверка JWT, Swagger UI. С PostgreSQL и Redis сам не работает: данные идут в ledger, регистрация и вход - в auth, оба по gRPC. |
| `ledger`  | gRPC-сервис `ledger.v1.LedgerService` (`:50051`): транзакции и бюджеты с проверкой лимита, конкурентный отчёт, импорт пулом воркеров, CSV. PostgreSQL и кеш отчётов и бюджетов в Redis. |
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
                │ gateway  :8080 (HTTP)    │   /ping, /swagger/, /api/auth/*, /api/* (Bearer)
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
        └───────┘  │ users (auth)                 │
                   └──────────────────────────────┘
```

- HTTP-слой gateway работает с интерфейсом `ledger.Service`. В стенде его реализует gRPC-клиент `ledgerclient.New(conn)`, в тестах - сервис в памяти
  `ledger.NewInMemory()`. Клиент возвращает те же доменные ошибки (`ledger.ErrBudgetExceeded`, `*ledger.ValidationError`, `context.DeadlineExceeded`),
  поэтому все HTTP-эндпоинты проксируются в ledger без изменений в handlers, а ошибки gRPC переводятся в HTTP-коды:
  `INVALID_ARGUMENT` - 400, `FAILED_PRECONDITION` - 409, `DEADLINE_EXCEEDED`/`CANCELED` - 504, `UNAVAILABLE` - 503, остальное - 500.
- Регистрация и вход - вызовы `auth.v1.AuthService`. Выданный JWT gateway проверяет сам пакетом `auth/token` тем же `JWT_SECRET`, без похода в auth на каждый запрос.
- Ledger и auth работают с одной базой `cashapp` и применяют свои миграции при старте (`-migrate`): у ledger таблица версий goose `goose_db_version`,
  у auth - `auth_goose_db_version`.
- Внутри ledger и auth - слои domain, repository, service, app и транспорт grpcserver; направление зависимостей проверяют arch-тесты (`*/arch_test.go`).

## Структура

```
docker-compose.yml             стенд: db, redis, ledger, auth, gateway
.env.example                   секрет JWT, TTL токена, таймаут, порты; скопировать в .env
.dockerignore                  что не попадает в контекст сборки (в том числе .env)
scripts/compose-smoke.sh       проверка стенда compose от сборки до graceful shutdown
docs/demo.md                   демо-сценарий: таблица -> API -> отчёт с анализом трат
sheets/                        Google Sheets: Apps Script (Code.gs), манифест, примеры CSV (examples/)
ledger/
  ledger.go                    публичный пакет: алиасы типов, Service, New, NewInMemory, Migrate, ErrBudgetExceeded
  api/ledgerv1/                gRPC-контракт ledger.proto и сгенерированный код (go generate ./api/ledgerv1)
  ledgerclient/                публичный gRPC-клиент: ledger.Service поверх ledger.v1 (им пользуется gateway)
  internal/domain/             сущности, валидация, Money, ошибки, интерфейсы репозиториев, импорт и формат CSV
  internal/service/            бизнес-логика: правило бюджета, конкурентный отчёт, пул импорта, CSV, кеш-декоратор
  internal/repository/         pg (PostgreSQL), memory (в памяти), repotest (общий контракт-тест)
  internal/grpcserver/         LedgerService: перевод ошибок в коды gRPC, частичная сводка импорта, health, reflection
  internal/grpcconv/           доменные типы <-> сообщения ledger.v1 (общий для сервера и клиента)
  internal/app/                фабрики New (PostgreSQL + Redis), NewInMemory, Migrate
  internal/{db,cache,testdb}/  pgx, go-redis, хелперы интеграционных тестов
  migrations/                  SQL-миграции goose, встроены в бинарь (embed)
  cmd/ledger/                  gRPC-сервер ledger (-migrate)
  cmd/healthcheck/             проверка grpc.health.v1 для healthcheck контейнеров ledger и auth
  cmd/demo/                    демо-программа ранних ДЗ (работает с базой напрямую, без gRPC)
  Dockerfile
auth/
  api/authv1/                  gRPC-контракт auth.proto и сгенерированный код
  token/                       публичный пакет: выпуск и проверка JWT (им проверяет токены gateway)
  internal/                    domain, service, repository, grpcserver, app, db, testdb
  migrations/                  миграция таблицы users (таблица версий auth_goose_db_version)
  cmd/auth/                    gRPC-сервер auth (-migrate)
  Dockerfile
gateway/
  main.go                      конфигурация из env, gRPC-клиенты ledger и auth, HTTP-сервер, graceful shutdown
  api/                         openapi.yaml (встроена в бинарь) для Swagger UI
  internal/api/                роутер, handlers, DTO, middleware (логирование, Content-Type, таймаут, JWT), auth, bulk, CSV, Swagger
  Dockerfile
```

## Быстрый старт (Docker Compose)

Нужны Docker и Docker Compose. Команды выполняются из корня репозитория.

```sh
cp .env.example .env
# в .env замените JWT_SECRET на случайную строку: openssl rand -hex 32
docker compose up -d --build
docker compose ps            # db, redis, ledger, auth, gateway - healthy
curl http://localhost:8080/ping
# {"message":"pong"}
```

Compose поднимает пять сервисов: `db` (PostgreSQL 17), `redis` (Redis 7), `ledger` и `auth` (собираются из своих Dockerfile, стартуют с `-migrate`
и ждут `healthy` у db и redis) и `gateway` (ждёт `healthy` у ledger и auth). Миграции применяются автоматически, отдельный шаг с goose не нужен.
Без `JWT_SECRET` в `.env` или окружении `docker compose` откажется запускаться с подсказкой.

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
docker compose logs ledger | grep cache     # cache miss / cache hit отчёта
docker compose down                         # данные остаются в томе
docker compose down -v                      # удалить и данные
```

Порты на хосте задаются в `.env`: `GATEWAY_PORT` (8080), `LEDGER_PORT` (50051), `AUTH_PORT` (50052), `DB_PORT` (5432), `REDIS_PORT` (6379).
Ledger и auth проброшены наружу, чтобы к ним можно было обратиться через grpcurl (см. [gRPC](#grpc)).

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

`bash scripts/compose-smoke.sh` собирает образы, поднимает стенд отдельным проектом compose `finalsmoke` на портах 15432, 16379, 18080, 15051 и 15052
(со своим случайным `JWT_SECRET`) и проверяет: healthy всех сервисов, миграции обоих сервисов, `/ping`, Swagger, grpc health, 401 без токена,
регистрацию и вход, все эндпоинты с токеном (в том числе 409, 400, bulk, импорт и экспорт CSV), отчёт с `percent_of_budget`, `cache miss` и `cache hit`
в логах ledger, 503 при остановленном ledger и восстановление после перезапуска, graceful shutdown gateway, ledger и auth. В конце удаляет только свой проект;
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
503 `{"error":"ledger service unavailable"}` или `{"error":"auth service unavailable"}`. Ctrl+C (SIGINT) или SIGTERM останавливают каждый сервис штатно.

Схему можно применить и goose CLI (`go install github.com/pressly/goose/v3/cmd/goose@latest`):
`goose -dir ./ledger/migrations postgres "$DATABASE_URL" up` и `goose -table auth_goose_db_version -dir ./auth/migrations postgres "$DATABASE_URL" up`.

## Переменные окружения

Секрет (`JWT_SECRET`) и настройки берутся только из окружения; в compose - из `.env` (образец - [.env.example](.env.example)). `.env` в git не попадает.

**gateway**

| Переменная        | По умолчанию      | Описание |
|-------------------|-------------------|----------|
| `JWT_SECRET`      | —                 | **обязателен**, не короче 32 байт, тот же, что у auth; иначе gateway не стартует и пишет причину |
| `LEDGER_ADDR`     | `localhost:50051` | адрес gRPC ledger |
| `AUTH_ADDR`       | `localhost:50052` | адрес gRPC auth |
| `HTTP_ADDR`       | `:8080`           | адрес HTTP-сервера |
| `REQUEST_TIMEOUT` | `2s`              | таймаут запроса, длительность Go (`500ms`, `2s`); неверное значение - gateway не стартует |

**ledger**

| Переменная         | По умолчанию     | Описание |
|--------------------|------------------|----------|
| `LEDGER_GRPC_ADDR` | `:50051`         | адрес gRPC-сервера |
| `DATABASE_URL`     | —                | полный DSN PostgreSQL, приоритетнее `DB_*` |
| `DB_HOST`, `DB_PORT`, `DB_USER`, `DB_PASS`, `DB_NAME` | `localhost`, `5432`, `postgres`, `postgres`, `cashapp` | части DSN, `sslmode=disable` |
| `REDIS_ADDR`       | `localhost:6379` | адрес Redis |
| `REDIS_DB`, `REDIS_PASSWORD` | `0`, пусто | номер базы и пароль Redis |

**auth**

| Переменная       | По умолчанию | Описание |
|------------------|--------------|----------|
| `AUTH_GRPC_ADDR` | `:50052`     | адрес gRPC-сервера |
| `DATABASE_URL` / `DB_*` | как у ledger | PostgreSQL |
| `JWT_SECRET`     | —            | **обязателен**, не короче 32 байт |
| `JWT_TTL`        | `24h`        | время жизни токена |

**compose** (`.env`): `JWT_SECRET` (обязателен), `JWT_TTL`, `REQUEST_TIMEOUT` и порты на хосте `DB_PORT`, `REDIS_PORT`, `GATEWAY_PORT`, `LEDGER_PORT`, `AUTH_PORT`.
Внутри сети compose сервисы обращаются друг к другу по именам: `db:5432`, `redis:6379`, `ledger:50051`, `auth:50052`.

## API

Документация - Swagger UI: http://localhost:8080/swagger/ (спецификация - `GET /swagger/openapi.yaml`, файл [gateway/api/openapi.yaml](gateway/api/openapi.yaml)).
Подробное описание и примеры - [gateway/README.md](gateway/README.md).

| Метод  | Путь | Доступ | Описание |
|--------|------|--------|----------|
| `GET`  | `/ping` | публичный | `{"message":"pong"}` |
| `GET`  | `/swagger/`, `/swagger/openapi.yaml` | публичный | Swagger UI и спецификация |
| `POST` | `/api/auth/register` | публичный | регистрация `{"email","password"}`, 201 |
| `POST` | `/api/auth/login` | публичный | вход, ответ `{"access_token","token_type":"Bearer","expires_in"}` |
| `POST`, `GET` | `/api/transactions` | Bearer | добавить транзакцию (201, 409 при превышении бюджета) / список, новые сверху |
| `POST` | `/api/transactions/bulk?workers=N` | Bearer | пакетный импорт JSON-массива пулом воркеров, сводка с `index` |
| `POST` | `/api/transactions/import?workers=N` | Bearer | импорт CSV-файла, сводка с номерами строк `line` |
| `GET`  | `/api/transactions/export.csv` | Bearer | экспорт всех транзакций в CSV |
| `POST`, `GET` | `/api/budgets` | Bearer | создать или обновить бюджет категории / список |
| `GET`  | `/api/reports/summary?from=YYYY-MM-DD&to=YYYY-MM-DD` | Bearer | суммы по категориям, `budget` и `percent_of_budget` у категорий с бюджетом |

Ошибки - `{"error":"текст"}`: 400 (валидация, неверный JSON или CSV), 401 (нет токена или он неверный; при входе - неверные email или пароль), 404, 405,
409 (`budget exceeded`, `user already exists`), 500, 503 (ledger или auth недоступен), 504 (`request timeout`; у bulk и импорта CSV - с частичной сводкой).

## gRPC

Контракты: [ledger/api/ledgerv1/ledger.proto](ledger/api/ledgerv1/ledger.proto) (`ledger.v1.LedgerService`: `SetBudget`, `ListBudgets`, `AddTransaction`,
`ListTransactions`, `GetReportSummary`, `ImportTransactions`, `ExportTransactionsCSV`, `ImportTransactionsCSV`) и
[auth/api/authv1/auth.proto](auth/api/authv1/auth.proto) (`auth.v1.AuthService`: `Register`, `Login`, `ValidateToken`). Деньги - `double`, даты - строки `YYYY-MM-DD`.
Оба сервера отдают `grpc.health.v1.Health` и reflection, поэтому grpcurl работает без proto-файлов
(`go install github.com/fullstorydev/grpcurl/cmd/grpcurl@latest`):

```sh
grpcurl -plaintext localhost:50051 list
grpcurl -plaintext localhost:50051 grpc.health.v1.Health/Check
# {"status": "SERVING"}
grpcurl -plaintext -d '{"budget":{"category":"еда","limit":500}}' localhost:50051 ledger.v1.LedgerService/SetBudget
grpcurl -plaintext -d '{"transaction":{"amount":450,"category":"еда","description":"ланч","date":"2025-09-10"}}' \
  localhost:50051 ledger.v1.LedgerService/AddTransaction
# {"transaction": {"id": "1", "amount": 450, "category": "еда", "description": "ланч", "date": "2025-09-10"}}
grpcurl -plaintext -d '{"transaction":{"amount":100,"category":"еда","date":"2025-09-11"}}' localhost:50051 ledger.v1.LedgerService/AddTransaction
# ERROR: Code: FailedPrecondition  Message: budget exceeded
grpcurl -plaintext -d '{"from":"2025-09-01","to":"2025-09-30"}' localhost:50051 ledger.v1.LedgerService/GetReportSummary
# {"from": "2025-09-01", "to": "2025-09-30", "total": 450, "categories": [{"category": "еда", "total": 450, "budget": 500, "percentOfBudget": 90}]}

grpcurl -plaintext -d '{"email":"demo@example.com","password":"secret123"}' localhost:50052 auth.v1.AuthService/Login
```

Коды ошибок ledger: `INVALID_ARGUMENT` - ошибка валидации (сообщение - текст ошибки, поле - в деталях `google.rpc.BadRequest`), `FAILED_PRECONDITION` -
`budget exceeded`, `DEADLINE_EXCEEDED` и `CANCELED`, `INTERNAL` - `internal error` (подробности только в логе ledger). Отказы импорта по элементам приходят
в сводке с видом ошибки (`VALIDATION`, `BUDGET_EXCEEDED`, `OTHER`), и клиент восстанавливает по нему `ledger.ErrBudgetExceeded` и `*ledger.ValidationError`.

**Частичная сводка импорта через gRPC.** Ответ, отправленный после дедлайна вызова, до клиента уже не дойдёт. Поэтому `ledgerclient` передаёт в запросе
импорта мягкий дедлайн `soft_timeout_ms` - 90% оставшегося времени (не меньше 20 мс). Ledger прерывает импорт по нему и возвращает обычный ответ
со сводкой обработанного и `interrupted = true`; клиент отдаёт эту сводку вместе с `context.DeadlineExceeded`, а gateway отвечает 504 с частичной сводкой.
Принятые элементы остаются в базе.

Пересборка кода из proto: `cd ledger && go generate ./api/ledgerv1`, `cd auth && go generate ./api/authv1` (нужны `protoc`, `protoc-gen-go`,
`protoc-gen-go-grpc` в `PATH`).

## Как устроен ledger

**Правило бюджета.** Транзакция в категории с бюджетом принимается, только если сумма трат категории вместе с ней не превышает лимит. Проверка и вставка
идут в одной транзакции БД под `SELECT ... FOR UPDATE` строки бюджета, поэтому параллельные запросы не превышают лимит вместе. Деньги сравниваются
в целых центах (`domain.Money`). Категория без бюджета не ограничена.

**Кеш (Redis).** Отчёт кешируется под ключом `report:summary:<from>:<to>` на 30 секунд, список бюджетов - под `budgets:all`. В логе ledger:
`cache miss report:summary:2025-09-01:2025-09-30` при первом запросе, `cache hit ...` при повторном. После успешных `AddTransaction`, `SetBudget` и импорта
(bulk и CSV) с принятыми элементами все ключи `report:summary:*` удаляются обходом `SCAN` + `DEL` (без блокирующего `KEYS`), после `SetBudget` - и `budgets:all`.
Ошибки Redis только логируются: запрос выполняется напрямую через PostgreSQL.

**Конкурентный отчёт.** Без кеша: список категорий с тратами за период, затем горутина на категорию под `sync.WaitGroup` (не больше 8 одновременных
запросов к БД, каждая пишет в свой слот среза), после чего категории объединяются с бюджетами. Отмена `ctx` останавливает воркеров и прерывает запросы
в PostgreSQL; отменённый отчёт в кеш не пишется (подробно - [ledger/README.md](ledger/README.md#отчёт)). Пока идёт расчёт, фоновая горутина на `time.Ticker` пишет heartbeat в лог. Процент от бюджета =
потрачено / бюджет * 100, округление до 2 знаков; `budget` и `percent_of_budget` есть только у категорий с бюджетом, бюджет без трат даёт 0.

**Пакетный импорт.** Пул воркеров: продюсер кладёт элементы в канал jobs, `workers` воркеров (1..32, по умолчанию 4) вызывают `AddTransaction`,
результаты собирает отдельный коллектор, счётчики - `atomic`. Каждый элемент проходит то же правило бюджета; пакет целиком не откатывается; ошибки в сводке
отсортированы по индексу. При отмене - частичная сводка и ошибка с причиной из `ctx`. Не больше 1000 элементов.

**CSV.** Экспорт - `id,date,category,amount,description`, новые сверху. Импорт: заголовок обязателен, колонки ищутся по имени без учёта регистра
(обязательны `date`, `category`, `amount`), BOM и пустые строки пропускаются, не больше 1000 строк данных; ошибки файла - 400, ошибки строк - в сводке
с номером строки файла (`line`, заголовок - строка 1). Подробности - [ledger/README.md](ledger/README.md#csv).

**Таймауты.** Middleware gateway ставит дедлайн `REQUEST_TIMEOUT` на каждый запрос; контекст уходит в gRPC-вызов (дедлайн передаётся ledger и auth)
и дальше в запросы к PostgreSQL. Истёкший дедлайн или отключение клиента - 504 `{"error":"request timeout"}` на любом эндпоинте:

```sh
cd gateway && REQUEST_TIMEOUT=100ms JWT_SECRET=... go run .
curl -s -X POST "http://localhost:8080/api/transactions/bulk?workers=1" -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" --data-binary @big.json        # 1000 транзакций
# 504 {"error":"request timeout","accepted":201,"rejected":0,"errors":[]}
```

## Тесты и покрытие

```sh
cd ledger  && go test -race ./...
cd auth    && go test -race ./...
cd gateway && go test -race ./...
```

Юнит-тесты работают без внешних сервисов: сервис ledger - на репозиториях в памяти (`ledger.NewInMemory()`), gRPC - на `bufconn`, Redis в тестах
`internal/app` - `miniredis`. Интеграционные тесты с PostgreSQL пропускаются, пока не задан DSN отдельной тестовой базы (таблицы очищаются перед каждым тестом):

```sh
createdb -h localhost -U postgres cashapp_test
goose -dir ./ledger/migrations postgres "postgres://postgres:postgres@localhost:5432/cashapp_test?sslmode=disable" up
cd ledger && LEDGER_TEST_DATABASE_URL="postgres://postgres:postgres@localhost:5432/cashapp_test?sslmode=disable" go test -race ./...

createdb -h localhost -U postgres auth_test
cd auth && AUTH_TEST_DATABASE_URL="postgres://postgres:postgres@localhost:5432/auth_test?sslmode=disable" go test -race ./...
```

Что проверяется:

- **ledger**: домен и валидация; контракт-тест репозиториев (memory и pg проходят один набор); правило бюджета при параллельных вставках в PostgreSQL;
  конкурентный отчёт (отмена, отсутствие утечек горутин); пул импорта; CSV; сброс кеша (SCAN, а не KEYS); миграции. gRPC-сервер на bufconn: все методы,
  коды ошибок с полем валидации, частичная сводка по мягкому дедлайну. **Контрактный тест** `ledgerclient/contract_test.go`: одни и те же сценарии
  (бюджеты, превышение, валидация, отчёт с процентом, bulk, CSV, отмена) выполняются против сервиса в процессе и против пары gRPC-сервер + клиент,
  результаты должны совпасть. Клиент: обратный перевод кодов, `ErrUnavailable` при недоступном сервере. `cmd/ledger` (сервер, health, остановка,
  миграции до старта), `cmd/healthcheck`; тест полноты proto: каждому методу `ledger.Service` соответствует RPC.
- **auth**: регистрация, вход, JWT (`token`), gRPC-сервер, репозитории memory и pg.
- **gateway**: все маршруты на сервисе в памяти и на fake-сервисе (коды 400/409/500/503/504, передача контекста, частичные сводки), JWT-middleware,
  auth-эндпоинты на fake-клиенте, Swagger и сверка `openapi.yaml` с роутером, конфигурация из env и сборка обработчика с ledger по gRPC (`main_test.go`).
- **arch-тесты** всех модулей: направление зависимостей; gateway импортирует из ledger только корневой пакет, `api/ledgerv1` и `ledgerclient`,
  из auth - только `api/authv1` и `token`, и не импортирует pgx, Redis и `database/sql`.

Покрытие:

```sh
cd ledger  && go test ./... -coverprofile=cover.out && go tool cover -func=cover.out | tail -1
cd gateway && go test ./... -coverprofile=cover.out && go tool cover -html=cover.out -o cover.html
```

`cover.out` и `cover.html` - в `.gitignore`. Покрытие по пакетам (ledger - с `LEDGER_TEST_DATABASE_URL`):

| Пакет | Покрытие |
|-------|----------|
| `ledger` (публичный пакет) | 100.0% |
| `ledger/internal/service` | 98.9% |
| `ledger/internal/repository/memory` | 98.9% |
| `ledger/ledgerclient` | 96.3% |
| `ledger/internal/grpcserver` | 96.2% |
| `ledger/internal/domain` | 95.5% |
| `ledger/internal/cache` | 94.6% |
| `ledger/internal/app` | 91.7% |
| `ledger/internal/repository/pg` | 90.7% |
| `ledger/internal/grpcconv` | 90.4% |
| `ledger`, итог по модулю без сгенерированного `api/ledgerv1` | 92.8% |
| `ledger`, итог с `-coverpkg=./...` | 86.0% |
| `gateway/internal/api` | 98.0% |
| `gateway`, итог по модулю | 90.4% |

Сгенерированный код `api/ledgerv1` исполняют тесты сервера и клиента, а не тесты самого пакета, поэтому итог `go tool cover -func` по ledger
без `-coverpkg` ниже (67.2%).

## Google Sheets

Google-таблица с Apps Script - клиент API: вход по email и паролю, отправка трат и бюджетов, загрузка транзакций, построение отчёта с подсветкой
перерасхода и диаграммой. Установка, туннель и меню - [sheets/README.md](sheets/README.md), примеры данных - `sheets/examples/`.

## Демо

[docs/demo.md](docs/demo.md): стенд, регистрация и вход, 401 без токена, загрузка 22 трат за сентябрь (из таблицы или CSV) и 6 бюджетов,
отчёт с процентом использования бюджета и анализом трат, `cache miss`/`cache hit` в логах ledger, экспорт CSV, 409 при превышении бюджета.

## Соответствие критериям итогового проекта

| # | Критерий | Где сделано |
|---|----------|-------------|
| 1 | README и `.env`/`.env.example`; compose с db и gateway поднимается; `GET /ping` отвечает; есть Swagger или примеры cURL | этот README ([быстрый старт](#быстрый-старт-docker-compose), примеры cURL), [.env.example](.env.example), [docker-compose.yml](docker-compose.yml) (db, redis, ledger, auth, gateway с healthcheck), `GET /ping`, Swagger UI `/swagger/` (`gateway/api/openapi.yaml`); проверка - `scripts/compose-smoke.sh` |
| 2 | `POST`/`GET` `/api/budgets` и `/api/transactions` с валидацией; один формат JSON-ошибок; коды 201/400/500 | `gateway/internal/api` (handlers, DTO, `respond.go`: все ошибки в виде `{"error": "..."}`), `Validate()` в `ledger/internal/domain`; таблица эндпоинтов и кодов - [gateway/README.md](gateway/README.md) |
| 3 | PostgreSQL и миграции Goose; upsert бюджета; данные сохраняются после перезапуска | `ledger/internal/repository/pg` (бюджет - `INSERT ... ON CONFLICT DO UPDATE`), `ledger/migrations`, `auth/migrations` (goose, встроены в бинари, `-migrate` при старте); том `pgdata` в compose |
| 4 | Транзакция сверх лимита - код конфликта, запись не создаётся; `GET /api/reports/summary?from=&to=`; экспорт CSV | проверка лимита и вставка в одной транзакции БД (`ledger/internal/service`), `409 budget exceeded`; отчёт с `budget` и `percent_of_budget`; `GET /api/transactions/export.csv` |
| 5 | Табличные unit-тесты домена и тесты HTTP-хендлеров; тесты зелёные; создаётся `cover.out` | табличные тесты на testify в `ledger/internal/domain`, тесты хендлеров в `gateway/internal/api`; команды и покрытие - [Тесты и покрытие](#тесты-и-покрытие) |
| 6 | Кеш отчёта за период в Redis внутри Ledger, с TTL; видно hit/miss | `ledger/internal/cache`, `ledger/internal/service/cached.go`: ключ `report:summary:<from>:<to>`, TTL 30 секунд, `cache hit`/`cache miss` в логе ledger, сброс `SCAN` + `DEL` после записей |
| 7 | gRPC: Ledger - отдельный gRPC-сервер, Gateway - его клиент; все HTTP-эндпоинты проксируются, ошибки gRPC переводятся в HTTP-коды; ledger запущен в compose | `ledger/api/ledgerv1/ledger.proto`, `ledger/internal/grpcserver`, `ledger/cmd/ledger`, `ledger/ledgerclient` (контрактный тест), `gateway/main.go`, `gateway/internal/api/respond.go` (503), сервис `ledger` в compose; [раздел gRPC](#grpc) |
| 8 | Выдача JWT и middleware в Gateway; эндпоинты защищены; секреты из env; в README пример защищённого вызова | сервис `auth` (регистрация, вход, JWT HS256), `/api/auth/register` и `/api/auth/login`, middleware JWT в `gateway/internal/api`; `JWT_SECRET` только из окружения или `.env` (обязателен, от 32 байт); пример с `Authorization: Bearer $TOKEN` - в [быстром старте](#быстрый-старт-docker-compose) |
| 9 | Apps Script для Google Sheets минимум с 2 операциями; шаги в README | [sheets/Code.gs](sheets/Code.gs): вход и регистрация, отправка бюджетов и транзакций, построение отчёта, загрузка транзакций из API; шаги - [sheets/README.md](sheets/README.md) и [раздел Google Sheets](#google-sheets) |
| 10 | На выбор: импорт CSV с валидацией и отчётом об ошибках или конкурентный `POST /api/transactions/bulk` | сделаны оба: `POST /api/transactions/import` (ошибки с номером строки `line`) и `POST /api/transactions/bulk` (пул воркеров, отмена через context, сводка, тесты с `-race`) |

## Домашние задания

| ДЗ | Что сделано |
|----|-------------|
| 2-3 | транзакции и бюджеты в памяти, проверка лимита, загрузка бюджетов из JSON |
| 4  | интерфейс `Validatable`, `Validate()` у `Transaction` и `Budget`, `CheckValid`, валидация перед сохранением |
| 5  | HTTP-слой gateway: DTO, маршруты `/api`, коды 400/409/500, middleware логирования и `Content-Type` |
| 6  | unit-тесты домена и тесты HTTP через `httptest`, покрытие |
| 7  | PostgreSQL и миграции goose, кеш Redis для отчёта и списка бюджетов, эндпоинт `/api/reports/summary` |
| 8  | чистая архитектура: domain, repository, service, app; интерфейсы репозиториев и `ledger.Service`, фабрика `ledger.New`, gateway работает через интерфейс сервиса |
| 9  | конкурентный отчёт по категориям (горутины, `sync.WaitGroup`, `ctx`), heartbeat на `time.Ticker`, middleware таймаута (504), `REQUEST_TIMEOUT` |
| 10 | worker-pool пакетного импорта: каналы jobs/results, `sync.WaitGroup`, отдельный коллектор, счётчики на `atomic`, отмена по `ctx`, `POST /api/transactions/bulk` с частичной сводкой и 504 |
| 11 | Docker: multi-stage Dockerfile, docker-compose, healthcheck, `depends_on` с `service_healthy`, `.dockerignore`, скрипт проверки стенда |
| итоговый проект | сервис auth (gRPC, JWT, bcrypt) и JWT-middleware в gateway; ledger - отдельный gRPC-сервер, gateway - его клиент (`ledgerclient`, частичная сводка импорта, 503); отчёт с процентом от бюджета; импорт и экспорт CSV; Swagger UI; Google Sheets; стенд compose из пяти сервисов с миграциями при старте; `.env.example`; демо-сценарий |
