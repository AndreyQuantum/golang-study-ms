# Auth

gRPC-сервис аутентификации `auth.v1.AuthService`: регистрация пользователя по email и паролю, вход с выдачей JWT
и проверка токена. Пользователи хранятся в PostgreSQL (таблица `users` в той же базе `cashapp`, что и у ledger),
пароли - bcrypt-хешами. Токен - HS256 JWT, подписанный общим секретом `JWT_SECRET`; Gateway проверяет его локально
публичным пакетом `auth/token`, не обращаясь к сервису на каждый запрос.

Отдельный Go-модуль `github.com/AndreyQuantum/golang-study-ms/auth` (каталог `auth/`), устроен по тем же слоям, что и ledger.

## API

Контракт - [proto/auth/v1/auth.proto](../proto/auth/v1/auth.proto) в корне репозитория (package `auth.v1`), сгенерированный код лежит в пакете `api/authv1`.

| Метод           | Запрос                | Ответ                                                  | Ошибки |
|-----------------|-----------------------|--------------------------------------------------------|--------|
| `Register`      | `email`, `password`   | `user_id`, `email` (нормализованный)                   | `INVALID_ARGUMENT` - текст ошибки валидации; `ALREADY_EXISTS` - `user already exists` |
| `Login`         | `email`, `password`   | `access_token`, `token_type` (`Bearer`), `expires_in` (секунды) | `UNAUTHENTICATED` - `invalid email or password` |
| `ValidateToken` | `token`               | `user_id`, `email`                                     | `UNAUTHENTICATED` - `invalid token` |

Общие для всех методов: `CANCELED` / `DEADLINE_EXCEEDED`, если клиент отменил вызов или истёк дедлайн; `INTERNAL` с текстом
`internal error` для прочих сбоев (подробности только в логе сервиса).

Валидация при регистрации (`*domain.ValidationError`, поля `email` и `password`):

| Правило                                                     | Сообщение |
|-------------------------------------------------------------|-----------|
| email не пустой после `TrimSpace`                           | `email must not be empty` |
| голый адрес `local@domain` (`net/mail`, без display name и `<>`), не длиннее 254 символов | `email is invalid` |
| пароль не короче 8 символов                                 | `password must be at least 8 characters` |
| пароль не длиннее 72 байт (bcrypt учитывает только первые 72) | `password must be at most 72 bytes` |

Email нормализуется (`TrimSpace` + нижний регистр) при записи и поиске, поэтому `A@B.c` и ` a@b.c ` - один пользователь;
уникальность держит `UNIQUE(email)`, параллельные регистрации одного адреса не проходят обе. `Login` отвечает одной и той же
ошибкой на неизвестный email, неверный пароль и некорректный ввод, а для неизвестного email сравнивает пароль с фиктивным
bcrypt-хешем, чтобы время ответа не выдавало, зарегистрирован ли адрес.

Также зарегистрированы health-сервис `grpc.health.v1.Health` (`SERVING` для `""` и `auth.v1.AuthService`, при остановке -
`NOT_SERVING`) и reflection (для grpcurl).

## JWT и пакет `token`

Claims: `sub` - id пользователя строкой, `email`, `iat`, `exp`, `iss` = `cashapp-auth`. Время жизни - `JWT_TTL`.

```go
import "github.com/AndreyQuantum/golang-study-ms/auth/token"

claims, err := token.Verify([]byte(os.Getenv("JWT_SECRET")), raw, time.Now())
// claims.UserID int64, claims.Email string, claims.IssuedAt, claims.ExpiresAt time.Time
// err оборачивает token.ErrInvalidToken; для просроченного токена ещё и token.ErrExpired
```

`Verify` принимает только HS256 (`none`, HS384/HS512 и прочие отклоняются), требует `exp` и `iss` = `cashapp-auth`,
`iat` не из будущего и положительный числовой `sub`. Выпуск: `token.NewIssuer(secret, ttl, token.WithNow(...))`,
`(*Issuer).Issue(userID, email)`.

## Переменные окружения

| Переменная       | По умолчанию | Описание                                                       |
|------------------|--------------|----------------------------------------------------------------|
| `AUTH_GRPC_ADDR` | `:50052`     | адрес gRPC-сервера                                             |
| `DATABASE_URL`   | —            | полный DSN PostgreSQL, приоритетнее `DB_*`                     |
| `DB_HOST`        | `localhost`  | хост PostgreSQL                                                |
| `DB_PORT`        | `5432`       | порт PostgreSQL                                                |
| `DB_USER`        | `postgres`   | пользователь                                                   |
| `DB_PASS`        | `postgres`   | пароль                                                         |
| `DB_NAME`        | `cashapp`    | база данных (`sslmode=disable`)                                |
| `JWT_SECRET`     | —            | **обязателен**, не короче 32 байт; тот же секрет у gateway     |
| `JWT_TTL`        | `24h`        | время жизни токена, длительность Go (`90m`, `12h`)             |

Без `JWT_SECRET` или с секретом короче 32 байт сервис не стартует и пишет причину. Заглушка из `.env.example` (`change-me-to-a-random-string-of-32-plus-bytes`)
принимается, чтобы `cp .env.example .env && docker compose up` работал сразу, но в лог пишется заметное предупреждение `WARNING: JWT_SECRET is the placeholder`;
`make env` подставляет случайный секрет. Пароль из DSN в логе маскируется, секрет не выводится. В compose `DATABASE_URL` собирается из `POSTGRES_USER`, `POSTGRES_PASSWORD`, `POSTGRES_DB` файла `.env`.
Сервер принимает keepalive-пинги клиентов не чаще раза в 5 секунд (так gateway быстро замечает остановленный auth: запросы получают 503).

## Миграции

Таблица `users` (`id BIGSERIAL`, `email TEXT UNIQUE`, `password_hash`, `created_at`) создаётся миграцией
`migrations/00001_create_users.sql`. Файлы встроены в бинарь (`migrations.FS`, `//go:embed *.sql`), флаг `-migrate`
применяет их при старте (goose, advisory-блокировка от одновременного запуска нескольких экземпляров).

Версии миграций auth хранятся в таблице **`auth_goose_db_version`** (у ledger - стандартная `goose_db_version`),
поэтому оба набора живут в одной базе `cashapp` и не мешают друг другу. Через CLI (из корня репозитория) таблицу надо указывать явно:

```sh
go install github.com/pressly/goose/v3/cmd/goose@latest
export DATABASE_URL="postgres://postgres:postgres@localhost:5432/cashapp?sslmode=disable"

goose -table auth_goose_db_version -dir ./auth/migrations postgres "$DATABASE_URL" up
goose -table auth_goose_db_version -dir ./auth/migrations postgres "$DATABASE_URL" status
```

## Запуск

```sh
docker compose up -d db
cd auth
export JWT_SECRET="$(openssl rand -hex 32)"   # тот же секрет нужен gateway
go run ./cmd/auth -migrate
```

В логе: `connected to PostgreSQL (...)`, применённые миграции, `auth gRPC listening on 0.0.0.0:50052`. SIGINT/SIGTERM:
health переходит в `NOT_SERVING`, `GracefulStop` ждёт текущие вызовы до 10 секунд, затем `Stop`; в конце `auth stopped`.

Docker-образ собирается из корня репозитория:

```sh
docker build -f auth/Dockerfile -t cashapp-auth .
docker run --rm -p 50052:50052 -e DATABASE_URL=... -e JWT_SECRET=... cashapp-auth -migrate
```

В образе, кроме `/app/auth`, лежит `/app/healthcheck` - проверка `grpc.health.v1` из модуля ledger (`ledger/cmd/healthcheck`, отдельная стадия сборки
берёт только её исходники и `ledger/go.mod`): `HEALTHCHECK` вызывает `/app/healthcheck -addr localhost:50052`. В стенде compose сервис `auth`
стартует с `-migrate`, ждёт `healthy` у `db`, получает `JWT_SECRET` из `.env` (без него compose не запускается), а gateway ждёт `healthy` у auth
(см. [быстрый старт](../README.md#быстрый-старт-docker-compose) в корневом README).

## Пример вызова (grpcurl)

Reflection включён, proto-файлы не нужны:

```sh
grpcurl -plaintext -d '{"email":"a@b.c","password":"secret123"}' localhost:50052 auth.v1.AuthService/Register
# {"userId": "1", "email": "a@b.c"}

grpcurl -plaintext -d '{"email":"a@b.c","password":"secret123"}' localhost:50052 auth.v1.AuthService/Login
# {"accessToken": "eyJ...", "tokenType": "Bearer", "expiresIn": "86400"}

grpcurl -plaintext -d '{"token":"eyJ..."}' localhost:50052 auth.v1.AuthService/ValidateToken
grpcurl -plaintext localhost:50052 grpc.health.v1.Health/Check
grpcurl -plaintext localhost:50052 list
```

## Генерация кода из proto

Сгенерированные `auth.pb.go` и `auth_grpc.pb.go` закоммичены. Пересборка из корня репозитория (локальный `protoc` не нужен):

```sh
make proto            # то же: bash scripts/gen-proto.sh
```

Скрипт запускает контейнер `golang:1.26`, ставит в нём `protoc` 3.21.12 и плагины `protoc-gen-go` v1.36.12, `protoc-gen-go-grpc` v1.6.2 и генерирует код
для ledger и auth (`protoc -I proto --go_out=auth --go_opt=module=github.com/AndreyQuantum/golang-study-ms/auth ... proto/auth/v1/auth.proto`).
С `protoc` и плагинами тех же версий в `PATH` - `GEN_PROTO_LOCAL=1 bash scripts/gen-proto.sh`.

## Слои и зависимости

```
cmd/auth ──> internal/app          конфиг, БД, миграции, сборка, gRPC-сервер (health, reflection, shutdown)
                │       │
                ▼       ▼
  internal/grpcserver   internal/repository/{pg,memory}
        │                       │
        ▼                       │
  internal/service ──> token    │      бизнес-логика: bcrypt, выпуск и проверка JWT
        │                       │
        └──> internal/domain <──┘      User, валидация, ошибки, интерфейс UserRepository
```

- `internal/domain` - только стандартная библиотека: `User`, `Credentials`, `NormalizeEmail`, `ValidateEmail`, `ValidatePassword`,
  `ValidationError`, `ErrUserExists`, `ErrInvalidCredentials`, `ErrNotFound`, `ErrInvalidToken`, интерфейс `UserRepository`.
- `internal/repository/pg` и `memory` реализуют `UserRepository` и проходят общий контракт-тест `internal/repository/repotest`.
- `internal/service` знает только domain и `token`: ни `database/sql`, ни pgx, ни gRPC.
- `internal/grpcserver` переводит вызовы gRPC в сервис и ошибки сервиса в коды gRPC.
- `token` - публичный самостоятельный пакет (только `golang-jwt`), его импортирует gateway.
- Подключать инфраструктуру (pg, `internal/db`, миграции, goose) может только `internal/app`. Всё это проверяет `arch_test.go`,
  он же следит, чтобы вызовы БД шли только с `ctx`.

## Тесты

```sh
cd auth
go test -race ./...
```

Без базы интеграционные тесты пропускаются. С базой - отдельная БД с применёнными миграциями (тесты очищают `users`):

```sh
psql -h localhost -U postgres -c "CREATE DATABASE auth_test"
goose -table auth_goose_db_version -dir ./migrations postgres "postgres://postgres:postgres@localhost:5432/auth_test?sslmode=disable" up
AUTH_TEST_DATABASE_URL="postgres://postgres:postgres@localhost:5432/auth_test?sslmode=disable" go test -race ./...
```

БД-пакеты (`internal/repository/pg`, `internal/app`, `cmd/auth`) берут advisory-блокировку на весь прогон (`internal/testdb`) и идут по очереди.
`internal/app` дополнительно применяет миграции с нуля в отдельную схему и проверяет, что создаётся именно `auth_goose_db_version`;
`cmd/auth` поднимает сервер на случайном порту с `-migrate` и проходит Register → Login → проверку токена. gRPC-сервер
тестируется через `bufconn`: полный цикл, дубликат, неверный пароль, невалидный email, просроченный и чужой токен, скрытие внутренних ошибок.
