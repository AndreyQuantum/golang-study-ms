# Ledger

Учёт транзакций и бюджетов по категориям - отдельный gRPC-сервис `ledger.v1.LedgerService` (`cmd/ledger`, порт 50051). Данные хранятся в PostgreSQL,
отчёты и список бюджетов кешируются в Redis на 30 секунд. Код разложен по слоям (domain, repository, service, app) и транспорту gRPC
(`internal/grpcserver`, `internal/grpcconv`). Наружу модуль отдаёт три публичных пакета: корневой `ledger` (интерфейс `Service`, типы, фабрики),
контракт `api/ledgerv1` (proto и сгенерированный код) и gRPC-клиент `ledgerclient`, которым пользуется `gateway`. Глобального состояния нет:
сервис создаёт фабрика `ledger.New(ctx)` (PostgreSQL и Redis) или `ledger.NewInMemory()` (память, для тестов).

| Программа | Что делает |
|-----------|------------|
| `cmd/ledger` | gRPC-сервер: `ledger.v1.LedgerService`, `grpc.health.v1.Health`, reflection; `-migrate` применяет миграции до старта |
| `cmd/healthcheck` | проверка `grpc.health.v1` для healthcheck контейнеров ledger и auth: код выхода 0 - `SERVING` |
| `cmd/demo` | демо-программа ранних ДЗ: работает с PostgreSQL и Redis напрямую через `ledger.New`, без gRPC |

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

Команды выполняются из корня репозитория. Таблицы: `budgets` (`category` уникальна в пределах пользователя, `limit_amount > 0`) и `expenses`
(`amount <> 0`, индекс `expenses_user_category_date_idx` по `(user_id, category, date)`).

Те же файлы встроены в бинарь: `migrations/embed.go` (`//go:embed *.sql`, `var FS embed.FS`). Без goose CLI схему применяет
`ledger.Migrate(ctx)`: DSN берётся из того же окружения, что у `ledger.New` (`DATABASE_URL` или `DB_*`), миграции применяет библиотека goose
(`internal/app/migrate.go`: Provider API, диалект postgres, стандартная таблица `goose_db_version`, advisory-блокировка на время миграции).
Таблица версий общая с goose CLI, поэтому `Migrate` идемпотентна: на мигрированной базе пишет `migrations: database is up to date (version 2)` и ничего не меняет.
`ledger.New` миграции не запускает. Сервер `cmd/ledger` с флагом `-migrate` вызывает `ledger.Migrate` до того, как начать слушать порт (так стартует ledger в compose);
без флага схема должна быть уже применена.

## Переменные окружения

| Переменная       | По умолчанию | Описание                                                       |
|------------------|--------------|----------------------------------------------------------------|
| `LEDGER_GRPC_ADDR` | `:50051`   | адрес gRPC-сервера `cmd/ledger`                                |
| `DATABASE_URL`   | —            | полный DSN PostgreSQL, приоритетнее `DB_*`                     |
| `DB_HOST`        | `localhost`  | хост PostgreSQL                                                |
| `DB_PORT`        | `5432`       | порт PostgreSQL                                                |
| `DB_USER`        | `postgres`   | пользователь                                                   |
| `DB_PASS`        | `postgres`   | пароль                                                         |
| `DB_NAME`        | `cashapp`    | база данных (`sslmode=disable`)                                |
| `REDIS_ADDR`     | `localhost:6379` | адрес Redis                                                |
| `REDIS_DB`       | `0`          | номер базы Redis                                               |
| `REDIS_PASSWORD` | пусто        | пароль Redis, если нужен                                       |

## Запуск

Порядок: поднять PostgreSQL и Redis, запустить ledger с `-migrate` (или применить миграции `goose up` заранее), затем gateway.

```sh
cd ledger
go run ./cmd/ledger -migrate
# migrations: ...
# ledger gRPC listening on 0.0.0.0:50051
```

Сервер подключается к PostgreSQL и Redis (`ledger.New`), регистрирует `LedgerService`, health (статус `SERVING` для `""` и для `ledger.v1.LedgerService`)
и reflection. Если подключиться не удалось, процесс завершается с ошибкой: проверьте, запущены ли PostgreSQL и Redis и верны ли `DATABASE_URL`/`REDIS_*`.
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

- `-seed budgets.json` — загрузить бюджеты из JSON-файла в базу через `Service.SetBudget`;
- `-demo` — добавить несколько тестовых транзакций за текущий месяц (в пределах лимита, сверх лимита, без бюджета, невалидную).

Демо показывает `CheckValid` на разных типах (без БД), печатает бюджеты, транзакции и отчёт за текущий месяц. Отчёт запрашивается дважды:
в логе первый запрос даёт `cache miss`, второй — `cache hit`.

## gRPC

Контракт - [api/ledgerv1/ledger.proto](api/ledgerv1/ledger.proto), пакет `ledger.v1`. Методы один в один повторяют `ledger.Service`
(это проверяет тест `api/ledgerv1/contract_test.go`): `SetBudget`, `ListBudgets`, `AddTransaction`, `ListTransactions`, `GetReportSummary`,
`ImportTransactions`, `ExportTransactionsCSV`, `ImportTransactionsCSV`. Деньги - `double`, даты - строки `YYYY-MM-DD`, CSV - `bytes`,
`budget` и `percent_of_budget` в отчёте - `optional double`. Код генерируется `go generate ./api/ledgerv1` (`protoc`, `protoc-gen-go`, `protoc-gen-go-grpc`).

Сервер (`internal/grpcserver`) переводит сообщения в доменные типы (`internal/grpcconv`), вызывает `ledger.Service` и переводит ошибки в коды:

| Ошибка сервиса | Код gRPC | Сообщение |
|----------------|----------|-----------|
| `*ValidationError` (в том числе неверная дата в запросе) | `INVALID_ARGUMENT` | текст ошибки; поле - в деталях `google.rpc.BadRequest` |
| `ErrBudgetExceeded` | `FAILED_PRECONDITION` | `budget exceeded` |
| `context.DeadlineExceeded` / `context.Canceled` | `DEADLINE_EXCEEDED` / `CANCELED` | |
| остальное | `INTERNAL` | `internal error`; подробности только в логе ledger |

Импорт (`ImportTransactions`, `ImportTransactionsCSV`) отвечает сводкой: `accepted`, `rejected`, ошибки с `index` (позиция в массиве или номер строки CSV),
`message`, видом `kind` (`VALIDATION`, `BUDGET_EXCEEDED`, `OTHER`) и полем `field`. Неверная дата одного элемента - отказ этого элемента, а не всего вызова.

**Частичная сводка.** Ответ после дедлайна вызова до клиента не дойдёт, поэтому в запросе импорта есть мягкий дедлайн `soft_timeout_ms`. Сервер прерывает
импорт по нему (или по отмене вызова) и возвращает обычный ответ: сводку обработанного, `interrupted = true` и `reason` (`deadline exceeded` или `canceled`).
Принятые элементы остаются в базе, кеш отчётов сбрасывается.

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

| Ключ                              | Что хранит                 | TTL | Инвалидация                  |
|-----------------------------------|----------------------------|-----|------------------------------|
| `report:summary:<user>:<from>:<to>` | отчёт за интервал          | 30s | все `report:summary:<user>:*` этого пользователя (SCAN + DEL) после успешных `AddTransaction` и `SetBudget` и после импорта (JSON и CSV) с `Accepted > 0` |
| `budgets:<user>`                  | список бюджетов            | 30s | `DEL` после успешного `SetBudget` |

Сброс отчётов делает `Cache.DeleteByPrefix(ctx, "report:summary:")`: в Redis это обход `SCAN` с `MATCH report:summary:*` (COUNT 100) и `DEL` найденных ключей после
каждого шага, без `KEYS`, который блокирует Redis на всё время обхода. Данные к этому моменту уже записаны, поэтому сброс идёт и после отмены `ctx` запроса
(контекст `context.WithoutCancel` с таймаутом 2 секунды): прерванный по таймауту импорт с принятыми элементами тоже сбрасывает кеш. Остаётся узкое окно: отчёт,
начатый до записи и сохранённый после сброса, проживёт в кеше до конца TTL.

Ошибки Redis только логируются, запрос выполняется напрямую через PostgreSQL. Если отчёта в кеше нет, он считается конкурентно:
список категорий (`SELECT DISTINCT`), затем горутина на категорию под `sync.WaitGroup` (не больше 8 одновременных запросов); подробности - в разделе
[Отчёт](#отчёт). Отменённый расчёт (таймаут, отключение клиента) в кеш не пишется.

## Слои и зависимости

```
gateway ──> ledgerclient ──> api/ledgerv1 (proto)  ── gRPC ──>  cmd/ledger ──> internal/grpcserver ──> ledger.Service
   │            │                                                                    │
   │            └──> internal/grpcconv <─────────────────────────────────────────────┘   перевод типов proto <-> domain
   └──> ledger (публичный пакет: алиасы типов, Service, New, NewInMemory, Migrate)
                │
                ▼
           internal/app        фабрика: окружение, подключение, сборка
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
- `internal/app` - единственное место, где собирают всё вместе и знают про `internal/db` и `internal/cache`.
- Корневой пакет `ledger` зависит от `domain`, `service` и `app`.
- Транспорт: `internal/grpcserver` и `internal/grpcconv` не знают про хранилище и `app` (работают с `ledger.Service` и domain),
  `ledgerclient` не знает про хранилище, `app`, `service` и сервер, `api/ledgerv1` не импортирует пакеты модуля; domain, service и корневой пакет не знают про gRPC.
- `migrations` импортирует только `embed`; встроенные миграции и библиотеку goose подключает только `app` (это тоже проверяет `arch_test.go`).

Каталог `internal` закрыт для других модулей, а `gateway` - отдельный модуль (`replace => ../ledger`), поэтому он не может импортировать
`ledger/internal/...`. Корневой пакет `ledger` выводит наружу всё нужное алиасами типов: `ledger.Service = service.Service`,
`ledger.Transaction = domain.Transaction`, `ledger.Budget`, `ledger.ReportSummary`, `ledger.CategoryTotal`, `ledger.ValidationError`,
`ledger.ImportSummary`, `ledger.ImportError` и `ledger.ErrBudgetExceeded` (плюс константы лимитов импорта). Алиас - это тот же самый тип, поэтому `errors.Is` и `errors.As` работают в gateway. Направление зависимостей
проверяют arch-тесты `ledger/arch_test.go` и `gateway/arch_test.go`.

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
    Budget          *float64 `json:"budget,omitempty"`            // только у категорий с бюджетом
    PercentOfBudget *float64 `json:"percent_of_budget,omitempty"` // Total/Budget*100, 2 знака
}

type ImportSummary struct { Accepted, Rejected int; Errors []ImportError } // Errors не nil, по возрастанию Index
type ImportError struct { Index int; Err error }                          // Unwrap: errors.Is(ErrBudgetExceeded), errors.As(*ValidationError)
const DefaultImportWorkers, MaxImportWorkers, MaxImportItems = 4, 32, 1000

func New(ctx context.Context) (Service, func() error, error) // PostgreSQL + Redis
func NewInMemory() Service                                     // репозитории в памяти, без кеша
func Migrate(ctx context.Context) error                        // встроенные миграции goose, DSN из DATABASE_URL / DB_*
func CheckValid(v Validatable) error
var ErrBudgetExceeded error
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
с бюджетом (поля - указатели `*float64`, поэтому `0` не пропадает из JSON); у бюджета без расходов `total` и процент равны 0. Процент = `total / budget * 100`,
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

`ledger.New(ctx)` читает окружение (`DATABASE_URL` или `DB_*`, `REDIS_*`), подключается к PostgreSQL и Redis, проверяя оба соединения (`ctx` доходит
до `Ping`), пишет в лог `connected to PostgreSQL (...)` и `connected to Redis (...)` и возвращает `(Service, closeFn, error)`. Сервис собран
как `service.NewCached(service.New(repos, txManager), redis)`. При ошибке возвращается `nil, nil, err`, а уже открытые соединения закрываются.
`closeFn` закрывает Redis и пул PostgreSQL, повторный вызов безопасен. Миграции фабрика не запускает: схема применяется отдельно (`goose up` или `ledger.Migrate`).

### Атомарность проверки лимита

Правило "сумма расходов по категории + новая сумма <= лимит" живёт в сервисе (`internal/service`), а не в SQL. Чтобы параллельные запросы
не превысили лимит вместе, сервис выполняет проверку и вставку внутри `TxManager.WithinTx`:

1. `Budgets.GetByCategoryForUpdate(category)` - читает бюджет и блокирует его;
2. `Expenses.SumByCategory(category)` - сумма в центах;
3. если `sum + новая > лимит` - `ErrBudgetExceeded`, иначе `Expenses.Add` (последняя операция внутри транзакции).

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
Если принята хотя бы одна транзакция (и при частичной сводке с ошибкой `ctx`), кеш-декоратор сбрасывает кеш отчётов, как после `AddTransaction`.

### CSV

`ExportTransactionsCSV(ctx)` берёт `ListTransactions` и пишет `domain.FormatTransactionsCSV`: заголовок `id,date,category,amount,description`, порядок как у
`ListTransactions`, `date` - `YYYY-MM-DD`, `amount` - `strconv.FormatFloat(v, 'f', -1, 64)`, экранирование `encoding/csv`.

`ImportTransactionsCSV(ctx, data, workers)`:

1. `workers` проверяется так же, как в `ImportTransactions` (от 1 до 32).
2. `domain.ParseTransactionsCSV` разбирает файл: BOM в начале игнорируется, первая непустая запись - заголовок, колонки по имени без учёта регистра и пробелов
   (обязательны `date`, `category`, `amount`; `description` и `id` необязательны, `id` игнорируется; лишние колонки игнорируются), пустые строки пропускаются,
   но нумерация строк файла сохраняется (`csv.Reader.FieldPos`). Ошибки файла - `*ValidationError` с `Field == "file"`: `csv file is empty`,
   `missing required column "date"`, `duplicate column "amount"`, `invalid csv: ...`, `too many rows: at most 1000 per file` (больше `MaxImportItems` строк данных).
3. Ошибки строки (`row must have N fields, got M`, `date must be in YYYY-MM-DD format`, `amount must be a number`, затем обычная `Validate`) сразу идут в сводку
   с `Index` = номер строки файла (заголовок - 1, первая строка данных - 2).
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
блокировка снимается. Ошибки Redis, в том числе из-за отменённого контекста, только логируются; декоратор кеша передаёт `ctx` и в Redis, и во внутренний сервис.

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
импорт и экспорт CSV, ошибки файла, отменённый `ctx`) против `ledger.NewInMemory()` и против `ledgerclient.New` поверх gRPC-сервера на том же сервисе:
результаты обоих должны совпасть с ожидаемыми. `ledgerclient/client_test.go` проверяет частичную сводку по таймауту (обе реализации отдают одно и то же)
и `ErrUnavailable` у всех методов при недоступном сервере. `cmd/ledger`, `cmd/healthcheck` и `cmd/demo` тоже покрыты тестами.

Юнит-тесты сервиса работают на `internal/repository/memory` и spy-обёртке, репозитории memory и pg проходят один и тот же контракт-тест
(`internal/repository/repotest`). Интеграционные тесты `internal/repository/pg` и `internal/app` пропускаются, пока не задана `LEDGER_TEST_DATABASE_URL`.
Перед каждым тестом они выполняют `TRUNCATE budgets, expenses RESTART IDENTITY`, поэтому нужна отдельная база с применёнными миграциями.
БД-пакеты берут advisory-блокировку на весь прогон (`internal/testdb`) и идут по очереди; Redis в `app` заменён `miniredis`:

```sh
docker compose exec db createdb -U postgres cashapp_test
goose -dir migrations postgres "postgres://postgres:postgres@localhost:5432/cashapp_test?sslmode=disable" up
LEDGER_TEST_DATABASE_URL="postgres://postgres:postgres@localhost:5432/cashapp_test?sslmode=disable" go test ./internal/repository/pg ./internal/app -v
```

CSV: `domain/csv_test.go` (формат, BOM, заголовок, пустые строки, номера строк, ошибки файла, лимит, round-trip) и `service/csv_test.go`
(сводка с ошибками разбора, валидации и бюджета по номерам строк, отмена с частичной сводкой). Сброс кеша: `service/cached_invalidate_test.go` на спай-кеше,
`cache/cache_test.go` на miniredis (хук go-redis проверяет, что вызывается `SCAN`, а не `KEYS`), `app` - на PostgreSQL и miniredis.
Миграции: `app/migrate_test.go` проверяет идемпотентность на тестовой базе и применяет миграции к временной пустой базе (`CREATE DATABASE`, после теста `DROP`).

Импорт: `service/import_test.go` проверяет успешный путь, отказы, сортировку ошибок, лимит бюджета при 8 параллельных воркерах (повтор 20 раз), отмену посреди импорта
на заглушке `TxManager`, которая блокируется до `ctx.Done()` (без `time.Sleep`), остановку продюсера и отсутствие утечек горутин; `internal/app` добавляет такой же тест на PostgreSQL.
Под `-race` в docker: `docker run --rm -v "$PWD/..:/src" -w /src/ledger -e CGO_ENABLED=1 golang:1.27 go test -race ./...`.
