#!/usr/bin/env bash
# Проверка стенда docker compose итогового проекта: сборка образов, пять сервисов (db, redis, ledger, auth, gateway),
# healthcheck, миграции при старте (-migrate), регистрация и вход, все эндпоинты с токеном, 401 без токена, CSV,
# отчёт с процентом от бюджета, cache hit в логах ledger, Swagger, 503 при остановленном ledger, graceful shutdown.
# Поднимает отдельный проект finalsmoke на нестандартных портах и сносит только его; рабочий стенд и его .env не трогает.
# KEEP=1 - не сносить стенд в конце. Код выхода: 0 все проверки прошли, 1 есть провалы, 2 не выполнены предусловия.
set -u

# Git Bash (MSYS) переписывает аргументы, похожие на пути Unix (/app/healthcheck), в пути Windows - отключаем
export MSYS_NO_PATHCONV=1

cd "$(dirname "$0")/.." || exit 2

P=finalsmoke
# переменные окружения приоритетнее файла .env, поэтому рабочий .env (если есть) на проверку не влияет
export DB_PORT=15432 REDIS_PORT=16379 GATEWAY_PORT=18080 LEDGER_PORT=15051 AUTH_PORT=15052
export REQUEST_TIMEOUT=5s JWT_TTL=1h
# учетные данные БД и пароль Redis тоже фиксированы: иначе их подтянул бы рабочий .env, а psql ниже ходит как postgres/cashapp
export POSTGRES_USER=postgres POSTGRES_PASSWORD=postgres POSTGRES_DB=cashapp REDIS_PASSWORD=
JWT_SECRET=$(openssl rand -hex 32 2>/dev/null || head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
export JWT_SECRET
DC="docker compose -p $P"
BASE="http://localhost:${GATEWAY_PORT}"
S=0
STARTED=0
TOKEN=""
TMPBODY=$(mktemp)
TMPHDR=$(mktemp)
TMPREQ=$(mktemp)
# с MSYS_NO_PATHCONV пути /tmp/... не переводятся сами, а curl в Git Bash может быть родным для Windows: даем путь в виде C:/...
if command -v cygpath >/dev/null 2>&1; then
  TMPBODY_W=$(cygpath -m "$TMPBODY"); TMPHDR_W=$(cygpath -m "$TMPHDR"); TMPREQ_W=$(cygpath -m "$TMPREQ")
else
  TMPBODY_W=$TMPBODY; TMPHDR_W=$TMPHDR; TMPREQ_W=$TMPREQ
fi

ok()   { echo "ok    $1"; }
fail() { echo "FAIL  $1"; S=1; }

cleanup() {
  if [ "$STARTED" = 1 ] && [ "${KEEP:-0}" != 1 ]; then
    $DC down -v --remove-orphans --rmi local >/dev/null 2>&1
  fi
}
trap 'cleanup; rm -f "$TMPBODY" "$TMPHDR" "$TMPREQ"' EXIT

# contains "описание" "подстрока" "фактический вывод"
contains() {
  case "$3" in *"$2"*) ok "$1" ;; *) fail "$1 (ожидалось '$2', получено '$3')" ;; esac
}

# contains_re "описание" "ERE" "текст": то же, что contains, но шаблон - расширенное регулярное выражение.
contains_re() {
  if printf '%s' "$3" | grep -Eq -- "$2"; then ok "$1"; else fail "$1 (ожидалось /$2/, получено '$3')"; fi
}

# utf8_file "текст": пишет текст (с кириллицей) в файл UTF-8 и печатает аргумент "@файл" для http. Кириллицу нельзя
# передавать в curl через argv: на Windows (Git Bash) она уходит в кодовой странице консоли, а не в UTF-8.
utf8_file() {
  printf '%s' "$1" > "$TMPREQ"
  printf '@%s' "$TMPREQ_W"
}

# http "описание" код метод путь [тело [Content-Type]]; тело "@файл" - из файла. С непустым TOKEN шлёт Authorization.
# Тело ответа - в BODY, заголовки - в HEADERS.
http() {
  local desc=$1 want=$2 method=$3 path=$4 body=${5:-} ctype=${6:-application/json} code
  local args=(-s -o "$TMPBODY_W" -D "$TMPHDR_W" -w '%{http_code}' -X "$method" "$BASE$path")
  [ -n "$TOKEN" ] && args+=(-H "Authorization: Bearer $TOKEN")
  [ -n "$body" ] && args+=(-H "Content-Type: $ctype" --data-binary "$body")
  code=$(curl "${args[@]}")
  BODY=$(cat "$TMPBODY" 2>/dev/null)
  HEADERS=$(cat "$TMPHDR" 2>/dev/null)
  if [ "$code" = "$want" ]; then ok "$desc: $code"; else fail "$desc: ожидался $want, получен $code, тело: $BODY"; fi
}

wait_healthy() { # сервис, секунд
  local svc=$1 limit=$2 i st=""
  for ((i = 0; i < limit; i++)); do
    st=$(docker inspect -f '{{.State.Health.Status}}' "$($DC ps -q "$svc")" 2>/dev/null)
    [ "$st" = healthy ] && { ok "$svc healthy"; return 0; }
    sleep 1
  done
  fail "$svc не стал healthy за ${limit}с (статус: $st)"
  $DC logs --tail 20 "$svc"
  return 1
}

# stop_graceful сервис "строка в логе": docker stop шлёт SIGTERM, процесс должен завершиться штатно и быстро
stop_graceful() {
  local svc=$1 line=$2 t0=$SECONDS dt
  $DC stop "$svc" >/dev/null 2>&1
  dt=$((SECONDS - t0))
  if [ "$dt" -lt 10 ]; then ok "stop $svc за ${dt}с"; else fail "stop $svc занял ${dt}с (SIGTERM не дошёл до процесса?)"; fi
  contains "лог $svc: $line" "$line" "$($DC logs "$svc" 2>&1)"
}

echo "== 0. предусловия"
for tool in docker curl; do
  command -v "$tool" >/dev/null || { echo "нет утилиты $tool"; exit 2; }
done
docker info >/dev/null 2>&1 || { echo "docker daemon недоступен"; exit 2; }
for port in "$DB_PORT" "$REDIS_PORT" "$GATEWAY_PORT" "$LEDGER_PORT" "$AUTH_PORT"; do
  if (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; then echo "порт $port занят"; exit 2; fi
done
$DC config --quiet || { fail "docker compose config"; exit 1; }

echo "== 1. сборка образов из корня репозитория"
STARTED=1
if $DC build >/dev/null; then ok "образы ledger, auth, gateway"; else fail "docker compose build"; exit 1; fi

echo "== 2. стенд: db, redis, ledger, auth, gateway"
$DC up -d || { fail "docker compose up -d"; exit 1; }
for svc in db redis; do wait_healthy "$svc" 60 || exit 1; done
for svc in ledger auth; do wait_healthy "$svc" 90 || exit 1; done
wait_healthy gateway 90 || exit 1

echo "== 3. миграции при старте (-migrate)"
contains "лог ledger: миграции" "migrations:" "$($DC logs ledger 2>&1)"
contains "лог auth: миграции" "migrations:" "$($DC logs auth 2>&1)"
tables=$($DC exec -T db psql -U postgres -d cashapp -tAc \
  "select string_agg(tablename, ',' order by tablename) from pg_tables where schemaname = 'public'" 2>&1)
for t in budgets expenses goose_db_version users auth_goose_db_version; do
  contains "таблица $t" "$t" "$tables"
done
contains "лог ledger: адрес gRPC" "ledger gRPC listening on" "$($DC logs ledger 2>&1)"
contains "лог gateway: адреса сервисов" "ledger gRPC: ledger:50051, auth gRPC: auth:50052" "$($DC logs gateway 2>&1)"

echo "== 4. публичные маршруты"
http "GET /ping" 200 GET /ping
contains "ping содержит pong" pong "$BODY"
http "GET /swagger/" 200 GET /swagger/
contains "Swagger UI" "swagger-ui" "$BODY"
http "GET /swagger/openapi.yaml" 200 GET /swagger/openapi.yaml
contains "спецификация OpenAPI" "openapi: 3" "$BODY"
inside=$($DC exec -T gateway wget -qO- http://localhost:8080/ping 2>&1)
contains "wget внутри контейнера gateway" pong "$inside"
for svc in ledger:50051 auth:50052; do
  if $DC exec -T "${svc%%:*}" /app/healthcheck -addr "localhost:${svc##*:}" >/dev/null 2>&1; then ok "grpc health ${svc%%:*}: SERVING"
  else fail "grpc health ${svc%%:*}"; fi
done

echo "== 5. без токена - 401"
http "GET /api/transactions без токена" 401 GET /api/transactions
contains "текст 401" "missing or invalid token" "$BODY"
contains "заголовок WWW-Authenticate" "Bearer" "$(printf '%s' "$HEADERS" | grep -i '^www-authenticate')"
TOKEN=not-a-jwt
http "GET /api/budgets с неверным токеном" 401 GET /api/budgets
TOKEN=""

echo "== 6. регистрация и вход"
http "POST /api/auth/register" 201 POST /api/auth/register '{"email":"smoke@example.com","password":"secret123"}'
contains "ответ регистрации" '"email":"smoke@example.com"' "$BODY"
http "повторная регистрация" 409 POST /api/auth/register '{"email":"smoke@example.com","password":"secret123"}'
http "регистрация с коротким паролем" 400 POST /api/auth/register '{"email":"x@example.com","password":"short"}'
http "вход с неверным паролем" 401 POST /api/auth/login '{"email":"smoke@example.com","password":"wrong-password"}'
http "POST /api/auth/login" 200 POST /api/auth/login '{"email":"smoke@example.com","password":"secret123"}'
contains "тип токена" '"token_type":"Bearer"' "$BODY"
TOKEN=$(printf '%s' "$BODY" | sed -E 's/.*"access_token":"([^"]+)".*/\1/')
[ -n "$TOKEN" ] && [ "$TOKEN" != "$BODY" ] || { fail "токен не получен"; exit 1; }

echo "== 7. защищённые эндпоинты с токеном"
http "POST /api/budgets" 201 POST /api/budgets '{"category":"smoke","limit":500}'
http "POST /api/budgets (кино)" 201 POST /api/budgets "$(utf8_file '{"category":"кино","limit":100}')"
http "GET /api/budgets" 200 GET /api/budgets
contains "бюджеты содержат категорию" '"category":"smoke"' "$BODY"
http "POST /api/transactions" 201 POST /api/transactions '{"amount":450,"category":"smoke","description":"lunch","date":"2025-09-10"}'
http "POST сверх лимита" 409 POST /api/transactions '{"amount":450,"category":"smoke","description":"dinner","date":"2025-09-11"}'
contains "текст 409" "budget exceeded" "$BODY"
http "POST с отрицательной суммой" 400 POST /api/transactions '{"amount":-1,"category":"smoke","date":"2025-09-11"}'
contains "текст 400" "amount must be positive" "$BODY"
http "GET /api/transactions" 200 GET /api/transactions
contains "транзакции содержат lunch" "lunch" "$BODY"
http "POST /api/transactions/bulk" 200 POST "/api/transactions/bulk?workers=4" \
  '[{"amount":5,"category":"nolimit","date":"2025-09-12"},{"amount":5,"category":"nolimit","date":"12.09.2025"}]'
contains "bulk: принят один" '"accepted":1' "$BODY"
contains "bulk: отклонён один" '"rejected":1' "$BODY"

echo "== 8. CSV"
http "POST /api/transactions/import" 200 POST "/api/transactions/import?workers=2" \
  "$(utf8_file $'date,category,amount,description\n2025-09-13,такси,10,вокзал\n2025-09-14,такси,-1,\n14.09.2025,такси,5,\n')" "text/csv"
contains "csv: принята одна строка" '"accepted":1' "$BODY"
contains "csv: ошибки по строкам" '{"line":3,"error":"amount must be positive"},{"line":4,"error":"date must be in YYYY-MM-DD format"}' "$BODY"
http "импорт CSV без колонки amount" 400 POST /api/transactions/import "$(utf8_file $'date,category\n2025-09-13,такси\n')" "text/csv"
if [ -f sheets/examples/transactions.csv ]; then
  http "импорт sheets/examples/transactions.csv" 200 POST /api/transactions/import "@sheets/examples/transactions.csv" "text/csv"
  contains "csv из примера принят" '"rejected":0' "$BODY"
fi
http "GET /api/transactions/export.csv" 200 GET /api/transactions/export.csv
contains "экспорт: Content-Type" "text/csv" "$(printf '%s' "$HEADERS" | grep -i '^content-type')"
contains "экспорт: Content-Disposition" 'filename="transactions.csv"' "$HEADERS"
contains "экспорт: заголовок CSV" "id,date,category,amount,description" "$BODY"
contains "экспорт: строка транзакции" "2025-09-10,smoke,450,lunch" "$BODY"

echo "== 9. отчёт с процентом и кеш"
http "GET /api/reports/summary" 200 GET "/api/reports/summary?from=2025-09-10&to=2025-09-10"
contains "отчёт: процент от бюджета" '{"category":"smoke","total":450,"budget":500,"percent_of_budget":90}' "$BODY"
contains "отчёт: бюджет без расходов" '{"category":"кино","total":0,"budget":100,"percent_of_budget":0}' "$BODY"
http "GET /api/reports/summary повторно" 200 GET "/api/reports/summary?from=2025-09-10&to=2025-09-10"
logs=$($DC logs ledger 2>&1)
contains_re "лог ledger: cache miss" "cache miss report:summary:[0-9]+:2025-09-10:2025-09-10" "$logs"
contains_re "лог ledger: cache hit" "cache hit report:summary:[0-9]+:2025-09-10:2025-09-10" "$logs"
http "отчёт с from позже to" 400 GET "/api/reports/summary?from=2025-09-30&to=2025-09-01"

echo "== 10. ledger недоступен - 503, после перезапуска снова 200"
$DC stop ledger >/dev/null 2>&1
http "GET /api/budgets при остановленном ledger" 503 GET /api/budgets
contains "текст 503" "ledger service unavailable" "$BODY"
$DC start ledger >/dev/null 2>&1
wait_healthy ledger 60
http "GET /api/transactions после перезапуска ledger" 200 GET /api/transactions
contains "данные сохранились" "lunch" "$BODY"

echo "== 11. graceful shutdown"
stop_graceful gateway "gateway stopped"
stop_graceful ledger "ledger stopped"
stop_graceful auth "auth stopped"

echo
if [ "$S" = 0 ]; then echo "RESULT compose-smoke PASS"; else echo "RESULT compose-smoke FAIL"; fi
exit $S
