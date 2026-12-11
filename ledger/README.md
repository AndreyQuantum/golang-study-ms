# Ledger

Учёт транзакций и бюджетов по категориям. Данные хранятся в PostgreSQL, отчёты и список бюджетов кешируются в Redis на 30 секунд.
Код разложен по слоям (domain, repository, service, app), корневой пакет `ledger` - тонкая публичная точка входа, которую импортирует `gateway`;
демо-программа лежит в `cmd/ledger`. Глобального состояния нет: сервис создаёт фабрика `ledger.New(ctx)` (PostgreSQL и Redis)
или `ledger.NewInMemory()` (память, для тестов и демо).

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

Образ демо-программы собирается из корня репозитория: `docker build -f ledger/Dockerfile -t cashapp-ledger .` (подробности - в разделе [Docker](../README.md#docker) корневого README).

## Миграции

```sh
go install github.com/pressly/goose/v3/cmd/goose@latest
export DATABASE_URL="postgres://postgres:postgres@localhost:5432/cashapp?sslmode=disable"

goose -dir ./ledger/migrations postgres "$DATABASE_URL" up
goose -dir ./ledger/migrations postgres "$DATABASE_URL" down
```

Команды выполняются из корня репозитория. Таблицы: `budgets` (`category` уникальна, `limit_amount > 0`) и `expenses`
(`amount <> 0`, индекс `expenses_category_date_idx` по `(category, date)`).

Те же файлы встроены в бинарь: `migrations/embed.go` (`//go:embed *.sql`, `var FS embed.FS`). Без goose CLI схему применяет
`ledger.Migrate(ctx)`: DSN берётся из того же окружения, что у `ledger.New` (`DATABASE_URL` или `DB_*`), миграции применяет библиотека goose
(`internal/app/migrate.go`: Provider API, диалект postgres, стандартная таблица `goose_db_version`, advisory-блокировка на время миграции).
Таблица версий общая с goose CLI, поэтому `Migrate` идемпотентна: на мигрированной базе пишет `migrations: database is up to date (version 2)` и ничего не меняет.
`ledger.New` миграции не запускает.

## Переменные окружения

| Переменная       | По умолчанию | Описание                                                       |
|------------------|--------------|----------------------------------------------------------------|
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

Порядок: поднять PostgreSQL и Redis, применить миграции (`goose up`), запустить ledger, затем gateway.

```sh
cd ledger
go run ./cmd/ledger -seed budgets.json -demo
```

Флаги:

- `-seed budgets.json` — загрузить бюджеты из JSON-файла в базу через `Service.SetBudget`;
- `-demo` — добавить несколько тестовых транзакций за текущий месяц (в пределах лимита, сверх лимита, без бюджета, невалидную).

Программа показывает `CheckValid` на разных типах (без БД), подключается к PostgreSQL и Redis (`ledger.New`), печатает бюджеты,
транзакции и отчёт за текущий месяц. Отчёт запрашивается дважды: в логе первый запрос даёт `cache miss`, второй — `cache hit`.
Если подключиться не удалось, программа завершается с подсказкой: проверить, запущены ли PostgreSQL и Redis, верны ли
`DATABASE_URL`/`REDIS_*` и применены ли миграции.

## Кеш

| Ключ                              | Что хранит                 | TTL | Инвалидация                  |
|-----------------------------------|----------------------------|-----|------------------------------|
| `report:summary:<from>:<to>`      | отчёт за интервал          | 30s | все `report:summary:*` (SCAN + DEL) после успешных `AddTransaction` и `SetBudget` и после импорта (JSON и CSV) с `Accepted > 0` |
| `budgets:all`                     | список бюджетов            | 30s | `DEL` после успешного `SetBudget` |

Сброс отчётов делает `Cache.DeleteByPrefix(ctx, "report:summary:")`: в Redis это обход `SCAN` с `MATCH report:summary:*` (COUNT 100) и `DEL` найденных ключей после
каждого шага, без `KEYS`, который блокирует Redis на всё время обхода. Данные к этому моменту уже записаны, поэтому сброс идёт и после отмены `ctx` запроса
(контекст `context.WithoutCancel` с таймаутом 2 секунды): прерванный по таймауту импорт с принятыми элементами тоже сбрасывает кеш. Остаётся узкое окно: отчёт,
начатый до записи и сохранённый после сброса, проживёт в кеше до конца TTL.

Ошибки Redis только логируются, запрос выполняется напрямую через PostgreSQL. Если отчёта в кеше нет, он считается конкурентно:
список категорий (`SELECT DISTINCT`), затем горутина на категорию под `sync.WaitGroup` (не больше 8 одновременных запросов); подробности в
[корневом README](../README.md#отчёт-по-категориям). Отменённый расчёт (таймаут, отключение клиента) в кеш не пишется.

## Слои и зависимости

```
gateway ──> ledger (публичный пакет: алиасы типов, Service, New, NewInMemory)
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
- `migrations` импортирует только `embed`; встроенные миграции и библиотеку goose подключает только `app` (это тоже проверяет `arch_test.go`).

Каталог `internal` закрыт для других модулей, а `gateway` - отдельный модуль (`replace => ../ledger`), поэтому он не может импортировать
`ledger/internal/...`. Корневой пакет `ledger` выводит наружу всё нужное алиасами типов: `ledger.Service = service.Service`,
`ledger.Transaction = domain.Transaction`, `ledger.Budget`, `ledger.ReportSummary`, `ledger.CategoryTotal`, `ledger.ValidationError`,
`ledger.ImportSummary`, `ledger.ImportError` и `ledger.ErrBudgetExceeded` (плюс константы лимитов импорта). Алиас - это тот же самый тип, поэтому `errors.Is` и `errors.As` работают в gateway. Направление зависимостей
проверяют arch-тесты `ledger/arch_test.go` и `gateway/arch_test.go`.

## Публичный API

```go
type Service interface {
    SetBudget(ctx context.Context, b Budget) error
    ListBudgets(ctx context.Context) ([]Budget, error)
    AddTransaction(ctx context.Context, tx Transaction) (Transaction, error)
    ListTransactions(ctx context.Context) ([]Transaction, error)
    GetReportSummary(ctx context.Context, from, to time.Time) (ReportSummary, error)
    ImportTransactions(ctx context.Context, txs []Transaction, workers int) (ImportSummary, error)
    ExportTransactionsCSV(ctx context.Context) ([]byte, error)
    ImportTransactionsCSV(ctx context.Context, data []byte, workers int) (ImportSummary, error)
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

Первым параметром у всех методов идёт `ctx`. `SetBudget` и `AddTransaction` сначала вызывают `Validate`; `GetReportSummary` требует непустые
`from`/`to` и `from <= to`, иначе возвращает `*ValidationError`. `GetReportSummary` отменяется через `ctx`: ошибка оборачивает `context.Canceled` или
`context.DeadlineExceeded` (`errors.Is` работает), а все горутины расчёта и heartbeat завершены к возврату из метода. Транзакция в категории без бюджета добавляется без ограничений.

Отчёт: категории - объединение категорий с расходами за период и категорий с бюджетом (`Budgets.List`), по имени по возрастанию. У категории с бюджетом
заполнены `Budget` и `PercentOfBudget` (`total/budget*100` в целых центах, `Money.PercentOf`, округление до 2 знаков), у бюджета без расходов `Total` и процент - 0.
`Total` отчёта - сумма расходов. Пример JSON: `{"category":"еда","total":450,"budget":500,"percent_of_budget":90}`, `{"category":"такси","total":10}`.
Список бюджетов читается до запуска воркеров; суммы по-прежнему считает горутина на категорию с расходами, с heartbeat и отменой по `ctx`.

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

Значения `date`, `category` и `amount` обрезаются от пробелов, `description` берётся как есть. HTTP-эндпоинтов для CSV пока нет.

### Контекст и отмена

Gateway передаёт во все методы сервиса контекст запроса (`r.Context()`) с дедлайном от middleware `Timeout` (по умолчанию 2 секунды, `REQUEST_TIMEOUT`).
Отключение клиента или истёкший дедлайн отменяют работу с БД, а gateway отвечает 504. Все обращения к БД в `internal/repository/pg` идут через `QueryContext`,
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
go test ./... -cover
```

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
