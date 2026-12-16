# Gateway

HTTP-шлюз (chi): транзакции, бюджеты, отчёт с процентом от бюджета, пакетный импорт, импорт и экспорт CSV. Все эти запросы gateway проксирует
в сервис ledger по gRPC (`ledger.v1.LedgerService`) через клиент `ledgerclient`, который реализует интерфейс `ledger.Service`; с PostgreSQL и Redis
gateway сам не работает (их использует ledger).
Регистрация и вход идут в сервис Auth по gRPC (`auth.v1.AuthService`), а JWT на защищённых маршрутах gateway проверяет сам, локально, общим секретом `JWT_SECRET`.
Документация API - Swagger UI на `/swagger/` (спецификация [api/openapi.yaml](api/openapi.yaml)).

## Запуск

Gateway нужны два gRPC-сервиса: ledger ([ledger/README.md](../ledger/README.md)) и auth ([auth/README.md](../auth/README.md)). Проще всего поднять весь стенд
через compose из корня репозитория ([быстрый старт](../README.md#быстрый-старт-docker-compose)). Локально, когда ledger и auth уже запущены:

```sh
cd gateway
JWT_SECRET="<тот же, что у auth, от 32 байт>" go run .
# gateway config: http_addr=:8080 ledger_addr=localhost:50051 auth_addr=localhost:50052 request_timeout=2s jwt_secret=<64 bytes>
# ledger gRPC: localhost:50051, auth gRPC: localhost:50052
# gateway listening on :8080
```

| Переменная        | По умолчанию      | Описание |
|-------------------|-------------------|----------|
| `JWT_SECRET`      | —                 | **обязателен**, не короче 32 байт, тот же, что у auth: gateway выдаёт токены через auth, а проверяет их сам этим секретом. Заглушка из `.env.example` (`change-me-to-a-random-string-of-32-plus-bytes`) принимается, но в лог пишется `WARNING: JWT_SECRET is the placeholder` |
| `LEDGER_ADDR`     | `localhost:50051` | адрес gRPC ledger |
| `AUTH_ADDR`       | `localhost:50052` | адрес gRPC auth |
| `HTTP_ADDR`       | `:8080`           | адрес HTTP-сервера |
| `REQUEST_TIMEOUT` | `2s`              | таймаут запроса (см. ниже) |

Без `JWT_SECRET`, с коротким секретом или неверным `REQUEST_TIMEOUT` gateway не стартует и пишет причину в лог; сам секрет в лог не попадает (только длина).
Соединения gRPC ленивые, поэтому gateway стартует и без ledger и auth: пока сервис не запущен, запросы к нему получают 503
(`{"error":"ledger service unavailable"}`, `{"error":"auth service unavailable"}`), а после его запуска работают без перезапуска gateway.
Соединение пробуется не дольше секунды (`MinConnectTimeout`, быстрый backoff, keepalive), поэтому 503 приходит за доли секунды, а не 504 по таймауту.
Размер ответа ledger ограничен 64 MiB (`MaxCallRecvMsgSize`): больший ответ (`RESOURCE_EXHAUSTED`) даёт 500 `{"error":"ledger message too large"}`.
Публичный `GET /ready` проверяет ledger и auth по `grpc.health.v1` (до 1 секунды на каждый): 200 `{"status":"ready"}` или 503 `{"error":"ledger not ready"}` / `{"error":"auth not ready"}`;
`GET /ping` - только liveness и отвечает 200, пока жив процесс.
SIGINT или SIGTERM: сервер дожидается текущих запросов (`Shutdown`), закрывает gRPC-соединения и пишет `gateway stopped`.
Образ: `docker build -f gateway/Dockerfile -t cashapp-gateway .` из корня репозитория.

## Как gateway получает сервис

```go
ledgerConn, err := grpc.NewClient(cfg.LedgerAddr, dialOptions()...)   // без TLS, лимит ответа 64 MiB, быстрый backoff, keepalive (grpcconn.go)
authConn, err := grpc.NewClient(cfg.AuthAddr, dialOptions()...)
svc := ledgerclient.New(ledgerConn)          // ledger.Service поверх gRPC
srv := &http.Server{Addr: cfg.HTTPAddr, Handler: api.NewRouter(svc,
	api.WithTimeout(cfg.RequestTimeout),
	api.WithAuth(authv1.NewAuthServiceClient(authConn), []byte(cfg.JWTSecret)),
	api.WithReadiness(
		api.ReadinessCheck{Name: "ledger", Check: healthCheck(ledgerConn)},
		api.ReadinessCheck{Name: "auth", Check: healthCheck(authConn)},
	),
)}
```

`ledgerclient` возвращает те же доменные ошибки, что сервис в процессе (`ledger.ErrBudgetExceeded`, `*ledger.ValidationError`, `context.DeadlineExceeded`),
поэтому handlers не знают, что ledger живёт в другом процессе: в тестах роутер собирают на `ledgertest.NewInMemory()`, в `main.go` - на gRPC-клиенте.
Что это одно и то же поведение, проверяет контрактный тест `ledger/ledgerclient/contract_test.go`.

`api.NewRouter(svc, opts...)` создаёт `Handler` с полем `svc ledger.Service`, а обработчики - его методы. Опции:

| Опция | Что делает |
|-------|------------|
| `api.WithTimeout(d)` | таймаут запроса (по умолчанию `api.DefaultRequestTimeout` = 2s), `d <= 0` игнорируется |
| `api.WithAuth(client authv1.AuthServiceClient, jwtSecret []byte)` | включает `/api/auth/register`, `/api/auth/login` (вызовы gRPC через `client`) и проверку JWT секретом `jwtSecret` на остальных `/api/*` |
| `api.WithReadiness(checks ...ReadinessCheck)` | проверки зависимостей для `GET /ready`; без них `/ready` отвечает 200, как `/ping` |

Без `WithAuth` маршрутов `/api/auth` нет и токен не проверяется - так собирают роутер юнит-тесты (`NewRouter(svc)`); gateway `main.go` передаёт `WithAuth` всегда.
`WithAuth(nil, ...)` - ошибка конфигурации: `NewRouter` паникует, защита молча не выключается. Пустой секрет тоже не выключает проверку - любой токен получит 401.

В gateway нет импортов `database/sql`, pgx, Redis, `ledger/internal/...` и `auth/internal/...` (internal-пакеты Go запрещает для другого модуля); из модуля ledger
разрешены только корневой пакет `ledger` (интерфейс и типы), `ledger/api/ledgerv1`, `ledger/ledgerclient` и (в тестах) `ledger/ledgertest`, из модуля auth - только `auth/api/authv1`
(gRPC-контракт) и `auth/token` (проверка JWT). Фабрики с БД (`ledger/ledgerapp`) живут отдельно, поэтому в транзитивных зависимостях gateway нет `database/sql`, pgx, go-redis и goose.
Это проверяет `gateway/arch_test.go` по `go list -deps -test`, то есть и для зависимостей зависимостей, и для тестов. Типы `ledger.Transaction`, `ledger.Budget`,
`ledger.ValidationError` и `ledger.ErrBudgetExceeded` - алиасы публичного пакета `ledger`. Прежние маршруты сохранили контракт (коды, формат `{"error":"..."}`, DTO);
в итоговом проекте добавились аутентификация, CSV, Swagger и поля `budget`/`percent_of_budget` в отчёте.

### Контекст и отмена

В каждый вызов сервиса уходит контекст запроса `r.Context()` с дедлайном от middleware `Timeout`; `ledgerclient` передаёт этот дедлайн в gRPC-вызов,
и ledger отменяет работу с БД. Если клиент отключился или время вышло, запрос завершается ответом 504. Раньше записи и списки шли с `context.Background()` и таймаутом 5 секунд, а в HW8 таймаут 5 секунд стоял в каждом handler;
теперь единственный источник дедлайна - middleware. Ошибки сервиса превращает в HTTP-ответ один хелпер `writeServiceError` (`respond.go`):
`ErrBudgetExceeded` - 409, `*ValidationError` - 400, `context.DeadlineExceeded`/`context.Canceled` (и просроченный контекст запроса) - 504,
ledger недоступен (`ledgerclient.ErrUnavailable` или код gRPC `UNAVAILABLE`) - 503 `{"error":"ledger service unavailable"}`, остальное - 500.

| Код gRPC от ledger | Ошибка после `ledgerclient` | HTTP |
|--------------------|-----------------------------|------|
| `INVALID_ARGUMENT` | `*ledger.ValidationError` (поле из `google.rpc.BadRequest`) | 400, текст ошибки |
| `FAILED_PRECONDITION` | `ledger.ErrBudgetExceeded` | 409 `budget exceeded` |
| `DEADLINE_EXCEEDED`, `CANCELED` | `context.DeadlineExceeded`, `context.Canceled` | 504 `request timeout` |
| `UNAVAILABLE` | `ledgerclient.ErrUnavailable` | 503 `ledger service unavailable` |
| прочее (`INTERNAL`, ...) | ошибка с текстом `ledger: ...` | 500 `internal server error`, подробности в логе |

## Таймауты запросов

Middleware `Timeout(d)` оборачивает все маршруты, включая `/ping`, и ставит в контекст запроса дедлайн. По умолчанию `d` = 2 секунды (`api.DefaultRequestTimeout`).
Меняется переменной окружения `REQUEST_TIMEOUT` (длительность Go: `50ms`, `2s`, `1m`): `REQUEST_TIMEOUT=50ms go run .`. Пустое значение - 2 секунды;
неверное или `<= 0` - gateway не стартует и пишет причину в лог. При превышении таймаута или отключении клиента любой endpoint отвечает
`504 Gateway Timeout` и `{"error":"request timeout"}`. Handler, который не смотрит в `ctx`, middleware не прервёт. Подробности и пример с `curl` -
в [корневом README](../README.md#как-устроен-ledger).

## Паника обработчика

Middleware `Recoverer` стоит внутри `Logging` и перед `Timeout`: паника обработчика пишется в лог со стеком, клиент получает
`500` и `{"error":"internal server error"}`, а строка лога показывает статус 500. Если ответ уже начат, 500 не дописывается.

## Эндпоинты

| Метод  | Путь                    | Токен | Описание                                         | Успех |
|--------|-------------------------|-------|--------------------------------------------------|-------|
| `GET`  | `/ping`                 | нет   | liveness: `{"message":"pong"}`                   | 200   |
| `GET`  | `/ready`                | нет   | readiness: ledger и auth отвечают на `grpc.health.v1` | 200, иначе 503 |
| `GET`  | `/swagger/`             | нет   | Swagger UI (`/swagger` - 301, `/` - 302 сюда)    | 200   |
| `GET`  | `/swagger/openapi.yaml` | нет   | спецификация OpenAPI 3.0, `application/yaml`    | 200   |
| `POST` | `/api/auth/register`    | нет   | регистрация `{"email","password"}` -> `{"id","email"}` | 201 |
| `POST` | `/api/auth/login`       | нет   | вход -> `{"access_token","token_type","expires_in"}` | 200 |
| `POST` | `/api/transactions`     | да    | Добавить транзакцию                              | 201   |
| `POST` | `/api/transactions/bulk` | да   | Пакетный импорт массива транзакций, `?workers=` | 200   |
| `POST` | `/api/transactions/import` | да | Импорт CSV, `?workers=`                          | 200   |
| `GET`  | `/api/transactions/export.csv` | да | Экспорт транзакций пользователя в CSV     | 200   |
| `GET`  | `/api/transactions`     | да    | Список транзакций (новые сверху)                 | 200   |
| `POST` | `/api/budgets`          | да    | Создать или обновить бюджет                      | 201   |
| `GET`  | `/api/budgets`          | да    | Список бюджетов                                  | 200   |
| `GET`  | `/api/reports/summary`  | да    | Отчёт за интервал: `?from=YYYY-MM-DD&to=YYYY-MM-DD` | 200 |

«Токен: да» - нужен заголовок `Authorization: Bearer <jwt>` (если роутер собран с `WithAuth`, то есть всегда в gateway). Все ответы - JSON
`application/json; charset=utf-8`, ошибки - `{"error":"текст"}`; исключения - тело CSV-экспорта и страницы Swagger.

## Аутентификация

1. `POST /api/auth/register` с `{"email":"user@example.com","password":"secret123"}` - 201 `{"id":1,"email":"user@example.com"}`.
2. `POST /api/auth/login` с теми же полями - 200 `{"access_token":"<jwt>","token_type":"Bearer","expires_in":86400}`.
3. Защищённые запросы - с заголовком `Authorization: Bearer <access_token>`.

Тело обоих методов разбирается строго, как у остальных JSON-методов (неизвестные поля, пустое тело, лишние данные, больше 1 MiB - 400).
Email и пароль проверяет сервис Auth (email корректный, пароль не короче 8 символов), gateway передаёт их как есть и переводит коды gRPC в HTTP:

| Код gRPC | HTTP | Тело |
|----------|------|------|
| `INVALID_ARGUMENT` | 400 | текст ошибки валидации из сервиса (`email is invalid`, `password must be at least 8 characters`, ...) |
| `ALREADY_EXISTS` | 409 | `{"error":"user already exists"}` |
| `UNAUTHENTICATED` | 401 | `{"error":"invalid email or password"}` |
| `DEADLINE_EXCEEDED`, `CANCELED` или истёкший контекст запроса | 504 | `{"error":"request timeout"}` |
| `UNAVAILABLE` (сервис Auth не запущен или недоступен) | 503 | `{"error":"auth service unavailable"}` |
| прочее | 500 | `{"error":"internal server error"}`, подробности только в логе |

**Проверка токена.** Middleware `api.RequireJWT(secret)` стоит на всех `/api/*`, кроме `/api/auth/*`. Схема `Bearer` - без учёта регистра, токен проверяется
локально функцией `token.Verify(secret, raw, time.Now())` из `auth/token` (HS256, `iss` = `cashapp-auth`, срок `exp`), сервис Auth на каждый запрос не вызывается.
Секрет - тот же `JWT_SECRET`, что у сервиса Auth. Нет заголовка, другая схема, мусор, чужая подпись, просроченный токен - 401
`{"error":"missing or invalid token"}` и заголовок `WWW-Authenticate: Bearer`; причина наружу не отдаётся, сервис ledger не вызывается.
Проверенный пользователь лежит в контексте запроса, и его id обработчики данных передают в ledger (каждый видит и меняет только свои бюджеты и транзакции, кеш и лимиты у каждого свои; без пользователя в контексте - 401): `api.UserFromContext(ctx) (api.User{ID, Email}, bool)`, и попадает в строку лога:
`GET /api/budgets 200 1.2ms user=42`. Публичны всегда `/ping` и `/swagger/*`, с `WithAuth` - ещё `/api/auth/register` и `/api/auth/login`.

## Отчёт

```json
{"from":"2025-09-01","to":"2025-09-30","total":460,"categories":[
  {"category":"еда","total":450,"budget":500,"percent_of_budget":90},
  {"category":"кино","total":0,"budget":100,"percent_of_budget":0},
  {"category":"такси","total":10}]}
```

Категории - объединение категорий с расходами за период и категорий с бюджетом, по имени. `budget` и `percent_of_budget` есть только у категорий с бюджетом
(в DTO это `*float64`, поэтому 0 не пропадает); у бюджета без расходов `total` и процент равны 0. Лимит бюджета - на календарный месяц (UTC), поэтому `budget` в отчёте -
лимит, умноженный на число календарных месяцев, которые задевает интервал: отчёт за один месяц показывает ровно лимит, за квартал - лимит x 3.
Процент = `total / budget * 100`, 2 знака, перерасход - больше 100. Превышение лимита при добавлении проверяется по месяцу даты транзакции: трата в октябре не блокирует ноябрь.
Нет параметра, неверный формат даты или `from` позже `to` — 400; время вышло или запрос отменён — 504; ошибки хранилища — 500.
Если отчёта нет в кеше, ledger считает его конкурентно (горутина на категорию, heartbeat в логе), см. [ledger/README.md](../ledger/README.md#отчёт).

### Пакетный импорт

`POST /api/transactions/bulk`: тело - JSON-массив объектов того же вида, что у `POST /api/transactions`; разбор строгий (неизвестные поля, мусор после массива,
пустое тело и больше 1 MiB - 400). Не массив, `null` и больше 1000 элементов - 400. `?workers=N`: по умолчанию 4, от 1 до 32, иначе 400
`{"error":"workers must be an integer between 1 and 32"}`.

Ответ 200 (в том числе при частичных отказах): `{"accepted":N,"rejected":M,"errors":[{"index":i,"error":"..."}]}`. `index` - позиция в исходном массиве;
элементы с неверной датой отклоняются в gateway и в ledger не уходят, но индексы остаются исходными. `errors` - всегда массив. Тексты ошибок те же, что у одиночного endpoint;
неожиданная ошибка хранилища по элементу выдаётся как `internal error` (подробности в логе). Ошибки самого вызова идут через общий `writeServiceError` (400, 500).
При таймауте или отключении клиента ответ 504 `{"error":"request timeout","accepted":N,"rejected":M,"errors":[...]}` содержит частичную сводку; для больших пакетов поднимите `REQUEST_TIMEOUT`.
Через gRPC частичная сводка доходит благодаря мягкому дедлайну `soft_timeout_ms`, который `ledgerclient` передаёт ledger
(90% оставшегося времени): ledger прерывает импорт чуть раньше дедлайна вызова и успевает вернуть сводку. Подробнее - в [ledger/README.md](../ledger/README.md#grpc).

### Импорт и экспорт CSV

`GET /api/transactions/export.csv` - 200, `Content-Type: text/csv; charset=utf-8`, `Content-Disposition: attachment; filename="transactions.csv"`, тело - как его отдал
`ledger.Service.ExportTransactionsCSV`: заголовок `id,date,category,amount,description`, строки в порядке `GET /api/transactions`. Ошибки - JSON, как везде (500, 504).

`POST /api/transactions/import?workers=N` - тело CSV-файл до 1 MiB и до 1000 строк данных; Content-Type не проверяется (`text/csv`, `application/octet-stream` или без него).
Формат: первая строка - заголовок, колонки по имени без учёта регистра и пробелов, обязательные дата, категория и сумма (`date`, `category`, `amount` или русские
`дата операции`, `категория`, `сумма операции`), необязательные `description` (`назначение платежа`) и `id` (игнорируется), BOM и пустые строки допускаются.
Принимаются и выписки банков: UTF-8 или Windows-1251, разделитель `,`, `;` или табуляция, даты `YYYY-MM-DD`, `DD.MM.YYYY`, `DD.MM.YYYY HH:MM[:SS]`, суммы с пробелами-разделителями тысяч,
десятичной запятой и валютой в конце. Если в файле есть отрицательные суммы, это выписка: отрицательные строки - расходы, положительные (доход) отклоняются с `income row skipped`.
Полный список правил - в [корневом README](../README.md#форматы-csv-импорта), пример - `sheets/examples/bank-statement.csv`. `workers` - как у bulk (по умолчанию 4, от 1 до 32).

Ответ 200 и при частичных отказах: `{"accepted":1,"rejected":1,"errors":[{"line":3,"error":"amount must be positive"}]}`. `line` - номер строки файла (заголовок - 1,
первая строка данных - 2), `errors` - всегда массив, отсортирован по `line`. Тексты те же, что у одиночного endpoint (`date must be in YYYY-MM-DD or DD.MM.YYYY format`, `amount must be a number`, `income row skipped`,
`budget exceeded`, ...), неожиданная ошибка хранилища по строке - `internal error`. 400: пустое тело (`request body must not be empty`), больше 1 MiB (`request body too large`),
неверный `workers`, ошибка файла от ledger (`csv file is empty`, `missing required column "amount"`, `too many rows: at most 1000 per file`, ...) - хранилище не трогается.
504 при таймауте или отключении клиента - частичная сводка, как у bulk: `{"error":"request timeout","accepted":N,"rejected":M,"errors":[{"line":...}]}`.

## Swagger UI

`GET /swagger/` - страница Swagger UI. Статика `swagger-ui-dist` (CSS, бандл и стартовый пресет) встроена в бинарь (`api/swaggerui`, `go:embed`) и отдаётся с `/swagger/<файл>`:
страница работает без доступа в интернет, внешние CDN не нужны. `GET /swagger` перенаправляет на `/swagger/` (301), корень сайта `GET /` - тоже (302).
Спецификация встроена в бинарь (`gateway/api/embed.go`, `//go:embed openapi.yaml`, переменная `api.OpenAPISpec`) и отдаётся на `GET /swagger/openapi.yaml`
(`application/yaml; charset=utf-8`). Оба маршрута публичные. Чтобы вызывать защищённые методы из UI: выполнить `POST /api/auth/login`, нажать **Authorize**
и вставить `access_token` (без слова `Bearer`). Тест `internal/api/openapi_test.go` сверяет спецификацию с роутером: набор путей и методов, публичность и 401,
тексты ошибок в примерах.

## Примеры cURL

```sh
curl -X POST http://localhost:8080/api/auth/register -H "Content-Type: application/json" -d '{"email":"user@example.com","password":"secret123"}'
# 201 {"id":1,"email":"user@example.com"}

# токен в переменную (jq; без jq: ... | sed -E 's/.*"access_token":"([^"]+)".*/\1/')
TOKEN=$(curl -s -X POST http://localhost:8080/api/auth/login -H "Content-Type: application/json" \
  -d '{"email":"user@example.com","password":"secret123"}' | jq -r .access_token)

curl http://localhost:8080/api/budgets -H "Authorization: Bearer $TOKEN"
# 200 []
curl -i http://localhost:8080/api/budgets
# 401, WWW-Authenticate: Bearer, {"error":"missing or invalid token"}

curl -X POST http://localhost:8080/api/budgets -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" -d '{"category":"еда","limit":500}'
curl -X POST http://localhost:8080/api/transactions -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"amount":450,"category":"еда","description":"ланч","date":"2026-10-10"}'

curl "http://localhost:8080/api/reports/summary?from=2026-10-01&to=2026-10-31" -H "Authorization: Bearer $TOKEN"
# 200 {"from":"2026-10-01","to":"2026-10-31","total":450,"categories":[{"category":"еда","total":450,"budget":500,"percent_of_budget":90}]}

curl -X POST "http://localhost:8080/api/transactions/bulk?workers=8" -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '[{"amount":10,"category":"food","date":"2026-10-01"},{"amount":-1,"category":"food","date":"2026-10-01"}]'
# 200 {"accepted":1,"rejected":1,"errors":[{"index":1,"error":"amount must be positive"}]}

# CSV: импорт файла (--data-binary сохраняет переводы строк) и экспорт в файл
printf 'date,category,amount,description\n2026-10-02,еда,20,продукты\n2026-10-03,еда,0,ошибка\n' > september.csv
curl -X POST "http://localhost:8080/api/transactions/import?workers=4" -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: text/csv" --data-binary @september.csv
# 200 {"accepted":1,"rejected":1,"errors":[{"line":3,"error":"amount must be positive"}]}
curl -o transactions.csv http://localhost:8080/api/transactions/export.csv -H "Authorization: Bearer $TOKEN"

# Swagger UI: открыть в браузере http://localhost:8080/swagger/
curl http://localhost:8080/swagger/openapi.yaml
```

Второй запрос отчёта подряд берётся из Redis: ledger считает miss, затем hit (счётчики `ledger_cache_reads_total` в `curl 127.0.0.1:9090/metrics`; при `LEDGER_LOG_LEVEL=debug` в логе ledger видно `cache miss key=report:summary:...`, затем `cache hit key=report:summary:...`). Отчёт кешируется на 30 секунд; после добавления транзакций (одиночных и пакетом), импорта и `SetBudget` ledger поднимает ревизию пользователя, которая входит в ключ (`report:summary:<user>:r<ревизия>:...`), поэтому следующий запрос берёт другой ключ и снова считается. Список бюджетов ledger кеширует только при `LEDGER_CACHE_BUDGETS=on` (по умолчанию выключено, см. корневой README, раздел Redis, «Измерение»). Gateway про кеш ничего не знает.

## Тесты

```sh
cd gateway
go test -race ./...
go test ./... -coverprofile=cover.out && go tool cover -func=cover.out | tail -1
```

Тесты gateway не требуют PostgreSQL, Redis и запущенных ledger и auth. Большинство строит роутер на `ledgertest.NewInMemory()` (сервис на репозиториях в памяти), поэтому каждому тесту хватает
своего экземпляра и глобального сброса нет. Отдельный fake-сервис (`fake_test.go`) проверяет, что ошибки сервиса превращаются в 500, 409, 400 и 504 и что
в сервис уходит контекст запроса с дедлайном не больше 2 секунд для всех пяти эндпоинтов. `middleware_test.go` проверяет `Timeout`: дедлайн в контексте,
504 на каждом endpoint при медленном сервисе, отмену клиентом и отсутствие утечки горутин.

`bulk_test.go` проверяет разбор `workers` и массива, сводку на реальном сервисе в памяти (включая исходные индексы при ошибках конверсии), все варианты 400,
скрытие внутренних ошибок по элементам и 504 с частичной сводкой на fake-сервисе и при настоящем таймауте роутера.

`csv_test.go` - экспорт (тип, `Content-Disposition`, тело, ошибки в JSON) и импорт: успех и частичные отказы с `line` на сервисе в памяти, отказ по бюджету,
все 400 (пустое и слишком большое тело, `workers`, ошибки файла), любой Content-Type, 504 с частичной сводкой (fake-сервис, отменённый контекст, настоящий таймаут роутера).
`auth_test.go` - регистрация и вход на fake-клиенте `authv1.AuthServiceClient` (`auth_fake_test.go`): ответы, все коды gRPC -> HTTP, строгий разбор тела, таймаут.
`jwt_test.go` - `RequireJWT` таблицей (нет заголовка, другая схема, мусор, чужой секрет, просроченный, валидный в любом регистре схемы), 401 на каждом защищённом маршруте
(полнота списка сверяется с роутером через `chi.Walk`), публичные `/ping`, `/swagger`, `/api/auth/*`, пользователь в контексте и `user=` в логе. Токены выпускаются
`token.NewIssuer` с секретом из 32+ байт. `swagger_test.go` и `openapi_test.go` - маршруты Swagger и соответствие спецификации роутеру (в том числе ответ 503 у защищённых методов).
`fake_test.go` проверяет 503 `ledger service unavailable` на всех эндпоинтах, включая bulk и CSV. `main_test.go` (корень модуля) - конфигурация из env таблицей
(значения по умолчанию, обязательный и короткий `JWT_SECRET`, `REQUEST_TIMEOUT`, секрет не попадает в строку конфигурации) и сборка обработчика `newHandler`
с настоящим gRPC-клиентом: fake-сервер ledger на случайном порту, `/ping`, 401 без токена, бюджеты через gRPC, 503 при остановленном ledger и auth.
