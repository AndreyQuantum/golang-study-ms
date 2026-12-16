#!/usr/bin/env bash
# Проверка стенда docker compose итогового проекта: сборка образов, пять сервисов (db, redis, ledger, auth, gateway),
# healthcheck, миграции при старте (-migrate), регистрация и вход, все эндпоинты с токеном, 401 без токена, CSV,
# отчёт с процентом от бюджета, hit/miss кеша в /metrics и логах ledger (LOG_LEVEL=debug), свежий отчёт сразу после записи (ревизия в ключе), Swagger, /ready, изоляция данных пользователей, импорт банковской
# выписки, помесячный лимит бюджета, работа при остановленном Redis, быстрые 503 и /ready 503 при остановленном ledger,
# graceful shutdown.
# Поднимает отдельный проект finalsmoke на нестандартных портах и сносит только его; рабочий стенд и его .env не трогает.
# KEEP=1 - не сносить стенд в конце. Код выхода: 0 все проверки прошли, 1 есть провалы, 2 не выполнены предусловия.
set -u

# Git Bash (MSYS) переписывает аргументы, похожие на пути Unix (/app/healthcheck), в пути Windows - отключаем
export MSYS_NO_PATHCONV=1

cd "$(dirname "$0")/.." || exit 2

P=finalsmoke
# переменные окружения приоритетнее файла .env, поэтому рабочий .env (если есть) на проверку не влияет
export DB_PORT=15432 REDIS_PORT=16379 GATEWAY_PORT=18080 LEDGER_PORT=15051 AUTH_PORT=15052 LEDGER_METRICS_PORT=19090
export LEDGER_LOG_LEVEL=debug   # hit/miss кеша пишутся на уровне Debug
export LEDGER_CACHE_BUDGETS=off # стенд с кешем списка бюджетов по умолчанию выключен; рабочий .env на это не влияет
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
  local args=(-s -o "$TMPBODY_W" -D "$TMPHDR_W" -w '%{http_code} %{time_total}' -X "$method" "$BASE$path")
  [ -n "$TOKEN" ] && args+=(-H "Authorization: Bearer $TOKEN")
  [ -n "$body" ] && args+=(-H "Content-Type: $ctype" --data-binary "$body")
  code=$(curl "${args[@]}")
  ELAPSED=${code#* }   # время запроса в секундах (например 0.012); пригодится within
  code=${code%% *}
  BODY=$(cat "$TMPBODY" 2>/dev/null)
  HEADERS=$(cat "$TMPHDR" 2>/dev/null)
  if [ "$code" = "$want" ]; then ok "$desc: $code"; else fail "$desc: ожидался $want, получен $code, тело: $BODY"; fi
}

# within "описание" максимум_секунд: сравнивает ELAPSED последнего запроса http с пределом (дробные секунды)
within() {
  if awk -v e="${ELAPSED:-999}" -v m="$2" 'BEGIN { exit !(e + 0 <= m + 0) }'; then ok "$1: ${ELAPSED}с (предел ${2}с)"
  else fail "$1: ${ELAPSED}с дольше предела ${2}с"; fi
}

# metric "серия": значение счётчика из /metrics ledger (например 'ledger_cache_reads_total{cache="report",result="hit"}');
# нет серии - 0. Метрики публикуются на 127.0.0.1:$LEDGER_METRICS_PORT.
metric() {
  local v
  v=$(curl -s "http://127.0.0.1:${LEDGER_METRICS_PORT}/metrics" | grep -F -- "$1 " | head -1 | awk '{print $2}')
  printf '%s' "${v:-0}"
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
for port in "$DB_PORT" "$REDIS_PORT" "$GATEWAY_PORT" "$LEDGER_PORT" "$AUTH_PORT" "$LEDGER_METRICS_PORT"; do
  if (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; then echo "порт $port занят"; exit 2; fi
done
$DC config --quiet || { fail "docker compose config"; exit 1; }

echo "== 1. сборка образов из корня репозитория"
STARTED=1
BUILD_LOG=$(mktemp)
if $DC build >"$BUILD_LOG" 2>&1; then ok "образы ledger, auth, gateway"; else tail -50 "$BUILD_LOG"; fail "docker compose build"; rm -f "$BUILD_LOG"; exit 1; fi
rm -f "$BUILD_LOG"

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
for t in budgets expenses user_revisions goose_db_version users auth_goose_db_version; do
  contains "таблица $t" "$t" "$tables"
done
contains "лог ledger: адрес gRPC" "ledger gRPC listening on" "$($DC logs ledger 2>&1)"
contains "лог gateway: адреса сервисов" "ledger gRPC: ledger:50051, auth gRPC: auth:50052" "$($DC logs gateway 2>&1)"

echo "== 4. публичные маршруты"
http "GET /ping" 200 GET /ping
contains "ping содержит pong" pong "$BODY"
http "GET /ready" 200 GET /ready
contains "ready: статус" '"status":"ready"' "$BODY"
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
  "$(utf8_file $'date,category,amount,description\n2025-09-13,такси,10,вокзал\n2025-09-14,такси,0,\n2025/09/14,такси,5,\n')" "text/csv"
contains "csv: принята одна строка" '"accepted":1' "$BODY"
contains "csv: ошибки по строкам" '{"line":3,"error":"amount must be positive"},{"line":4,"error":"date must be in YYYY-MM-DD or DD.MM.YYYY format"}' "$BODY"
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
RHIT='ledger_cache_reads_total{cache="report",result="hit"}'
RMISS='ledger_cache_reads_total{cache="report",result="miss"}'
hit0=$(metric "$RHIT"); miss0=$(metric "$RMISS")
http "GET /api/reports/summary" 200 GET "/api/reports/summary?from=2025-09-10&to=2025-09-10"
contains "отчёт: процент от бюджета" '{"category":"smoke","total":450,"budget":500,"percent_of_budget":90}' "$BODY"
contains "отчёт: бюджет без расходов" '{"category":"кино","total":0,"budget":100,"percent_of_budget":0}' "$BODY"
miss1=$(metric "$RMISS")
[ "$miss1" -gt "$miss0" ] && ok "метрики: первый отчёт - cache miss ($miss0 -> $miss1)" || fail "метрики: miss не вырос ($miss0 -> $miss1)"
http "GET /api/reports/summary повторно" 200 GET "/api/reports/summary?from=2025-09-10&to=2025-09-10"
hit1=$(metric "$RHIT")
[ "$hit1" -gt "$hit0" ] && ok "метрики: повторный отчёт - cache hit ($hit0 -> $hit1)" || fail "метрики: hit не вырос ($hit0 -> $hit1)"
contains "метрики: счётчик ошибок инвалидации виден" 'ledger_cache_invalidation_errors_total 0' "$(curl -s "http://127.0.0.1:${LEDGER_METRICS_PORT}/metrics")"
logs=$($DC logs ledger 2>&1)
contains_re "лог ledger (debug): cache miss" "cache miss key=report:summary:[0-9]+:r[0-9]+:2025-09-10:2025-09-10" "$logs"
contains_re "лог ledger (debug): cache hit" "cache hit key=report:summary:[0-9]+:r[0-9]+:2025-09-10:2025-09-10" "$logs"

echo "== 9.1. после записи отчёт сразу свежий (ревизия пользователя в ключе, TTL ждать не нужно)"
http "POST /api/transactions (ещё одна трата за тот же день)" 201 POST /api/transactions '{"amount":11,"category":"nolimit","description":"fresh","date":"2025-09-10"}'
http "отчёт сразу после записи" 200 GET "/api/reports/summary?from=2025-09-10&to=2025-09-10"
contains "свежий отчёт содержит новую трату" '{"category":"nolimit","total":11' "$BODY"
contains "прежние данные на месте" '{"category":"smoke","total":450' "$BODY"
miss2=$(metric "$RMISS")
[ "$miss2" -gt "$miss1" ] && ok "после записи ключ другой ревизии: cache miss ($miss1 -> $miss2)" || fail "после записи отчёт не был промахом ($miss1 -> $miss2)"
rev=$($DC exec -T db psql -U postgres -d cashapp -tAc "select coalesce(max(revision), 0) from user_revisions" 2>&1 | tr -d '[:space:]')
case "$rev" in ''|*[!0-9]*|0) fail "user_revisions: ревизия после записей не выросла ($rev)" ;; *) ok "user_revisions: ревизия пользователя выросла после записей ($rev)" ;; esac
http "отчёт с from позже to" 400 GET "/api/reports/summary?from=2025-09-30&to=2025-09-01"

echo "== 9a. помесячный бюджет: трата прошлого месяца не блокирует текущий"
http "POST /api/budgets (monthly, лимит 100)" 201 POST /api/budgets '{"category":"monthly","limit":100}'
http "трата 100 в октябре" 201 POST /api/transactions '{"amount":100,"category":"monthly","date":"2025-10-15"}'
http "ещё 1 в октябре - лимит месяца исчерпан" 409 POST /api/transactions '{"amount":1,"category":"monthly","date":"2025-10-20"}'
http "трата 100 в ноябре - новый месяц" 201 POST /api/transactions '{"amount":100,"category":"monthly","date":"2025-11-15"}'
http "ещё 1 в ноябре" 409 POST /api/transactions '{"amount":1,"category":"monthly","date":"2025-11-16"}'
http "отчёт за октябрь" 200 GET "/api/reports/summary?from=2025-10-01&to=2025-10-31"
contains "октябрь: бюджет = лимит месяца" '{"category":"monthly","total":100,"budget":100,"percent_of_budget":100}' "$BODY"
http "отчёт за квартал" 200 GET "/api/reports/summary?from=2025-10-01&to=2025-12-31"
contains "квартал: бюджет = лимит x 3 месяца" '{"category":"monthly","total":200,"budget":300,"percent_of_budget":66.67}' "$BODY"

echo "== 9b. изоляция данных пользователей"
TOKEN1=$TOKEN
http "регистрация второго пользователя" 201 POST /api/auth/register '{"email":"smoke2@example.com","password":"secret123"}'
http "вход второго пользователя" 200 POST /api/auth/login '{"email":"smoke2@example.com","password":"secret123"}'
TOKEN=$(printf '%s' "$BODY" | sed -E 's/.*"access_token":"([^"]+)".*/\1/')
http "второй: GET /api/transactions" 200 GET /api/transactions
[ "$BODY" = "[]" ] && ok "второй пользователь не видит транзакции первого" || fail "второй видит чужие транзакции: $BODY"
http "второй: GET /api/budgets" 200 GET /api/budgets
[ "$BODY" = "[]" ] && ok "второй пользователь не видит бюджеты первого" || fail "второй видит чужие бюджеты: $BODY"
http "второй: отчёт за период первого" 200 GET "/api/reports/summary?from=2025-09-01&to=2025-09-30"
contains "второй: пустой отчёт" '"total":0' "$BODY"
http "второй: экспорт CSV" 200 GET /api/transactions/export.csv
contains "второй: в экспорте нет чужих строк" "id,date,category,amount,description" "$BODY"
case "$BODY" in *lunch*) fail "второй: в экспорте чужая транзакция" ;; *) ok "второй: экспорт без транзакций первого" ;; esac
http "второй: свой бюджет smoke с другим лимитом" 201 POST /api/budgets '{"category":"smoke","limit":1000}'
http "второй: трата 900 в категории smoke (у первого лимит исчерпан)" 201 POST /api/transactions '{"amount":900,"category":"smoke","date":"2025-09-10"}'
TOKEN=$TOKEN1
http "первый: бюджеты без изменений" 200 GET /api/budgets
contains "первый: лимит smoke по-прежнему 500" '{"category":"smoke","limit":500}' "$BODY"
# кеш списка бюджетов выключен по умолчанию: GET /api/budgets шёл в базу, без чтения кеша и без ключей budgets: в Redis
contains "лог ledger: кеш бюджетов выключен" "budgets list cache: off" "$($DC logs ledger 2>&1)"
bseries=$(curl -s "http://127.0.0.1:${LEDGER_METRICS_PORT}/metrics" | grep -c '^ledger_cache_reads_total{cache="budgets"')
[ "$bseries" -eq 4 ] && ok "метрики: все 4 серии cache=budgets на месте" || fail "метрики: серий cache=budgets $bseries из 4 (метрика переименована или /metrics недоступен)"
bsum=0
for r in hit miss error bypass; do bsum=$((bsum + $(metric "ledger_cache_reads_total{cache=\"budgets\",result=\"$r\"}"))); done
[ "$bsum" -eq 0 ] && ok "метрики: кеш бюджетов не читался (cache=budgets, все результаты 0)" || fail "метрики: кеш бюджетов читался ($bsum чтений) при LEDGER_CACHE_BUDGETS=off"
if [ "$($DC exec -T redis redis-cli ping 2>/dev/null | tr -d '\r')" = "PONG" ]; then
  bkeys=$($DC exec -T redis redis-cli --scan --pattern 'budgets:*' | tr -d '\r')
  [ -z "$bkeys" ] && ok "Redis: ключей budgets:* нет" || fail "Redis: есть ключи budgets:* ($bkeys)"
else
  fail "Redis: redis-cli ping не ответил PONG, ключи budgets:* не проверены"
fi
http "первый: транзакции без чужой траты" 200 GET /api/transactions
case "$BODY" in *'"amount":900'*) fail "первый видит транзакцию второго" ;; *) ok "первый не видит транзакции второго" ;; esac

echo "== 9c. импорт банковской выписки (sheets/examples/bank-statement.csv: разделитель ;, русские заголовки, DD.MM.YYYY, десятичная запятая)"
http "импорт bank-statement.csv" 200 POST "/api/transactions/import?workers=1" "@sheets/examples/bank-statement.csv" "text/csv"
contains "выписка: принято 6 расходов" '"accepted":6' "$BODY"
contains "выписка: отклонена 1 строка дохода" '"rejected":1' "$BODY"
contains "выписка: доход отклонён с номером строки" '"line":6,"error":"income row skipped"' "$BODY"
http "экспорт после импорта выписки" 200 GET /api/transactions/export.csv
contains "выписка: расход как положительная сумма" "2025-09-02,еда,2350.5,Покупка продуктов на неделю" "$BODY"
contains "выписка: дата без времени" "2025-09-01,жильё,35000," "$BODY"

echo "== 9d. Redis остановлен: запись и отчёт работают из БД"
$DC stop redis >/dev/null 2>&1
http "POST /api/transactions при остановленном Redis" 201 POST /api/transactions '{"amount":7,"category":"nolimit","description":"redis-down","date":"2025-09-20"}'
within "запись без Redis не задерживается" 3
http "GET /api/reports/summary при остановленном Redis" 200 GET "/api/reports/summary?from=2025-09-20&to=2025-09-20"
contains "отчёт без кеша считается из БД" '"total":7' "$BODY"
within "отчёт без Redis не задерживается" 3
http "GET /api/budgets при остановленном Redis" 200 GET /api/budgets
$DC start redis >/dev/null 2>&1
wait_healthy redis 60
http "POST /api/transactions после запуска Redis" 201 POST /api/transactions '{"amount":3,"category":"nolimit","description":"redis-up","date":"2025-09-21"}'

echo "== 10. ledger недоступен - быстрые 503 и /ready 503, после перезапуска снова 200"
$DC stop ledger >/dev/null 2>&1
http "GET /ready при остановленном ledger" 503 GET /ready
contains "текст /ready 503" "ledger not ready" "$BODY"
within "/ready отвечает быстро" 4
http "GET /api/budgets при остановленном ledger" 503 GET /api/budgets
contains "текст 503" "ledger service unavailable" "$BODY"
within "503 без долгого ожидания соединения" 4
http "POST /api/transactions при остановленном ledger" 503 POST /api/transactions '{"amount":1,"category":"nolimit","date":"2025-09-22"}'
within "503 на записи" 4
http "GET /ping при остановленном ledger (liveness)" 200 GET /ping
$DC start ledger >/dev/null 2>&1
wait_healthy ledger 60
http "GET /api/transactions после перезапуска ledger" 200 GET /api/transactions
contains "данные сохранились" "lunch" "$BODY"
http "GET /ready после перезапуска ledger" 200 GET /ready

echo "== 11. graceful shutdown"
stop_graceful gateway "gateway stopped"
stop_graceful ledger "ledger stopped"
stop_graceful auth "auth stopped"

echo
if [ "$S" = 0 ]; then echo "RESULT compose-smoke PASS"; else echo "RESULT compose-smoke FAIL"; fi
exit $S
