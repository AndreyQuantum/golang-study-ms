# golang-study

Учебный проект: набор Go-сервисов для учёта личных финансов.

| Сервис    | Описание |
|-----------|----------|
| `gateway` | HTTP-шлюз на chi: REST API для транзакций, бюджетов и отчётов. Работает с интерфейсом `ledger.Service` и ничего не знает про PostgreSQL и Redis. |
| `ledger`  | Учёт транзакций и бюджетов по категориям с проверкой лимитов. Слои domain, repository, service и app; данные хранятся в PostgreSQL, отчёты и список бюджетов кешируются в Redis. |

Каждый сервис — отдельный Go-модуль. `gateway` подключает `ledger` через `replace => ../ledger` в `gateway/go.mod`, `go.work` не нужен.
Подробности по сервисам: [ledger/README.md](ledger/README.md), [gateway/README.md](gateway/README.md).

## Структура

```
docker-compose.yml           стенд: db (PostgreSQL 17), redis (Redis 7) и gateway
.dockerignore                что не попадает в контекст сборки образов
scripts/compose-smoke.sh     проверка стенда compose: образы, healthcheck, эндпоинты, graceful shutdown
ledger/
  ledger.go                  публичная точка входа: алиасы типов, Service, New, NewInMemory, CheckValid, ErrBudgetExceeded
  internal/domain/           сущности и валидация, Money, ошибки, интерфейсы репозиториев и TxManager, ParseBudgets, ImportSummary и лимиты импорта (import.go),
                             формат и разбор CSV (csv.go)
  internal/repository/memory/  репозитории в памяти (юнит-тесты, режим без БД)
  internal/repository/pg/    репозитории PostgreSQL: только SQL, транзакция и FOR UPDATE
  internal/repository/repotest/  общий контракт-тест репозиториев для memory и pg
  internal/service/          интерфейс Service, бизнес-логика (правило бюджета, конкурентный отчёт с heartbeat и процентом от бюджета), кеш-декоратор
                             со сбросом отчётов после записей, пакетный импорт пулом воркеров (import.go), экспорт и импорт CSV (csv.go)
  internal/app/              фабрика New(ctx) и NewInMemory(): окружение, подключение, сборка; Migrate - встроенные миграции goose
  internal/db/               подключение к PostgreSQL (pgx), DSN из окружения, пул соединений
  internal/cache/            Redis-клиент (go-redis v9), JSON с TTL, DeleteByPrefix (SCAN + DEL)
  internal/testdb/           хелперы интеграционных тестов (используются только из _test.go)
  migrations/                миграции goose (*.sql) и embed.go: они же встроены в бинарь (migrations.FS) для ledger.Migrate
  cmd/ledger/                демо-программа
  Dockerfile                 multi-stage сборка образа демо-программы (контекст сборки - корень репозитория)
gateway/
  main.go                    HTTP-сервер на :8080, graceful shutdown; сервис берёт из ledger.New
  internal/api/              роутер, Handler поверх ledger.Service, DTO, middleware (логирование, Content-Type, таймаут запроса),
                             пакетный импорт POST /api/transactions/bulk (bulk.go)
  Dockerfile                 multi-stage сборка образа gateway (контекст сборки - корень репозитория)
```

Зависимости направлены внутрь: `gateway` -> `ledger` (публичный пакет) -> `app` -> `service` -> `domain` <- `repository/*`.
`domain` и `service` не знают про базы данных, `repository/*` не знают про сервис, а про подключение к PostgreSQL и Redis знает только `app`.
Это проверяют arch-тесты (`ledger/arch_test.go`, `gateway/arch_test.go`).

Gateway - отдельный модуль и не может импортировать `ledger/internal/...` (правило Go для каталогов `internal`). Поэтому корневой пакет
`ledger` - тонкая публичная обёртка: он выводит наружу нужные типы алиасами (`ledger.Service = service.Service`,
`ledger.Transaction = domain.Transaction`, ...) и фабрику `ledger.New`. Алиасы дают те же типы, поэтому `errors.Is(err, ledger.ErrBudgetExceeded)`
и `errors.As` работают в gateway как раньше.

## Требования

- Go 1.26+
- Docker и Docker Compose (PostgreSQL, Redis и образы сервисов)
- goose: `go install github.com/pressly/goose/v3/cmd/goose@latest`

## Быстрый старт

Команды выполняются из корня репозитория.

1. Поднять PostgreSQL и Redis:

   ```sh
   docker compose up -d db redis
   ```

   Сервис называется `db`. Если раньше стенд поднимался со старым сервисом `postgres`, добавьте `--remove-orphans`:
   `docker compose up -d --remove-orphans db redis` (том `pgdata` с данными сохраняется). Без списка сервисов `docker compose up -d` поднимет ещё и gateway.

   Вместо compose можно запустить контейнеры вручную:

   ```sh
   docker run -d --name cashapp-postgres -e POSTGRES_USER=postgres -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=cashapp -p 5432:5432 postgres:17-alpine
   docker run -d --name cashapp-redis -p 6379:6379 redis:7-alpine
   ```

2. Применить миграции (откат — та же команда с `down`):

   ```sh
   export DATABASE_URL="postgres://postgres:postgres@localhost:5432/cashapp?sslmode=disable"
   goose -dir ./ledger/migrations postgres "$DATABASE_URL" up
   ```

3. Запустить ledger: он покажет демонстрацию `CheckValid`, подключится к базам, загрузит бюджеты из `budgets.json` и напечатает данные.

   ```sh
   cd ledger && go run ./cmd/ledger -seed budgets.json && cd ..
   ```

4. Запустить gateway:

   ```sh
   cd gateway && go run .
   ```

Если порт 5432 уже занят, поменяйте проброс порта в `docker-compose.yml` и порт в `DATABASE_URL`.

### Переменные окружения

| Переменная       | По умолчанию     | Описание |
|------------------|------------------|----------|
| `DATABASE_URL`   | —                | полный DSN PostgreSQL, приоритетнее `DB_*` |
| `DB_HOST`, `DB_PORT` | `localhost`, `5432` | адрес PostgreSQL |
| `DB_USER`, `DB_PASS` | `postgres`, `postgres` | учётные данные |
| `DB_NAME`        | `cashapp`        | база данных, `sslmode=disable` |
| `REDIS_ADDR`     | `localhost:6379` | адрес Redis |
| `REDIS_DB`       | `0`              | номер базы Redis |
| `REDIS_PASSWORD` | пусто            | пароль Redis |
| `REQUEST_TIMEOUT` | `2s`            | только gateway: таймаут запроса, длительность Go (`50ms`, `2s`, `1m`) |

Ledger и gateway при старте вызывают фабрику `ledger.New(ctx)`: она подключается к PostgreSQL и Redis, пишет в лог `connected to PostgreSQL (...)` и
`connected to Redis (...)` и возвращает сервис и `closeFn` для закрытия соединений. Если подключиться не удалось, процесс завершается с понятной ошибкой.
Миграции фабрика не запускает: схему применяют отдельно через `goose up` или вызовом `ledger.Migrate(ctx)` (см. ниже).

### Встроенные миграции

Файлы `ledger/migrations/*.sql` встроены в бинарь через `embed` (`ledger/migrations/embed.go`, `migrations.FS`). `ledger.Migrate(ctx)` применяет их
библиотекой goose (Provider API, диалект postgres, стандартная таблица версий `goose_db_version`) к базе из того же окружения, что и `ledger.New`
(`DATABASE_URL` или `DB_*`). Таблица та же, что у goose CLI, поэтому вызов идемпотентен: на уже мигрированной базе он ничего не меняет и пишет в лог
`migrations: database is up to date (version 2)`, на пустой - применяет всё (`migrations: applied 2, version 2`). Параллельные запуски сериализуются
advisory-блокировкой PostgreSQL. `ledger.New` миграции по-прежнему не запускает; флага в демо-программе пока нет, вызов делает сам потребитель библиотеки.

## Docker

Стенд из HW11 - три сервиса в `docker-compose.yml`: `db` (PostgreSQL 17), `redis` (Redis 7) и `gateway` (собирается из `gateway/Dockerfile`).
Все команды выполняются из корня репозитория.

1. Поднять базу и Redis и дождаться статуса `healthy` (healthcheck базы - `pg_isready -U postgres -d cashapp`, Redis - `redis-cli ping`):

   ```sh
   docker compose up -d db redis
   docker compose ps
   ```

2. Применить миграции с хоста через проброшенный порт 5432. Имя базы в этом проекте `cashapp`; `cashcraft` из задания - та же база, только под другим именем.

   ```sh
   export DATABASE_URL="postgres://postgres:postgres@localhost:5432/cashapp?sslmode=disable"
   goose -dir ./ledger/migrations postgres "$DATABASE_URL" up
   ```

   Миграции автоматически не применяются (отдельного сервиса миграций нет). Без них gateway стартует, но запросы к данным вернут 500.

3. Собрать и запустить gateway, проверить статус и логи:

   ```sh
   docker compose up -d --build gateway
   docker compose ps          # gateway: healthy
   docker compose logs gateway
   ```

   Внутри сети compose gateway ходит в базу и Redis по именам сервисов: `DATABASE_URL=postgres://postgres:postgres@db:5432/cashapp?sslmode=disable`,
   `REDIS_ADDR=redis:6379`. Gateway ждёт, пока у `db` и `redis` появится `healthy` (`depends_on` с `condition: service_healthy`), потому что без них он не стартует.

4. Проверить снаружи, с хоста (остальные эндпоинты - в примерах cURL ниже):

   ```sh
   curl http://localhost:8080/ping
   curl -X POST http://localhost:8080/api/budgets -H "Content-Type: application/json" -d '{"category":"food","limit":500}'
   curl -X POST http://localhost:8080/api/transactions -H "Content-Type: application/json" -d '{"amount":450,"category":"food","description":"lunch","date":"2025-09-10"}'
   curl http://localhost:8080/api/transactions
   curl "http://localhost:8080/api/reports/summary?from=2025-09-01&to=2025-09-30"
   curl -X POST http://localhost:8080/api/transactions/bulk -H "Content-Type: application/json" \
     -d '[{"amount":5,"category":"taxi","date":"2025-09-12"},{"amount":5,"category":"taxi","date":"12.09.2025"}]'
   ```

   и изнутри контейнера (в образе есть `wget` из busybox, им же работает healthcheck):

   ```sh
   docker compose exec gateway wget -qO- http://localhost:8080/ping
   ```

5. Остановить: `docker compose down` оставляет данные (том `pgdata`), `docker compose down -v` удаляет и том, то есть всю базу.

Переменные compose, все необязательные: `DB_PORT`, `REDIS_PORT`, `GATEWAY_PORT` (хост-порты, по умолчанию 5432, 6379, 8080) и `REQUEST_TIMEOUT` (по умолчанию `2s`).
Для локальной разработки по-прежнему хватает `docker compose up -d db redis` и запуска `go run .` на хосте.

### Образы

```sh
docker build -f gateway/Dockerfile -t cashapp-gateway .
docker build -f ledger/Dockerfile -t cashapp-ledger .
```

Gateway без базы и Redis не стартует, поэтому одиночный `docker run` работает только рядом с ними. Пример при базе и Redis на хосте (из контейнера хост виден как `host.docker.internal`):

```sh
docker run --rm -p 8080:8080 \
  -e DATABASE_URL="postgres://postgres:postgres@host.docker.internal:5432/cashapp?sslmode=disable" \
  -e REDIS_ADDR=host.docker.internal:6379 cashapp-gateway
```

Образ ledger собирается, но в compose не входит: он запускает демо-программу (`-seed budgets.json`), и сервисом он станет позже. Gateway использует ledger как библиотеку.

**Почему контекст сборки - корень репозитория, а не `./gateway`.** Gateway подключает ledger через `replace => ../ledger` в `gateway/go.mod`. Docker видит только файлы
внутри контекста, поэтому при сборке из `./gateway` каталога `ledger` в образе не окажется и `go build` не найдёт модуль. Контекст - корень, а нужный Dockerfile выбирается ключом `-f`
(в compose - `build: { context: ., dockerfile: gateway/Dockerfile }`). Для единообразия так же собирается и `ledger/Dockerfile`. Корневой `.dockerignore` отсекает `.git`, файлы покрытия, бинарники, README и скрипты.

Как устроена сборка:

- Builder - `golang:1.26-alpine` (в `go.mod` указан `go 1.26.0`, образ `golang:1.24-alpine` из примера задания не подошёл бы).
- Сначала копируются только `go.mod` и `go.sum` обоих модулей и выполняется `go mod download`, потом исходники: пока зависимости не менялись, слой с ними берётся из кеша, и правка кода пересобирает только последние слои.
- Бинарь собирается с `CGO_ENABLED=0 -trimpath -ldflags "-s -w"`, поэтому запускается в минимальном `alpine` без Go. Процесс работает от непривилегированного пользователя `app`.
- `ENTRYPOINT` записан в exec-форме: процесс получает SIGTERM от `docker stop` и завершается через graceful shutdown (в логе `gateway stopped`).

### Проверка стенда

`bash scripts/compose-smoke.sh` собирает образы, поднимает стенд в отдельном проекте compose `hw11smoke` на портах 15432, 16379 и 18080, применяет миграции, проверяет все эндпоинты
(включая summary и bulk), `wget` внутри контейнера, данные в базе, перезапуск и остановку gateway, затем сносит только свой проект. Рабочий стенд и его данные скрипт не трогает. `KEEP=1` оставляет стенд после проверки.

## API

Все ответы — JSON с `Content-Type: application/json; charset=utf-8`. Каждый запрос логируется: метод, путь, статус, длительность.

| Метод  | Путь                   | Описание | Успех |
|--------|------------------------|----------|-------|
| `GET`  | `/ping`                | `{"message":"pong"}` | 200 |
| `POST` | `/api/transactions`    | добавить транзакцию | 201 |
| `POST` | `/api/transactions/bulk` | пакетный импорт массива транзакций пулом воркеров, `?workers=` | 200 |
| `GET`  | `/api/transactions`    | список транзакций, новые сверху; пустой список — `[]` | 200 |
| `POST` | `/api/budgets`         | создать или обновить бюджет категории | 201 |
| `GET`  | `/api/budgets`         | список бюджетов по категориям; пустой список — `[]` | 200 |
| `GET`  | `/api/reports/summary` | суммы по категориям за интервал `?from=YYYY-MM-DD&to=YYYY-MM-DD` | 200 |

Тело транзакции: `{"amount":450,"category":"еда","description":"ланч","date":"2025-09-10"}`. Тело бюджета: `{"category":"еда","limit":5000}`.
Неизвестные поля, пустое тело, лишние данные после объекта и тело больше 1 MiB отклоняются с кодом 400.

Ошибки имеют вид `{"error":"текст"}`:

| Код | Когда |
|-----|-------|
| 400 | некорректный JSON, неверный формат даты, ошибка валидации (`amount must be positive`, `category must not be empty`, ...), отчёт без `from`/`to` или с `from` позже `to`, для `bulk` - не массив, больше 1000 элементов, неверный `workers` |
| 404 | неизвестный путь |
| 405 | метод не поддерживается для пути |
| 409 | транзакция превышает бюджет категории: `{"error":"budget exceeded"}` |
| 500 | внутренняя ошибка: `{"error":"internal server error"}` |
| 504 | время обработки вышло или запрос отменён: `{"error":"request timeout"}`; у `bulk` в тело добавлена частичная сводка |

Транзакция в категории без бюджета добавляется без ограничений.

Контекст запроса `r.Context()` с дедлайном от middleware `Timeout` (по умолчанию 2 секунды, см. [Таймауты запросов](#таймауты-запросов)) передаётся
во все методы сервиса: если клиент отключился или время вышло, работа с БД отменяется и запрос завершается ответом 504. В HW7 записи и списки шли
с `context.Background()` и таймаутом 5 секунд, а отчёт - с контекстом запроса без таймаута; в HW8 таймаут 5 секунд стоял в каждом handler.
Теперь единственный источник дедлайна - middleware.

### Примеры cURL

```sh
curl -X POST http://localhost:8080/api/budgets -H "Content-Type: application/json" -d '{"category":"еда","limit":500}'
# 201 {"category":"еда","limit":500}

curl -X POST http://localhost:8080/api/transactions \
  -H "Content-Type: application/json" \
  -d '{"amount":450,"category":"еда","description":"ланч","date":"2025-09-10"}'
# 201 {"id":1,"amount":450,"category":"еда","description":"ланч","date":"2025-09-10"}

curl -X POST http://localhost:8080/api/transactions -H "Content-Type: application/json" -d '{"amount":450,"category":"еда","description":"ужин","date":"2025-09-11"}'
# 409 {"error":"budget exceeded"}

curl -X POST http://localhost:8080/api/transactions -H "Content-Type: application/json" -d '{"amount":-1,"category":"еда","date":"2025-09-10"}'
# 400 {"error":"amount must be positive"}

curl http://localhost:8080/api/transactions
curl http://localhost:8080/api/budgets

curl "http://localhost:8080/api/reports/summary?from=2025-09-01&to=2025-09-30"
curl "http://localhost:8080/api/reports/summary?from=2025-09-01&to=2025-09-30"
# 200 {"from":"2025-09-01","to":"2025-09-30","total":450,"categories":[{"category":"еда","total":450}]}
```

Первый запрос отчёта считается в PostgreSQL, в логе gateway появляется `cache miss report:summary:2025-09-01:2025-09-30`. Повторный запрос
в течение 30 секунд отдаётся из Redis (`cache hit`). Кеш отчёта сбрасывается после записей: после успешного `AddTransaction`, после импорта
(bulk и CSV), принявшего хотя бы одну транзакцию (в том числе при 504 с частичной сводкой), и после `SetBudget` удаляются все ключи `report:summary:*`
(обход `SCAN MATCH report:summary:*` и `DEL` пачками, без блокирующего `KEYS`). Следующий запрос отчёта снова даёт `cache miss` и видит новые данные.
Список бюджетов кешируется под ключом `budgets:all` на 30 секунд и удаляется после каждого `SetBudget`.
Если Redis недоступен во время работы, ошибка пишется в лог, а запрос выполняется напрямую через PostgreSQL.

Данные хранятся в PostgreSQL и переживают перезапуск ledger и gateway.

### Пакетный импорт

`POST /api/transactions/bulk` принимает JSON-массив тех же объектов, что и `POST /api/transactions`, и добавляет их пулом воркеров (HW10).
Строгий разбор тот же: неизвестные поля, лишние данные после массива, пустое тело и тело больше 1 MiB дают 400. Не массив (объект, `null`)
и больше 1000 элементов - тоже 400. Пустой массив `[]` допустим и даёт нулевую сводку.

Параметр `?workers=N` - число воркеров: по умолчанию 4, допустимо от 1 до 32, иначе 400 `{"error":"workers must be an integer between 1 and 32"}`.

Каждый элемент обрабатывается независимо и проходит тот же путь, что одиночная транзакция: валидация, правило бюджета и вставка в одной транзакции БД
под блокировкой бюджета. Поэтому сколько бы воркеров ни работало, лимит категории не превышается. Пакет целиком не откатывается: принятые элементы остаются
в базе, отказ одного элемента не мешает остальным. Порядок вставки при `workers > 1` не определён (при `workers=1` сохраняется исходный).

Ответ 200 приходит и при частичных отказах:

```json
{"accepted":10,"rejected":2,"errors":[{"index":3,"error":"date must be in YYYY-MM-DD format"},{"index":11,"error":"budget exceeded"}]}
```

`index` - позиция элемента в исходном массиве запроса. Тексты ошибок те же, что у одиночного endpoint (`amount must be positive`, `budget exceeded`, ...);
неожиданные ошибки хранилища наружу не отдаются (`internal error`), подробности пишутся в лог. `errors` всегда массив, при отсутствии отказов - `[]`.
Элементы с неверной датой отклоняются в gateway и в ledger не отправляются, но индексы в ответе остаются исходными.

Если время вышло (`REQUEST_TIMEOUT`) или клиент отключился, ответ 504 несёт частичную сводку: `{"error":"request timeout","accepted":N,"rejected":M,"errors":[...]}`.
Необработанные и прерванные элементы не считаются ни принятыми, ни отклонёнными, а уже принятые остаются в базе. Для больших пакетов стоит поднять `REQUEST_TIMEOUT`
(по умолчанию 2 секунды). Если принят хотя бы один элемент (даже при 504), кеш отчёта сбрасывается, как и после одиночной транзакции.

```sh
# бюджет 100 на food, пакет из 20 транзакций по 10 и 8 воркеров
curl -X POST "http://localhost:8080/api/transactions/bulk?workers=8" -H "Content-Type: application/json" -d @batch.json
# 200 {"accepted":10,"rejected":10,"errors":[{"index":10,"error":"budget exceeded"}, ...]}

curl -X POST http://localhost:8080/api/transactions/bulk -H "Content-Type: application/json" \
  -d '[{"amount":5,"category":"taxi","date":"2026-10-01"},{"amount":5,"category":"taxi","date":"01.10.2026"},{"amount":-3,"category":"taxi","date":"2026-10-01"}]'
# 200 {"accepted":1,"rejected":2,"errors":[{"index":1,"error":"date must be in YYYY-MM-DD format"},{"index":2,"error":"amount must be positive"}]}

curl -X POST "http://localhost:8080/api/transactions/bulk?workers=0" -H "Content-Type: application/json" -d '[]'
# 400 {"error":"workers must be an integer between 1 and 32"}

curl -X POST http://localhost:8080/api/transactions/bulk -H "Content-Type: application/json" -d '{"amount":1}'
# 400 {"error":"request body must be a JSON array of transactions"}

# gateway запущен с REQUEST_TIMEOUT=1ms
# 504 {"error":"request timeout","accepted":0,"rejected":0,"errors":[]}
```

Устройство пула описано в [ledger/README.md](ledger/README.md#пакетный-импорт).

### Отчёт по категориям

```sh
curl "http://localhost:8080/api/reports/summary?from=2025-09-01&to=2025-09-30"
# 200 {"from":"2025-09-01","to":"2025-09-30","total":450,"categories":[{"category":"еда","total":450}]}
```

Коды: 200 - отчёт; 400 - нет `from`/`to`, неверный формат даты или `from` позже `to`; 504 - время вышло или запрос отменён.

**Процент от бюджета (ledger).** `GetReportSummary` в ledger возвращает расширенный отчёт:

```json
{"from":"2025-09-01","to":"2025-09-30","total":450,"categories":[
  {"category":"еда","total":450,"budget":500,"percent_of_budget":90},
  {"category":"кино","total":0,"budget":100,"percent_of_budget":0},
  {"category":"такси","total":10}]}
```

Категории - объединение категорий с расходами за период и категорий с бюджетом, по имени по возрастанию. `budget` и `percent_of_budget` есть только у категорий
с бюджетом (поля - указатели `*float64`, поэтому `0` не пропадает из JSON); у бюджета без расходов `total` и процент равны 0. Процент = `total / budget * 100`,
считается в целых центах (`Money.PercentOf`) и округляется до 2 знаков, перерасход даёт больше 100. `total` - сумма расходов за период. HTTP-слой gateway
пока переводит отчёт в свой DTO без этих полей и отдаёт прежний формат (`category`, `total`); вывод новых полей - задача gateway.

Если отчёта нет в кеше, он считается конкурентно (HW9):

1. Репозиторий отдаёт список категорий, по которым есть расходы за интервал (`SELECT DISTINCT category ... ORDER BY category`), и список бюджетов.
2. Для каждой категории запускается своя горутина: она считает сумму за период (`SumByCategoryBetween`). Работа координируется через `sync.WaitGroup`.
   Каждая горутина пишет результат в свой слот заранее выделенного среза, общего `map` и мьютекса нет; после `Wait` результаты сводятся в ответ.
   Одновременно к БД идёт не больше 8 запросов (горутина берёт слот семафора до запроса), чтобы пул соединений не исчерпывался при сотнях категорий.
3. Отмена `ctx` (таймаут или отключение клиента) останавливает воркеров: они проверяют контекст до работы, а запросы к БД идут с `ctx`
   (`QueryContext`/`QueryRowContext`), поэтому pgx при отмене прерывает запрос и на стороне PostgreSQL: закрывает соединение и шлёт серверу запрос отмены (`CancelRequest`).
   Первая ошибка воркера отменяет остальных. Метод возвращает ошибку, оборачивающую причину (`errors.Is(err, context.DeadlineExceeded)` работает),
   а отменённый отчёт в кеш не пишется.
4. Пока идёт расчёт, фоновая горутина на `time.Ticker` раз в 400 мс пишет в лог `report: calculating 2025-09-01..2025-09-30`.
   В конце, при любом исходе, тикер останавливается и пишется `report: heartbeat stopped`; при отмене рядом пишется `report: calculation aborted: context deadline exceeded`.
   Метод дожидается завершения этой горутины до возврата, поэтому ни одна горутина не переживает вызов.

Суммы категорий считаются отдельными запросами, а не одним снимком: расход, добавленный во время расчёта, может попасть в одну категорию и не попасть в другую.
Для отчёта с кешем на 30 секунд это допустимо.

После расчёта категории с расходами и категории с бюджетом сводятся в один список (бюджет без расходов не требует запроса к БД).

В демо `ledger/cmd/ledger` при `cache miss` отчёт считается этим же кодом, поэтому в stderr после `cache miss ...` появляется строка `report: heartbeat stopped`.

### CSV (ledger)

HTTP-эндпоинтов для CSV пока нет: экспорт и импорт есть на уровне сервиса ledger (`ExportTransactionsCSV`, `ImportTransactionsCSV`).

- Формат: разделитель запятая, UTF-8, стандартное экранирование `encoding/csv`. Экспорт - заголовок `id,date,category,amount,description`, строки в порядке
  `ListTransactions` (в PostgreSQL новые сверху), `date` - `YYYY-MM-DD`, `amount` с точкой и без лишних нулей (`450`, `12.5`).
- Импорт: BOM в начале игнорируется; первая непустая строка - заголовок, колонки ищутся по имени без учёта регистра и пробелов; обязательны `date`, `category`,
  `amount`, необязательны `description` и `id` (`id` игнорируется), лишние колонки игнорируются; пустые строки пропускаются. Не больше 1000 строк данных.
- Ошибки файла (пустой файл, нет заголовка или обязательной колонки, повтор колонки, сломанные кавычки, больше 1000 строк) - `*ValidationError` с `Field == "file"`
  (`csv file is empty`, `missing required column "amount"`, `too many rows: at most 1000 per file`, ...), хранилище не трогается.
- Ошибки строк попадают в сводку `ImportSummary`, где `ImportError.Index` - номер строки файла (заголовок - строка 1, первая строка данных - 2):
  `date must be in YYYY-MM-DD format`, `amount must be a number`, затем обычная валидация (`amount must be positive`, `category must not be empty`, ...) и отказы
  по бюджету (`budget exceeded`). Все ошибки в одной сводке, по возрастанию строки.

```csv
date,category,amount,description
2025-09-10,еда,450,ланч
10.09.2025,еда,1,
2025-09-11,еда,100,ужин
```

При бюджете 500 на «еда» строка 2 принимается, строка 3 даёт `date must be in YYYY-MM-DD format`, строка 4 - `budget exceeded`:
сводка `Accepted: 1, Rejected: 2, Errors: [{Index: 3, ...}, {Index: 4, ...}]`.

Устройство импорта и пул воркеров описаны в [ledger/README.md](ledger/README.md#csv).

### Таймауты запросов

Middleware `Timeout` оборачивает все маршруты, включая `/ping`: кладёт в контекст запроса `context.WithTimeout(r.Context(), timeout)` (через `r.WithContext`)
и освобождает таймер после ответа. Дедлайн по умолчанию - 2 секунды. Значение меняется переменной окружения `REQUEST_TIMEOUT` (длительность Go):

```sh
cd gateway
REQUEST_TIMEOUT=50ms go run .
```

Пустая переменная означает 2 секунды. Неверное значение (`abc`, `10` без единицы) или `<= 0` - gateway не стартует и пишет причину в лог, ещё до подключения к БД
(выбрано «упасть», чтобы опечатка не давала незаметный другой таймаут). После старта в логе `request timeout: 2s`.

Когда время вышло или клиент отключился, любой endpoint отвечает `504 Gateway Timeout` и `{"error":"request timeout"}`: сервис возвращает `context.DeadlineExceeded`
или `context.Canceled`, а общий хелпер `writeServiceError` превращает их в 504. Ошибки предметной области (409, 400) приоритетнее. Middleware сам ответ не пишет и
handler, который не смотрит в `ctx`, не прервёт: все handler'ы передают контекст в сервис, а сервис и БД его уважают.

```sh
REQUEST_TIMEOUT=1ms go run .
curl -i "http://localhost:8080/api/reports/summary?from=2025-08-01&to=2025-08-31"
# HTTP/1.1 504 Gateway Timeout
# {"error":"request timeout"}
```

В логе при этом: `report: heartbeat stopped`, `report: calculation aborted: context deadline exceeded`, `GET /api/reports/summary 504 ...`.

## Тесты

Тесты написаны на `testing` и `github.com/stretchr/testify`. Юнит-тесты сервиса и тесты HTTP работают на репозиториях в памяти
(`ledger.NewInMemory()`) и не требуют PostgreSQL и Redis; глобального состояния нет, поэтому каждому тесту хватает своего экземпляра сервиса.
В gateway есть и fake-реализация `ledger.Service`: на ней проверяются ошибки сервиса, передача контекста запроса, middleware таймаута и ответ 504.
Тесты отчёта и middleware проверяют отсутствие утечек горутин, а гонки ловит `go test -race` (нужен cgo; на Windows без gcc его удобнее запускать в docker-образе `golang`).

```sh
cd ledger
go test ./... -cover -coverprofile=cover.out
go tool cover -html=cover.out -o cover.html

cd ../gateway
go test ./... -cover -coverprofile=cover.out
go tool cover -html=cover.out -o cover.html
```

`cover.out` и `cover.html` лежат в `.gitignore`.

Интеграционные тесты `ledger/internal/repository/pg` и `ledger/internal/app` пропускаются, пока не задана `LEDGER_TEST_DATABASE_URL`. Перед каждым тестом они очищают
таблицы, поэтому им нужна отдельная база с применёнными миграциями. Пакеты с БД-тестами берут блокировку (`pg_advisory_lock`) на весь свой прогон
(`internal/testdb`), поэтому `go test ./...` не гоняет их параллельно друг с другом:

```sh
docker compose exec db createdb -U postgres cashapp_test
goose -dir ./ledger/migrations postgres "postgres://postgres:postgres@localhost:5432/cashapp_test?sslmode=disable" up
cd ledger
LEDGER_TEST_DATABASE_URL="postgres://postgres:postgres@localhost:5432/cashapp_test?sslmode=disable" go test ./internal/repository/pg ./internal/app -cover
```

Для `app` Redis поднимается внутри теста (`miniredis`), отдельный сервер не нужен. Тест `TestConcurrentAddRespectsLimit` запускает 10 параллельных
транзакций на лимит 100 и проверяет, что принято ровно три и сумма не превысила 90. Импорт проверяют `TestImportRespectsLimitOverPg` (20 по 10 на лимит 100
с 8 воркерами: принято 10, отказано 10, в таблице ровно 100), юнит-тесты `service/import_test.go` (в том числе отмена посреди импорта на заглушке,
которая блокируется до `ctx.Done()`, и проверка отсутствия утечки горутин) и `gateway/internal/api/bulk_test.go`. Все они входят в обычный `go test ./...`;
под `-race` их удобно гонять в docker: `docker run --rm -v "$PWD:/src" -w /src/ledger -e CGO_ENABLED=1 golang:1.27 go test -race ./...`.

Покрытие тестами (с `LEDGER_TEST_DATABASE_URL`):

| Модуль / пакет                         | Покрытие |
|----------------------------------------|----------|
| `ledger`, итог по модулю               | 66.1%    |
| `ledger` (публичный пакет)             | 100.0%   |
| `ledger/internal/domain`               | 97.1%    |
| `ledger/internal/service`              | 98.5%    |
| `ledger/internal/repository/memory`    | 98.9%    |
| `ledger/internal/repository/pg`        | 90.7% с `LEDGER_TEST_DATABASE_URL`, без нее тесты пропускаются |
| `ledger/internal/app`                  | 100.0% с `LEDGER_TEST_DATABASE_URL`, без нее 24.0% |
| `ledger/internal/cache`                | 97.2%    |
| `ledger/internal/db`                   | 97.0%    |
| `ledger/cmd/ledger`                    | 61.4%    |
| `gateway`, итог по модулю              | 86.6%    |
| `gateway/internal/api`                 | 99.5%    |

Итог по модулю ниже, чем по пакетам, потому что в него входят `main`-пакеты (`ledger/cmd/ledger`, `gateway/main.go`), у которых тестами покрыты
только вспомогательные функции, и `internal/testdb` с общим тестовым кодом.

## Домашние задания

| ДЗ | Что сделано |
|----|-------------|
| 2-3 | транзакции и бюджеты в памяти, проверка лимита, загрузка бюджетов из JSON |
| 4  | интерфейс `Validatable`, `Validate()` у `Transaction` и `Budget`, `CheckValid`, валидация перед сохранением |
| 5  | HTTP-слой gateway: DTO, маршруты `/api`, коды 400/409/500, middleware логирования и `Content-Type` |
| 6  | unit-тесты домена и тесты HTTP через `httptest`, `ledger.Reset()`, покрытие |
| 7  | PostgreSQL и миграции goose, кеш Redis для отчёта и списка бюджетов, эндпоинт `/api/reports/summary` |
| 8  | чистая архитектура: domain, repository, service, app; интерфейсы репозиториев и `ledger.Service`, фабрика `ledger.New`, gateway работает через интерфейс сервиса |
| 9  | конкурентный отчёт по категориям (горутины, `sync.WaitGroup`, `ctx`), heartbeat на `time.Ticker`, middleware таймаута (504), `REQUEST_TIMEOUT` |
| 10 | worker-pool пакетного импорта: каналы jobs/results, `sync.WaitGroup`, отдельный коллектор, счётчики на `atomic`, отмена по `ctx`, `POST /api/transactions/bulk` с частичной сводкой и 504 |
| 11 | Docker: multi-stage Dockerfile для gateway и ledger, docker-compose со стендом db + redis + gateway, healthcheck, `depends_on` с `service_healthy`, `.dockerignore`, скрипт проверки стенда |
| итог | ledger: отчёт с бюджетом и процентом от него, экспорт и импорт CSV на уровне сервиса, сброс кеша отчётов после записей (SCAN + DEL), встроенные миграции и `ledger.Migrate` |
