# Ledger

Учёт транзакций и бюджетов по категориям - отдельный gRPC-сервис `ledger.v1.LedgerService` (`cmd/ledger`, порт 50051). Данные хранятся в PostgreSQL,
отчёты кешируются в Redis на 30 секунд (ключ содержит ревизию пользователя из PostgreSQL; кеш списка бюджетов есть, но выключен по умолчанию, `LEDGER_CACHE_BUDGETS=on`), метрики кеша отдаёт HTTP `GET /metrics`. Код разложен по слоям (domain, repository, service, app) и транспорту gRPC
(`internal/grpcserver`, `internal/grpcconv`). Наружу модуль отдаёт публичные пакеты: корневой `ledger` (только контракт: интерфейс `Service`, типы, ошибки, `CheckValid`, `LoadBudgets`),
сгенерированный код `api/ledgerv1` (сам контракт - [proto/ledger/v1/ledger.proto](../proto/ledger/v1/ledger.proto) в корне репозитория), gRPC-клиент `ledgerclient`, которым пользуется `gateway`,
`ledgerapp` (фабрики с БД) и `ledgertest` (сервис в памяти для тестов). Фабрики вынесены из корневого пакета, чтобы gateway, импортирующий `ledger`, не получал транзитивно
`database/sql`, pgx, go-redis и goose. Глобального состояния нет: сервис создаёт фабрика `ledgerapp.New(ctx)` (PostgreSQL и Redis) или `ledgertest.NewInMemory()` / `ledgerapp.NewInMemory()` (память, для тестов).

| Программа | Что делает |
|-----------|------------|
| `cmd/ledger` | gRPC-сервер: `ledger.v1.LedgerService`, `grpc.health.v1.Health`, reflection; `-migrate` применяет миграции до старта |
| `cmd/healthcheck` | проверка `grpc.health.v1` для healthcheck контейнеров ledger и auth: код выхода 0 - `SERVING` |
| `cmd/loadbench` | нагрузка на gRPC ledger и снятие `/metrics`: средние и p50/p95 по гистограммам кеша и клиентские задержки (корневой README, раздел Redis, «Измерение») |
| `cmd/demo` | демо-программа ранних ДЗ: работает с PostgreSQL и Redis напрямую через `ledgerapp.New`, без gRPC, с уровнем логов `debug` по умолчанию (видны hit/miss); бюджеты загружает `ledger.LoadBudgets` из `budgets.json` |

## PostgreSQL и Redis

Через docker compose из корня репозитория:

```sh
docker compose up -d db redis
```

или двумя командами `docker run`:

```sh
docker run -d --name cashapp-postgres -e POSTGRES_USER=postgres -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=cashapp -p 5432:5432 postgres:17-alpine
docker run -d --name cashapp-redis -p 6379:6379 redis:7-alpine
```

Образ gRPC-сервера собирается из корня репозитория: `docker build -f ledger/Dockerfile -t cashapp-ledger .`. В образе два бинаря: `/app/ledger`
(`ENTRYPOINT`, в compose запускается с `-migrate`) и `/app/healthcheck` (`HEALTHCHECK`), порт 50051. Подробности - в разделе
[Образы и проверка стенда](../README.md#образы-и-проверка-стенда) корневого README.

## Миграции

```sh
go install github.com/pressly/goose/v3/cmd/goose@latest
export DATABASE_URL="postgres://postgres:postgres@localhost:5432/cashapp?sslmode=disable"

goose -dir ./ledger/migrations postgres "$DATABASE_URL" up
goose -dir ./ledger/migrations postgres "$DATABASE_URL" down
```

Команды выполняются из корня репозитория (или `make migrate-up` / `make migrate-down`, они берут базу из `.env`). Миграции: `00001_create_budgets`, `00002_create_expenses`,
`00003_user_scope` (колонка `user_id` в обеих таблицах, бюджет уникален по `(user_id, category)`) `00004_amount_positive` (`amount > 0` вместо `amount <> 0`) и `00005_user_revisions` (таблица ревизий пользователя для ключей кеша). Таблицы: `budgets` (`limit_amount > 0`), `expenses`
(`amount > 0`, индекс `expenses_user_category_date_idx` по `(user_id, category, date)`) и `user_revisions` (`user_id` - первичный ключ, `revision > 0`; нет строки - ревизия 0).

Те же файлы встроены в бинарь: `migrations/embed.go` (`//go:embed *.sql`, `var FS embed.FS`). Без goose CLI схему применяет
`ledgerapp.Migrate(ctx)`: DSN берётся из того же окружения, что у `ledgerapp.New` (`DATABASE_URL` или `DB_*`), миграции применяет библиотека goose
(`internal/app/migrate.go`: Provider API, диалект postgres, стандартная таблица `goose_db_version`, advisory-блокировка на время миграции).
Таблица версий общая с goose CLI, поэтому `Migrate` идемпотентна: на мигрированной базе пишет `migrations: database is up to date (version 5)` и ничего не меняет.
`ledgerapp.New` миграции не запускает. Сервер `cmd/ledger` с флагом `-migrate` вызывает `ledgerapp.Migrate` до того, как начать слушать порт (так стартует ledger в compose);
без флага схема должна быть уже применена.

## Переменные окружения

| Переменная       | По умолчанию | Описание                                                       |
|------------------|--------------|----------------------------------------------------------------|
| `LEDGER_GRPC_ADDR` | `:50051`   | адрес gRPC-сервера `cmd/ledger`                                |
| `LEDGER_METRICS_ADDR` | `:9090` | адрес HTTP-сервера метрик (`GET /metrics`); пустая строка или `off` отключают, занятый порт - ошибка старта |
| `LOG_LEVEL`      | `info`       | уровень сообщений кеша (`slog`): `debug`, `info`, `warn`, `error` (`cmd/ledger` и `cmd/demo`; в demo по умолчанию `debug`); строки `log.Printf` печатаются всегда; неверное значение - ошибка старта |
| `DATABASE_URL`   | —            | полный DSN PostgreSQL, приоритетнее `DB_*`                     |
| `DB_HOST`        | `localhost`  | хост PostgreSQL                                                |
| `DB_PORT`        | `5432`       | порт PostgreSQL                                                |
| `DB_USER`        | `postgres`   | пользователь                                                   |
| `DB_PASS`        | `postgres`   | пароль                                                         |
| `DB_NAME`        | `cashapp`    | база данных (`sslmode=disable`)                                |
| `REDIS_ADDR`     | `localhost:6379` | адрес Redis                                                |
| `REDIS_DB`       | `0`          | номер базы Redis                                               |
| `REDIS_PASSWORD` | пусто        | пароль Redis, если нужен (в compose задаётся тем же `REDIS_PASSWORD` из `.env`) |
| `LEDGER_CACHE_BUDGETS` | `off`  | кеш списка бюджетов: `on`/`off`, `true`/`false`, `1`/`0`; неверное значение - ошибка старта; режим пишется в лог при старте (`budgets list cache: on/off`) |

## Запуск

Порядок: поднять PostgreSQL и Redis, запустить ledger с `-migrate` (или применить миграции `goose up` заранее), затем gateway.

```sh
cd ledger
go run ./cmd/ledger -migrate
# migrations: ...
# ledger gRPC listening on 0.0.0.0:50051
```

Сервер подключается к PostgreSQL и Redis (`ledgerapp.Open`: сервис, закрытие и обработчик метрик), регистрирует `LedgerService`, health (статус `SERVING` для `""` и для `ledger.v1.LedgerService`)
и reflection. Если не удалось подключиться к PostgreSQL, процесс завершается с ошибкой: проверьте `DATABASE_URL`. Недоступный Redis не мешает старту:
в лог пишется `WARNING: Redis unavailable at startup, running without cache until it is back`, сервис работает без кеша, а клиент Redis подключится сам, когда сервер появится.
Метрики кеша отдаёт отдельный HTTP-сервер (`ReadHeaderTimeout` 5 секунд, только `GET /metrics`): `curl 127.0.0.1:9090/metrics | grep ledger_cache`. При остановке он
закрывается вместе с gRPC. Hit и miss кеша пишутся в лог на уровне Debug, ошибки - на Warn: для построчного лога запустите с `LOG_LEVEL=debug`.
Лимиты gRPC-сообщений: приём до 16 MiB, отправка до 64 MiB; политика keepalive разрешает клиентам пинги не чаще раза в 5 секунд.
SIGINT или SIGTERM: health переходит в `NOT_SERVING`, `GracefulStop` дожидается текущих вызовов (не дольше 10 секунд, затем `Stop`), закрываются
соединения с базой и Redis, в лог пишется `ledger stopped`.

Проверка живости:

```sh
go run ./cmd/healthcheck -addr localhost:50051     # код выхода 0 - SERVING
```

Демо-программа ранних ДЗ (без gRPC, сразу с базой):

```sh
go run ./cmd/demo -seed budgets.json -demo
```

- `-seed budgets.json` — загрузить бюджеты из JSON-файла в базу: файл открывается `os.Open`, читается через `bufio.NewReader`, бюджеты сохраняет `ledger.LoadBudgets(ctx, svc, userID, r)`
  (JSON-массив, каждый элемент проходит `SetBudget`; ошибки чтения и разбора возвращаются понятным текстом); по умолчанию берётся `budgets.json`, пустое значение отключает загрузку;
- `-user 1000000` — id пользователя, от имени которого работает демо. По умолчанию он заведомо больше id реальных пользователей стенда
  (первый зарегистрированный получает id 1), поэтому демо не меняет их данные и ожидаемые числа в docs/demo.md остаются верными;
- `-demo` — добавить несколько тестовых транзакций за текущий месяц (в пределах лимита, сверх лимита, без бюджета, невалидную).

Демо показывает `CheckValid` на разных типах (без БД), печатает бюджеты, транзакции и отчёт за текущий месяц. Отчёт запрашивается дважды:
в логе (демо включает уровень `debug`, `LOG_LEVEL` его переопределяет) первый запрос даёт `cache miss`, второй — `cache hit`.

## gRPC

Контракт - [proto/ledger/v1/ledger.proto](../proto/ledger/v1/ledger.proto) в корне репозитория, пакет `ledger.v1`; сгенерированный код - `api/ledgerv1`. Каждый запрос несёт `int64 user_id`,
сервер возвращает `INVALID_ARGUMENT`, если `user_id <= 0`. Методы один в один повторяют `ledger.Service`
(это проверяет тест `api/ledgerv1/contract_test.go`): `SetBudget`, `ListBudgets`, `AddTransaction`, `ListTransactions`, `GetReportSummary`,
`ImportTransactions`, `ExportTransactionsCSV`, `ImportTransactionsCSV`. Деньги - `double`, даты - строки `YYYY-MM-DD`, CSV - `bytes`,
`budget` и `percent_of_budget` в отчёте - `optional double`. Код генерирует `make proto` из корня репозитория (`scripts/gen-proto.sh`: контейнер `golang:1.26`, `protoc` 3.21.12, `protoc-gen-go` v1.36.12, `protoc-gen-go-grpc` v1.6.2, локальный `protoc` не нужен).

Сервер (`internal/grpcserver`) переводит сообщения в доменные типы (`internal/grpcconv`), вызывает `ledger.Service` и переводит ошибки в коды:

Первым в цепочке unary-интерсепторов стоит `recoveryInterceptor` (`internal/grpcserver/recovery.go`): паника обработчика пишется в лог со стеком, клиент получает `INTERNAL` с текстом `internal error`, сервер продолжает работать.

| Ошибка сервиса | Код gRPC | Сообщение |
|----------------|----------|-----------|
| `*ValidationError` (в том числе неверная дата в запросе) | `INVALID_ARGUMENT` | текст ошибки; поле - в деталях `google.rpc.BadRequest` |
| `ErrBudgetExceeded` | `FAILED_PRECONDITION` | `budget exceeded` |
| `context.DeadlineExceeded` / `context.Canceled` | `DEADLINE_EXCEEDED` / `CANCELED` | |
| остальное | `INTERNAL` | `internal error`; подробности только в логе ledger |

Ответ больше лимита клиента (`RESOURCE_EXHAUSTED`) `ledgerclient` отдаёт отдельной ошибкой `ledgerclient.ErrMessageTooLarge` (gateway - 500 `ledger message too large`).

Импорт (`ImportTransactions`, `ImportTransactionsCSV`) отвечает сводкой: `accepted`, `rejected`, ошибки с `index` (позиция в массиве или номер строки CSV),
`message`, видом `kind` (`VALIDATION`, `BUDGET_EXCEEDED`, `OTHER`) и полем `field`. Неверная дата одного элемента - отказ этого элемента, а не всего вызова.

**Частичная сводка.** Ответ после дедлайна вызова до клиента не дойдёт, поэтому в запросе импорта есть мягкий дедлайн `soft_timeout_ms`. Сервер прерывает
импорт по нему (или по отмене вызова) и возвращает обычный ответ: сводку обработанного, `interrupted = true` и `reason` (`deadline exceeded` или `canceled`).
Принятые элементы остаются в базе, ревизия пользователя растёт (кеш отчётов для него устаревает).

**Клиент** `ledgerclient.New(conn grpc.ClientConnInterface) ledger.Service` - та же абстракция поверх gRPC. Он восстанавливает доменные ошибки
(`*ledger.ValidationError` с полем, `ledger.ErrBudgetExceeded`, `context.DeadlineExceeded`, `context.Canceled`), а `UNAVAILABLE` оборачивает
в `ledgerclient.ErrUnavailable` (gateway отвечает 503). В импорт он передаёт `soft_timeout_ms` - 90% оставшегося до дедлайна времени (не меньше 20 мс),
а прерванную сводку возвращает вместе с ошибкой, оборачивающей `context.DeadlineExceeded`, - как сервис в процессе.

```sh
grpcurl -plaintext localhost:50051 list
grpcurl -plaintext -d '{"user_id":1,"budget":{"category":"еда","limit":500}}' localhost:50051 ledger.v1.LedgerService/SetBudget
grpcurl -plaintext -d '{"user_id":1,"transaction":{"amount":0,"category":"еда","date":"2025-09-10"}}' localhost:50051 ledger.v1.LedgerService/AddTransaction
# ERROR: Code: InvalidArgument  Message: amount must be positive  (+ details: google.rpc.BadRequest, field "amount")
grpcurl -plaintext -d '{"user_id":1,"transactions":[{"amount":10,"category":"еда","date":"2025-09-12"},{"amount":1,"category":"еда","date":"12.09.2025"}],"workers":2}' \
  localhost:50051 ledger.v1.LedgerService/ImportTransactions
# {"summary": {"accepted": "1", "rejected": "1", "errors": [{"index": "1", "message": "date must be in YYYY-MM-DD format", "kind": "IMPORT_ERROR_KIND_VALIDATION", "field": "date"}]}}
```

## Кеш

| Ключ                                      | Что хранит         | TTL | Как устаревает |
|-------------------------------------------|--------------------|-----|----------------|
| `report:summary:<user>:r<ревизия>:<from>:<to>` | отчёт за интервал | 30s | запись поднимает ревизию пользователя: следующее чтение берёт другой ключ |
| `budgets:<user>:r<ревизия>`               | список бюджетов (только при `LEDGER_CACHE_BUDGETS=on`) | 30s | так же |

Кеш списка бюджетов (`ListBudgets`) выключен по умолчанию: замер показал, что на текущих объёмах он не окупается (корневой README, раздел Redis, «Измерение»). Выключенный `ListBudgets` идёт прямо в базу, без чтения ревизии и Redis. `LEDGER_CACHE_BUDGETS=on` включает его (опция декоратора `service.WithBudgetsCache`), тогда он работает как кеш отчёта: ревизия, пауза, half-open и метрики с `cache="budgets"`.

**Ревизия пользователя** - счётчик в таблице `user_revisions` (`RevisionRepository`: `Bump` и `Get`; нет строки - 0). `SetBudget` (в `WithinTx`: `Upsert`, затем `Bump`),
`AddTransaction` (после `Expenses.Add`) и импорт (через `AddTransaction`, ревизия растёт на число принятых) поднимают ее в той же транзакции, что и запись, последней операцией:
блокировка строки ревизии держится только до коммита, порядок блокировок везде один (бюджет, затем ревизия). Отклонённая запись (бюджет превышен, ошибка валидации) ревизию не трогает.
Если `Bump` не удался, транзакция откатывается, а ошибка возвращается как `*service.RevisionError` (`errors.Is(err, service.ErrRevisionBump)`); декоратор считает её в `ledger_cache_invalidation_errors_total`.

Декоратор `NewCached(inner, cache, revisions, opts...)` читает ревизию до расчёта и строит ключ с ней. Запись Redis не трогает: в нём нет ни `DEL`, ни `SCAN`.
Это сделано вместо прежнего сброса `SCAN MATCH report:summary:<user>:*` + `DEL`: `SCAN` идёт по всему keyspace однопоточного Redis, на большой базе не укладывался в срок, оставлял часть
отчётов до TTL, не защищал от запоздавшего `SET` (он оставлял старый отчёт на 30 секунд) и в Redis Cluster обошёл бы один узел. С ревизией читатель, взявший ревизию N, пишет результат
под ключом `rN`; запись коммитит N+1, и все реплики сразу читают другой ключ, а запоздавший `SET` под `rN` никто не прочитает (истечёт по TTL). Только одноключевые `GET` и `SET`,
поэтому схема работает на нескольких репликах ledger и в Redis Cluster. Цена - один запрос к PostgreSQL по первичному ключу на каждое чтение и несколько ревизий одного отчёта в Redis
не дольше 30 секунд. Если ревизию прочитать не удалось, ответ идёт из PostgreSQL без кеша (`ledger_cache_revision_read_errors_total`).

**Ошибки Redis и пауза.** Ошибки Redis только логируются (Warn) и считаются, запрос выполняется напрямую через PostgreSQL. После ошибки сети или таймаута при `GET` или `SET` кеш открывается на `cachePause` = 2 секунды (простой breaker): чтение и запись не пробуются (`bypass` в метриках), ревизия не читается, запросы не ждут таймаут Redis. Когда пауза истекла, кеш не открывается для всех сразу (half-open): ровно один запрос (выигравший CAS по флагу `probing`) становится пробным и обращается к Redis, остальные, пока проба идёт, работают как в паузе. Успешная проба (hit, miss или ошибка декодирования значения) закрывает паузу, ошибка или таймаут Redis открывают её заново (Warn один раз). Отмена клиентом или сбой до обращения к Redis вердикта не дают: слот пробы освобождается (`defer`), паузу это не продлевает, следующий запрос сам станет пробным. Состояние хранится на `atomic`, мьютекса на горячем пути нет; оно локально для процесса, время берётся из часов, которые подменяет `WithClock` в тестах. Ошибка декодирования значения и отмена контекста клиентом паузу не открывают; предупреждение о паузе пишется один раз. Если отчёта в кеше нет,
он считается конкурентно: список категорий (`SELECT DISTINCT`), затем горутина на категорию под `sync.WaitGroup` (не больше 8 одновременных запросов); подробности - в разделе
[Отчёт](#отчёт). Отменённый расчёт (таймаут, отключение клиента) в кеш не пишется.

**Метрики** (`internal/metrics`, `prometheus/client_golang`, собственный `Registry` с Go- и process-коллекторами; `service` их не импортирует, а зависит от интерфейса `CacheMetrics`,
по умолчанию пустого; это проверяет `arch_test.go`). Все серии инициализированы нулями:

| Метрика | Значения |
|---------|----------|
| `ledger_cache_reads_total{cache,result}` | `cache` - `report` или `budgets` (серии `budgets` растут только при `LEDGER_CACHE_BUDGETS=on`); `result` - `hit`, `miss`, `error` (Redis, таймаут, повреждённое значение), `bypass` (пауза) |
| `ledger_cache_writes_total{cache,result}` | `ok`, `error`, `bypass` (запись не пробовали после неудачного чтения или из-за паузы) |
| `ledger_cache_invalidation_errors_total` | не удалось поднять ревизию, запись откатана |
| `ledger_cache_revision_read_errors_total` | не удалось прочитать ревизию, ответ без кеша |
| `ledger_cache_state` | состояние кеша (gauge): 0 - работает, 1 - пауза после ошибки Redis, 2 - идёт пробный запрос |
| `ledger_cache_probes_total{result}` | пробные запросы после паузы: `ok` (кеш снова работает), `error` (пауза заново), `aborted` (вердикта нет, слот свободен) |
| `ledger_cache_op_duration_seconds{cache,op}` | гистограмма времени `GET` и `SET` в Redis (`op` - `get`, `set`); только выполненные операции, без `bypass`, включая ошибки и таймауты |
| `ledger_cache_revision_read_duration_seconds` | гистограмма времени чтения ревизии из PostgreSQL |
| `ledger_cache_source_duration_seconds{cache}` | гистограмма времени расчёта из базы при промахе или в обход кеша; только успешные вызовы |

Бакеты всех гистограмм одни: 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 25, 50, 100, 250, 500 мс.

## Слои и зависимости

```
gateway ──> ledgerclient ──> api/ledgerv1 (proto)  ── gRPC ──>  cmd/ledger ──> internal/grpcserver ──> ledger.Service
   │            │                                                                    │
   │            └──> internal/grpcconv <─────────────────────────────────────────────┘   перевод типов proto <-> domain
   └──> ledger (публичный контракт: алиасы типов, Service, ошибки, LoadBudgets)
                ▲
                │ cmd/ledger, cmd/demo
           ledgerapp           фабрики New, Migrate, NewInMemory (gateway их не импортирует)
                │
                ▼
           internal/app        сборка: окружение, подключение (ledgertest - сервис в памяти для тестов)
              │     │
              ▼     ▼
  internal/service  internal/repository/{pg,memory}
              │            │
              └──> internal/domain <──┘     сущности, валидация, интерфейсы репозиториев
```

- `internal/domain` зависит только от стандартной библиотеки: сущности, валидация, `Money` (целые центы), ошибки `ErrBudgetExceeded` и `ErrNotFound`,
  интерфейсы `BudgetRepository`, `ExpenseRepository` и `TxManager`. Для отчёта `ExpenseRepository` даёт `Categories` (различные категории за интервал)
  и `SumByCategoryBetween` (сумма категории за интервал). `TotalsByCategory` (один запрос с `GROUP BY`) остаётся в контракте и служит эталоном в тестах отчёта.
- `internal/repository/pg` и `internal/repository/memory` реализуют интерфейсы domain. В pg только SQL, бизнес-логики там нет. Они не знают про сервис и фабрику.
- `internal/service` - вся бизнес-логика. Знает только интерфейсы domain: ни `database/sql`, ни pgx, ни Redis, ни конкретные репозитории.
- `internal/app` - единственное место, где собирают всё вместе и знают про `internal/db`, `internal/cache` и `internal/metrics`; prometheus не попадает ни в `service`, ни в публичный контракт.
- Корневой пакет `ledger` зависит только от `domain` и `service` (без `app`, БД и Redis); `ledgerapp` зависит от `app` и корневого пакета.
- Транспорт: `internal/grpcserver` и `internal/grpcconv` не знают про хранилище и `app` (работают с `ledger.Service` и domain),
  `ledgerclient` не знает про хранилище, `app`, `service` и сервер, `api/ledgerv1` не импортирует пакеты модуля; domain, service и корневой пакет не знают про gRPC.
- `migrations` импортирует только `embed`; встроенные миграции и библиотеку goose подключает только `app` (это тоже проверяет `arch_test.go`).

Каталог `internal` закрыт для других модулей, а `gateway` - отдельный модуль (`replace => ../ledger`), поэтому он не может импортировать
`ledger/internal/...`. Корневой пакет `ledger` выводит наружу всё нужное алиасами типов: `ledger.Service = service.Service`,
`ledger.Transaction = domain.Transaction`, `ledger.Budget`, `ledger.ReportSummary`, `ledger.CategoryTotal`, `ledger.ValidationError`,
`ledger.ImportSummary`, `ledger.ImportError` и `ledger.ErrBudgetExceeded` (плюс константы лимитов импорта). Алиас - это тот же самый тип, поэтому `errors.Is` и `errors.As` работают в gateway. Направление зависимостей
проверяют arch-тесты `ledger/arch_test.go` и `gateway/arch_test.go` (по транзитивным зависимостям, `go list -deps -test`).

## Публичный API

```go
type Service interface {
    SetBudget(ctx context.Context, userID int64, b Budget) error
    ListBudgets(ctx context.Context, userID int64) ([]Budget, error)
    AddTransaction(ctx context.Context, userID int64, tx Transaction) (Transaction, error)
    ListTransactions(ctx context.Context, userID int64) ([]Transaction, error)
    GetReportSummary(ctx context.Context, userID int64, from, to time.Time) (ReportSummary, error)
    ImportTransactions(ctx context.Context, userID int64, txs []Transaction, workers int) (ImportSummary, error)
    ExportTransactionsCSV(ctx context.Context, userID int64) ([]byte, error)
    ImportTransactionsCSV(ctx context.Context, userID int64, data []byte, workers int) (ImportSummary, error)
}

type CategoryTotal struct {
    Category        string   `json:"category"`
    Total           float64  `json:"total"`
    Budget          *float64 `json:"budget,omitempty"`            // только у категорий с бюджетом: месячный лимит x число месяцев интервала
    PercentOfBudget *float64 `json:"percent_of_budget,omitempty"` // Total/Budget*100, 2 знака
}

type ImportSummary struct { Accepted, Rejected int; Errors []ImportError } // Errors не nil, по возрастанию Index
type ImportError struct { Index int; Err error }                          // Unwrap: errors.Is(ErrBudgetExceeded), errors.As(*ValidationError)
const DefaultImportWorkers, MaxImportWorkers, MaxImportItems = 4, 32, 1000

func CheckValid(v Validatable) error
func LoadBudgets(ctx context.Context, svc Service, userID int64, r io.Reader) error // JSON-массив бюджетов -> SetBudget (ДЗ 3)
var ErrBudgetExceeded error

// пакет ledgerapp: фабрики с БД и Redis (их импортируют только исполняемые команды ledger и тесты)
func ledgerapp.New(ctx context.Context) (ledger.Service, func() error, error) // PostgreSQL + Redis
func ledgerapp.Open(ctx context.Context) (*ledgerapp.App, error)               // то же + MetricsHandler (http.Handler для /metrics)
func ledgerapp.Migrate(ctx context.Context) error                            // встроенные миграции goose, DSN из DATABASE_URL / DB_*
func ledgerapp.NewInMemory() ledger.Service                                  // репозитории в памяти, без кеша (то же в ledgertest.NewInMemory())
```

Первым параметром у всех методов идёт `ctx`, вторым - `userID`: данные разных пользователей изолированы (бюджет уникален по `(user_id, category)`,
миграция `00003_user_scope.sql`), `userID <= 0` даёт `*ValidationError` с `Field` `user_id`, по gRPC - `INVALID_ARGUMENT`. `SetBudget` и `AddTransaction` сначала вызывают `Validate`; `GetReportSummary` требует непустые
`from`/`to` и `from <= to`, иначе возвращает `*ValidationError`. `GetReportSummary` отменяется через `ctx`: ошибка оборачивает `context.Canceled` или
`context.DeadlineExceeded` (`errors.Is` работает), а все горутины расчёта и heartbeat завершены к возврату из метода. Транзакция в категории без бюджета добавляется без ограничений.

### Отчёт

```json
{"from":"2025-09-01","to":"2025-09-30","total":450,"categories":[
  {"category":"еда","total":450,"budget":500,"percent_of_budget":90},
  {"category":"кино","total":0,"budget":100,"percent_of_budget":0},
  {"category":"такси","total":10}]}
```

Категории - объединение категорий с расходами за период и категорий с бюджетом, по имени по возрастанию. `budget` и `percent_of_budget` есть только у категорий
с бюджетом (поля - указатели `*float64`, поэтому `0` не пропадает из JSON); у бюджета без расходов `total` и процент равны 0. Лимит бюджета - на календарный месяц (UTC),
поэтому `budget` в отчёте = лимит x число календарных месяцев, которые задевает интервал `[from, to]` (отчёт за один месяц - ровно лимит, за квартал - лимит x 3,
за `31.10 - 01.11` - лимит x 2; при переполнении `int64` значение насыщается). Процент = `total / budget * 100`,
считается в целых центах (`Money.PercentOf`) и округляется до 2 знаков, перерасход даёт больше 100. `total` - сумма расходов за период. Gateway отдаёт отчёт
в HTTP в том же формате, через gRPC поля `budget` и `percent_of_budget` идут как `optional double`.

Если отчёта нет в кеше, он считается конкурентно (HW9):

1. Репозиторий отдаёт список категорий, по которым есть расходы за интервал (`SELECT DISTINCT category ... ORDER BY category`), и список бюджетов (`Budgets.List`); оба читаются до запуска воркеров.
2. Для каждой категории запускается своя горутина: она считает сумму за период (`SumByCategoryBetween`). Работа координируется через `sync.WaitGroup`.
   Каждая горутина пишет результат в свой слот заранее выделенного среза, общего `map` и мьютекса нет; после `Wait` результаты сводятся в ответ.
   Одновременно к БД идёт не больше 8 запросов (горутина берёт слот семафора до запроса), чтобы пул соединений не исчерпывался при сотнях категорий.
3. Отмена `ctx` (таймаут или отключение клиента) останавливает воркеров: они проверяют контекст до работы, а запросы к БД идут с `ctx`
   (`QueryContext`/`QueryRowContext`), поэтому pgx при отмене прерывает запрос и на стороне PostgreSQL: закрывает соединение и шлёт серверу запрос отмены (`CancelRequest`).
   Первая ошибка воркера отменяет остальных. Метод возвращает ошибку, оборачивающую причину (`errors.Is(err, context.DeadlineExceeded)` работает),
   а отменённый отчёт в кеш не пишется. Все горутины расчёта завершены к возврату из метода.
4. Пока идёт расчёт, фоновая горутина на `time.Ticker` раз в 400 мс пишет в лог `report: calculating 2025-09-01..2025-09-30`.
   В конце, при любом исходе, тикер останавливается и пишется `report: heartbeat stopped`; при отмене рядом пишется `report: calculation aborted: context deadline exceeded`.
   Метод дожидается завершения этой горутины до возврата, поэтому ни одна горутина не переживает вызов.

Суммы категорий считаются отдельными запросами, а не одним снимком: расход, добавленный во время расчёта, может попасть в одну категорию и не попасть в другую.
Для отчёта с кешем на 30 секунд это допустимо.

После расчёта категории с расходами и категории с бюджетом сводятся в один список (бюджет без расходов не требует запроса к БД).

### Фабрика

`ledgerapp.New(ctx)` читает окружение (`DATABASE_URL` или `DB_*`, `REDIS_*`), подключается к PostgreSQL (`ctx` доходит до `Ping`) и пишет в лог `connected to PostgreSQL (...)`.
Redis проверяется `Ping` с коротким таймаутом, но его недоступность не ошибка: пишется предупреждение, сервис работает без кеша, клиент подключится сам. Фабрика возвращает
`(Service, closeFn, error)` (`ledgerapp.Open` - ещё и `MetricsHandler`); сервис собран как `service.NewCached(service.New(repos, txManager), redis, repos.Revisions, service.WithMetrics(m))`. При ошибке (например, PostgreSQL недоступен) возвращается `nil, nil, err`,
а уже открытые соединения закрываются. `closeFn` закрывает Redis и пул PostgreSQL, повторный вызов безопасен. Миграции фабрика не запускает: схема применяется отдельно
(`goose up` или `ledgerapp.Migrate`).

Клиент Redis (`internal/cache`): `DialTimeout`, `ReadTimeout`, `WriteTimeout` и `PoolTimeout` по 250 мс, без повторов (`MaxRetries` -1), `ContextTimeoutEnabled`. Чтение и запись кеша
в запросе ограничены 300 мс, после ошибки кеш отключается на 2 секунды, ошибки кеша только логируются и считаются в метриках и успешную запись в ошибку не превращают. Запись Redis не использует, поэтому её сброс кеша ничем не ограничивается.

### Атомарность проверки лимита

Правило "сумма расходов по категории + новая сумма <= лимит" живёт в сервисе (`internal/service`), а не в SQL. Чтобы параллельные запросы
не превысили лимит вместе, сервис выполняет проверку и вставку внутри `TxManager.WithinTx`:

1. `Budgets.GetByCategoryForUpdate(userID, category)` - читает бюджет пользователя и блокирует его;
2. `Expenses.SumByCategoryBetween(userID, category, начало месяца, конец месяца)` - сумма трат в центах за календарный месяц (UTC) даты новой транзакции;
3. если `sum + новая > лимит` - `ErrBudgetExceeded`, иначе `Expenses.Add` (последняя операция внутри транзакции).

Лимит - месячный: трата в октябре не блокирует ноябрь, а транзакция задним числом проверяется по своему месяцу. Все выборки и вставки идут с `userID`, поэтому бюджеты и суммы
разных пользователей не пересекаются.

Метод `GetByCategoryForUpdate` по контракту читает бюджет и гарантирует, что он не изменится и что параллельная проверка лимита по той же категории подождёт
до конца `WithinTx`. Это требование бизнес-правила, а не способ хранения. `TxManager` реализован дважды: в `pg` это одна транзакция БД (READ COMMITTED)
и `SELECT ... FOR UPDATE` по строке бюджета, в `memory` - общий mutex на всё время вызова. Если бюджета у категории нет, блокировки и лимита нет.
Порядок "блокировка, сумма, вставка" закреплён spy-тестом сервиса, отсутствие перерасхода при гонке проверяет интеграционный тест в `internal/app`.
Деньги сравниваются в целых центах (`domain.Money`), поэтому `0.1 + 0.2` укладывается в лимит `0.3`.

### Пакетный импорт

`ImportTransactions(ctx, txs, workers)` добавляет пакет транзакций пулом воркеров (`internal/service/import.go`). `workers` от 1 до 32 и не больше 1000 элементов,
иначе `*ValidationError` (поля `workers` и `transactions`), хранилище при этом не трогается. Пустой пакет - пустая сводка без ошибки.

Конвейер:

1. Продюсер-горутина кладёт `{index, tx}` в канал `jobs` и закрывает его; отправка идёт через `select` с `ctx.Done()`, поэтому после отмены он не зависает.
2. `workers` воркеров читают `jobs` (`for job := range jobs`), перед каждым элементом проверяют `ctx.Done()` и вызывают тот же `AddTransaction`: валидация, правило бюджета
   и вставка в одной `WithinTx` (в pg под `SELECT ... FOR UPDATE`, в memory под mutex). Копии правила для импорта нет, поэтому параллельные воркеры не превышают лимит.
   Результат `{index, err}` уходит в канал `results`.
3. Закрывающая горутина делает `wg.Wait()` и `close(results)`.
4. Отдельная горутина-коллектор читает `results` до закрытия. Счётчики принятых и отклонённых - `atomic.Int64` (везде атомики, без mutex), срез ошибок трогает только коллектор.
   Вызывающая горутина ждёт коллектор и продюсера, затем сортирует ошибки по `Index`.

К возврату из метода не остаётся ни одной горутины. Отказ одного элемента (валидация, `ErrBudgetExceeded`, ошибка хранилища) попадает в `Errors` и не останавливает остальных,
пакет целиком не откатывается. Если `ctx` отменён или истёк до обработки всех элементов, возвращаются частичная сводка и ошибка, оборачивающая `ctx.Err()`
(`errors.Is(err, context.DeadlineExceeded)` работает). Необработанные и прерванные отменой элементы не входят ни в `Accepted`, ни в `Rejected`; элемент, успевший закоммититься, считается принятым.
Если принята хотя бы одна транзакция (и при частичной сводке с ошибкой `ctx`), каждая принятая транзакция уже подняла ревизию пользователя (как `AddTransaction`), поэтому следующий отчёт считается заново.

### CSV

`ExportTransactionsCSV(ctx)` берёт `ListTransactions` и пишет `domain.FormatTransactionsCSV`: заголовок `id,date,category,amount,description`, порядок как у
`ListTransactions`, `date` - `YYYY-MM-DD`, `amount` - `strconv.FormatFloat(v, 'f', -1, 64)`, экранирование `encoding/csv`.

`ImportTransactionsCSV(ctx, data, workers)`:

1. `workers` проверяется так же, как в `ImportTransactions` (от 1 до 32).
2. `domain.ParseTransactionsCSV` разбирает файл. Кодировка: BOM в начале снимается, данные не в UTF-8 читаются как Windows-1251 (`golang.org/x/text/encoding/charmap`).
   Разделитель (`,`, `;` или табуляция) определяется по строке заголовка. Первая непустая запись - заголовок, колонки по имени без учёта регистра и пробелов, с синонимами:
   дата - `date`, `дата`, `дата операции`, `дата платежа`; категория - `category`, `категория`; сумма - `amount`, `сумма`, `сумма операции`, `сумма платежа`
   (из нескольких кандидатов берётся более приоритетный, «сумма операции»); описание - `description`, `описание`, `назначение платежа`, `комментарий`; `id` игнорируется,
   лишние колонки игнорируются. Пустые строки пропускаются, нумерация строк файла сохраняется (`csv.Reader.FieldPos`). Ошибки файла - `*ValidationError` с `Field == "file"`:
   `csv file is empty`, `missing required column "date"`, `duplicate column "amount"`, `invalid csv: ...`, `too many rows: at most 1000 per file` (больше `MaxImportItems` строк данных).
3. Ошибки строки (`row must have N fields, got M`, `date must be in YYYY-MM-DD or DD.MM.YYYY format`, `amount must be a number`, `category must not be empty`, затем обычная `Validate`) сразу идут в сводку
   с `Index` = номер строки файла (заголовок - 1, первая строка данных - 2). Даты: `YYYY-MM-DD`, `DD.MM.YYYY`, `DD.MM.YYYY HH:MM[:SS]` (время отбрасывается).
   Суммы: пробелы и неразрывные пробелы - разделители тысяч, десятичная запятая или точка, знак минус, валюта в конце (`руб`, `₽`, `RUB`) допустима; прочий текст - `amount must be a number`.
   Знак: если в файле есть хотя бы одна отрицательная сумма, это банковская выписка: отрицательные строки - расходы (берётся модуль), положительные - доход, они
   отклоняются с `income row skipped` и попадают в сводку; если отрицательных сумм нет, действует обычное правило `amount > 0`. Пример файла - `sheets/examples/bank-statement.csv`.
4. Остальные строки уходят в тот же пул `ImportTransactions` (правило бюджета под блокировкой), а индексы его ошибок переводятся обратно в номера строк.
5. Итог: `Accepted` - принятые, `Rejected == len(Errors)`, `Errors` отсортированы по строке. При отмене `ctx` - частичная сводка (ошибки разбора в ней есть)
   и ошибка, оборачивающая `ctx.Err()`, как у `ImportTransactions`.

Значения `date`, `category` и `amount` обрезаются от пробелов, `description` берётся как есть. В HTTP CSV доступен через gateway:
`POST /api/transactions/import` и `GET /api/transactions/export.csv`.

### Контекст и отмена

Gateway передаёт во все методы сервиса контекст запроса (`r.Context()`) с дедлайном от middleware `Timeout` (по умолчанию 2 секунды, `REQUEST_TIMEOUT`);
`ledgerclient` передаёт этот дедлайн в gRPC-вызов, а сервер ledger получает его в `ctx` метода. Отключение клиента или истёкший дедлайн отменяют работу с БД,
а gateway отвечает 504. Все обращения к БД в `internal/repository/pg` идут через `QueryContext`,
`QueryRowContext`, `ExecContext` и `BeginTx`; тест `TestNoNonContextDBCalls` в `arch_test.go` не даёт добавить вызов без `ctx`. pgx при отмене
закрывает соединение и шлёт PostgreSQL запрос отмены (`CancelRequest`), поэтому запущенный запрос прерывается, а не ждёт блокировку:
это проверяет `TestReportQueriesCancelMidQuery` (запрос ждёт `LOCK TABLE`, после дедлайна в `pg_stat_activity` его нет). Отмена в середине транзакции откатывает её,
блокировка снимается. Ошибки Redis, в том числе из-за отменённого контекста, только логируются (отмена клиентом паузу кеша не открывает); декоратор кеша передаёт `ctx` и в Redis, и во внутренний сервис.

## Валидация

Пакет `internal/domain` содержит интерфейс `Validatable` с методом `Validate() error` и функцию `CheckValid(v Validatable) error`, которая работает
с любым типом, реализующим интерфейс (`Transaction` и `Budget`). Ошибка валидации имеет тип `*domain.ValidationError` (в gateway - `*ledger.ValidationError`) с полями `Field`
и `Message` и распознаётся через `errors.As`. `Validate` только возвращает ошибку и ничего не логирует.

| Тип           | Правило                                              | Сообщение |
|---------------|------------------------------------------------------|-----------|
| `Transaction` | `Amount` не NaN/Inf и больше 0                       | `amount must be positive` |
| `Transaction` | `Amount` от `0.01` до `999999999999.99`              | `amount must be between 0.01 and 999999999999.99` |
| `Transaction` | `Category` не пустая после `TrimSpace`               | `category must not be empty` |
| `Transaction` | `Date` задана                                        | `date must be set` |
| `Budget`      | `Limit` не NaN/Inf и больше 0                        | `limit must be positive` |
| `Budget`      | `Limit` от `0.01` до `999999999999.99`               | `limit must be between 0.01 and 999999999999.99` |
| `Budget`      | `Category` не пустая после `TrimSpace`               | `category must not be empty` |

Диапазон сумм соответствует типу `NUMERIC(14,2)` в базе. Сравнение лимита идёт в целых центах и для памяти, и для PostgreSQL, поэтому
`0.1 + 0.2` укладывается в лимит `0.3`.

## Тесты

```sh
cd ledger
go test -race ./...
go test ./... -coverprofile=cover.out && go tool cover -func=cover.out | tail -1
```

gRPC: `internal/grpcserver` тестируется на `bufconn` с fake-сервисом (все методы, таблица кодов ошибок с полем валидации, частичная сводка по
`soft_timeout_ms`, health, reflection, graceful stop); `internal/grpcconv` - табличные тесты перевода типов. Контрактный тест
`ledgerclient/contract_test.go` гоняет одни и те же сценарии (бюджеты, превышение, валидация, отчёт с процентом и пустой отчёт, bulk и его лимиты,
импорт и экспорт CSV, ошибки файла, отменённый `ctx`) против `ledgertest.NewInMemory()` и против `ledgerclient.New` поверх gRPC-сервера на том же сервисе:
результаты обоих должны совпасть с ожидаемыми. `ledgerclient/client_test.go` проверяет частичную сводку по таймауту (обе реализации отдают одно и то же)
и `ErrUnavailable` у всех методов при недоступном сервере. `cmd/ledger`, `cmd/healthcheck` и `cmd/demo` тоже покрыты тестами.

Юнит-тесты сервиса работают на `internal/repository/memory` и spy-обёртке, репозитории memory и pg проходят один и тот же контракт-тест
(`internal/repository/repotest`). Интеграционные тесты `internal/repository/pg` и `internal/app` пропускаются, пока не задана `LEDGER_TEST_DATABASE_URL`.
Перед каждым тестом они выполняют `TRUNCATE budgets, expenses, user_revisions RESTART IDENTITY`, поэтому нужна отдельная база с применёнными миграциями.
БД-пакеты берут advisory-блокировку на весь прогон (`internal/testdb`) и идут по очереди; Redis в `app` заменён `miniredis`:

```sh
docker compose exec db createdb -U postgres ledger_test
goose -dir migrations postgres "postgres://postgres:postgres@localhost:5432/ledger_test?sslmode=disable" up
LEDGER_TEST_DATABASE_URL="postgres://postgres:postgres@localhost:5432/ledger_test?sslmode=disable" go test ./internal/repository/pg ./internal/app -v
```

CSV: `domain/csv_test.go` (формат, BOM, заголовок, пустые строки, номера строк, ошибки файла, лимит, round-trip) и `service/csv_test.go`
(сводка с ошибками разбора, валидации и бюджета по номерам строк, отмена с частичной сводкой). Кеш и ревизии: `service/cached_invalidate_test.go` (запись поднимает ревизию и не обращается к Redis, гонка запоздавшего `SET`, две реплики на общем miniredis, ошибки чтения и увеличения ревизии),
`service/cached_pause_test.go` (пауза после ошибки на подменённых часах, метрики), `service/revision_test.go`, контракт `RevisionRepository` в `repotest` (memory и pg),
`cache/cache_test.go` на miniredis, `app` - на PostgreSQL и miniredis, `internal/metrics` (счётчики через `prometheus/testutil`), `cmd/ledger` (`/metrics`, `LEDGER_METRICS_ADDR`, `LOG_LEVEL`).

Half-open и гистограммы: `service/cached_halfopen_test.go` (при 20 параллельных запросах после паузы идёт ровно один `GET`; успешная проба закрывает кеш, неудачная открывает паузу заново, отменённая и проба без вердикта освобождают слот; запись длительностей), `internal/metrics/metrics_test.go` (состояние, пробы, гистограммы в реестре и в текстовом выводе).

Строгий режим и CI. Без окружения интеграционные тесты пропускаются, чтобы `go test ./...` работал на чистой машине. Если задана `LEDGER_TEST_REQUIRE_INTEGRATION=1`, отсутствие `LEDGER_TEST_DATABASE_URL` или `LEDGER_TEST_REDIS_ADDR` проваливает тесты, а `testdb.Main` завершает прогон пакета с кодом 1 (`internal/testenv`: `Strict`, `SkipOrFail`, `Env`). Тесты самого режима (`testenv`, `testdb`, `redistest`) запускают тестовый бинарь подпроцессом и проверяют: без режима `SKIP` и код 0, с режимом `FAIL` и код 1. В [CI](../.github/workflows/ci.yml) режим включён.

Тесты на настоящем Redis (`cache/cache_redis_test.go`, `service` - `TestCachedRealRedisPausedServer`) пропускаются без `LEDGER_TEST_REDIS_ADDR` (в строгом режиме падают): проверяют `GET`/`SET`/TTL и `CLIENT PAUSE`
(клиент возвращает ошибку не дольше 300 мс, декоратор отвечает из PostgreSQL и открывает паузу). Из-за `CLIENT PAUSE` пакеты берут общий файловый замок (`internal/redistest`) и работают в базе 14:
`LEDGER_TEST_REDIS_ADDR=127.0.0.1:6379 go test ./internal/cache ./internal/service`.
Миграции: `app/migrate_test.go` проверяет идемпотентность на тестовой базе и применяет миграции к временной пустой базе (`CREATE DATABASE`, после теста `DROP`).

Импорт: `service/import_test.go` проверяет успешный путь, отказы, сортировку ошибок, лимит бюджета при 8 параллельных воркерах (повтор 20 раз), отмену посреди импорта
на заглушке `TxManager`, которая блокируется до `ctx.Done()` (без `time.Sleep`), остановку продюсера и отсутствие утечек горутин; `internal/app` добавляет такой же тест на PostgreSQL.
Под `-race` в docker: `docker run --rm -v "$PWD/..:/src" -w /src/ledger -e CGO_ENABLED=1 golang:1.26 go test -race ./...`.

Изоляция пользователей и помесячный бюджет: `service/isolation_test.go`, `grpcserver/isolation_test.go`, общий для memory и pg контракт-тест `repotest` (`monthly.go`: трата в октябре не блокирует ноябрь,
отчёт за месяц и квартал, граничные даты, конкурентное добавление не превышает лимит месяца), тесты миграций `00003` и `00005` (`app/migrate_userscope_test.go`, `TestMigration00005UserRevisions`). Устойчивость: `cache/cache_test.go` и
`service/cached_test.go` (недоступный Redis не задерживает запись, а запись Redis не использует), `grpcserver/serve_test.go` (лимиты сообщений). Формат CSV выписок - `domain/csv_test.go`.
