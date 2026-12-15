# Демо-сценарий: от таблицы к отчёту с анализом трат

Сценарий показывает весь путь данных: траты за месяц вносятся в Google-таблицу (или берутся из CSV), уходят в API, сохраняются в PostgreSQL,
а обратно приходит отчёт по категориям с процентом использования бюджета, подсветкой перерасхода и диаграммой.

Данные - [sheets/examples/transactions.csv](../sheets/examples/transactions.csv) (22 траты за сентябрь 2025) и
[sheets/examples/budgets.csv](../sheets/examples/budgets.csv) (6 бюджетов). Команды выполняются из корня репозитория.

## Живая таблица на стенде VPS

Таблица [Cashapp - аналитика личных трат](https://docs.google.com/spreadsheets/d/1FR-KRaI957M_2bIwwMBAu-0fTwpA8M2wwSZyqtRIymw/edit?usp=sharing) (просмотр по ссылке) подключена к API `https://go-cashapp.zelentsov.dev`. В своей копии (Файл → Создать копию) сначала выполните Cashapp → Настройки API с этим адресом: он хранится в свойствах документа и при копировании может не перенестись.
Сценарий в ней прогнан так: Cashapp → Настройки API, Зарегистрироваться, Создать листы-шаблоны; на листы внесены данные из
`sheets/examples` и одна трата сверх бюджета (такси 2500 ₽ 30.09); затем Отправить бюджеты, Отправить транзакции, Построить отчёт.
Бюджеты здесь отправлены раньше трат, поэтому правило лимита отклоняет три траты; в разделах ниже бюджеты задаются после загрузки трат.

Бюджеты приняты API (статус `OK` у каждой строки):

![Лист «Бюджеты» после отправки](img/sheet-budgets.png)

Траты: 20 приняты, 3 отклонены с ответом 409 «превышен бюджет категории». Развлечения: лимит 6000 ₽, до боулинга потрачено 4700 ₽;
транспорт: лимит 5000 ₽, до такси потрачено 2870 ₽:

![Лист «Транзакции» после отправки](img/sheet-transactions.png)

Отчёт за 2025-09-01 … 2025-09-30, построенный из API: траты по категориям, бюджет, процент бюджета (еда 97% подсвечена), итог 72 001,25 ₽ и диаграмма:

![Лист «Отчёт»](img/sheet-report.png)

## 0. Стенд

Поднять стенд (db, redis, ledger, auth, gateway) по инструкции из [корневого README](../README.md): создать `.env` (`make env` или `cp .env.example .env`) и выполнить

```sh
docker compose up -d --build
docker compose ps        # все сервисы healthy
curl http://localhost:8080/ping
# {"message":"pong"}
curl http://localhost:8080/ready
# {"status":"ready"}
```

Для Google-таблицы стенд должен быть доступен из интернета: на VPS ([gateway/README_DEPLOY.md](../gateway/README_DEPLOY.md)) либо через временный туннель (шаг 3, путь А).

Ожидаемые цифры ниже верны для **чистой базы**. Если стенд уже использовался, начните с `docker compose down -v` (удаляет тома с данными) и поднимите его заново.
Документация API: Swagger UI на http://localhost:8080/swagger/.

## 1. Регистрация и вход

```sh
curl -i -X POST http://localhost:8080/api/auth/register \
  -H "Content-Type: application/json" -d '{"email":"demo@example.com","password":"secret123"}'
# HTTP/1.1 201 Created
# {"id":1,"email":"demo@example.com"}

TOKEN=$(curl -s -X POST http://localhost:8080/api/auth/login \
  -H "Content-Type: application/json" -d '{"email":"demo@example.com","password":"secret123"}' \
  | sed -E 's/.*"access_token":"([^"]+)".*/\1/')
echo "$TOKEN"
# eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9....
```

С `jq` то же короче: `TOKEN=$(curl -s ... | jq -r .access_token)`. Полный ответ входа: `{"access_token":"<jwt>","token_type":"Bearer","expires_in":86400}`.

Проверки отказов:

```sh
curl -s -X POST http://localhost:8080/api/auth/register \
  -H "Content-Type: application/json" -d '{"email":"demo@example.com","password":"secret123"}'
# 409 {"error":"user already exists"}

curl -s -X POST http://localhost:8080/api/auth/login \
  -H "Content-Type: application/json" -d '{"email":"demo@example.com","password":"wrong-password"}'
# 401 {"error":"invalid email or password"}
```

## 2. Без токена - 401

```sh
curl -i http://localhost:8080/api/transactions
# HTTP/1.1 401 Unauthorized
# {"error":"missing or invalid token"}

curl -i http://localhost:8080/api/transactions -H "Authorization: Bearer not-a-jwt"
# HTTP/1.1 401 Unauthorized
# {"error":"missing or invalid token"}
```

`/ping`, `/ready`, `/swagger/`, регистрация и вход работают без токена, всё остальное под `/api` - только с ним.

## 3. Загрузка данных

Выберите **один** путь: оба загружают одни и те же 22 траты, и повтор на той же базе их задвоит.

Порядок важен: **сначала траты, потом бюджеты.** Лимит бюджета - на календарный месяц; он проверяется при добавлении траты (траты категории за месяц её даты вместе с новой не больше лимита),
а новый бюджет не пересчитывает уже внесённые траты. Все 22 траты - сентябрь 2025, поэтому для них лимит месяца и лимит за весь период совпадают. Так мы вносим фактические траты месяца, затем задаём лимиты и смотрим, где их превысили.
Если сначала задать бюджеты, лишние траты «развлечений» будут отклонены с `budget exceeded`, и перерасхода в отчёте не будет.

### Путь А: Google-таблица

Настройка таблицы, туннеля и скрипта - [sheets/README.md](../sheets/README.md). Кратко:

1. Открыть API в интернет: `cloudflared tunnel --url http://localhost:8080` (или `ngrok http 8080`) - серверы Google не видят `localhost`.
2. В таблице с подключённым `Code.gs`: **Cashapp → Создать листы-шаблоны** (или импорт CSV из `sheets/examples/` на листы «Транзакции» и «Бюджеты»).
3. **Cashapp → Настройки API** → адрес туннеля; **Cashapp → Войти** → `demo@example.com` / `secret123`.
4. **Cashapp → Отправить транзакции** → во всех 22 строках «Статус» = `OK` (уведомление «принято 22, отклонено 0»).
5. **Cashapp → Отправить бюджеты** → во всех 6 строках `OK`.

### Путь Б: curl

Траты - одним CSV-файлом:

```sh
curl -s -X POST http://localhost:8080/api/transactions/import \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: text/csv" \
  --data-binary @sheets/examples/transactions.csv
# 200 {"accepted":22,"rejected":0,"errors":[]}
```

Бюджеты - по строке `budgets.csv` на запрос:

```sh
tail -n +2 sheets/examples/budgets.csv | while IFS=, read -r category limit; do
  curl -s -X POST http://localhost:8080/api/budgets \
    -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
    -d "{\"category\":\"$category\",\"limit\":$limit}"
done
# 201 {"category":"еда","limit":18000}
# 201 {"category":"жильё","limit":55000}
# ... всего 6 строк
```

Сводка импорта CSV с ошибками - номера строк файла (`line`, заголовок - строка 1). Отказы не меняют данные, поэтому шаг можно выполнить в любой момент:

```sh
printf 'date,category,amount\n2025-09-30,еда,0\n2025/09/30,еда,5\n' | \
  curl -s -X POST http://localhost:8080/api/transactions/import \
    -H "Authorization: Bearer $TOKEN" -H "Content-Type: text/csv" --data-binary @-
# 200 {"accepted":0,"rejected":2,"errors":[{"line":2,"error":"amount must be positive"},{"line":3,"error":"date must be in YYYY-MM-DD or DD.MM.YYYY format"}]}
```

## 4. Отчёт

```sh
curl -s "http://localhost:8080/api/reports/summary?from=2025-09-01&to=2025-09-30" -H "Authorization: Bearer $TOKEN"
```

### Ожидаемый отчёт

```json
{"from":"2025-09-01","to":"2025-09-30","total":75691.25,"categories":[
  {"category":"еда","total":17461,"budget":18000,"percent_of_budget":97.01},
  {"category":"жильё","total":40520.25,"budget":55000,"percent_of_budget":73.67},
  {"category":"здоровье","total":3950,"budget":6000,"percent_of_budget":65.83},
  {"category":"образование","total":0,"budget":3000,"percent_of_budget":0},
  {"category":"подарки","total":2500},
  {"category":"развлечения","total":8390,"budget":6000,"percent_of_budget":139.83},
  {"category":"транспорт","total":2870,"budget":5000,"percent_of_budget":57.4}]}
```

(API возвращает JSON одной строкой, здесь он разбит для чтения.)

| Категория | Потрачено | Бюджет | % бюджета | Подсветка в таблице |
|-----------|----------:|-------:|----------:|---------------------|
| еда | 17 461,00 | 18 000,00 | 97,01 | жёлтая (80-100%) |
| жильё | 40 520,25 | 55 000,00 | 73,67 | - |
| здоровье | 3 950,00 | 6 000,00 | 65,83 | - |
| образование | 0,00 | 3 000,00 | 0,00 | - |
| подарки | 2 500,00 | — | — | бюджета нет |
| развлечения | 8 390,00 | 6 000,00 | 139,83 | красная (> 100%) |
| транспорт | 2 870,00 | 5 000,00 | 57,40 | - |
| **Итого** | **75 691,25** | **93 000,00** | | |

«Бюджет» в строке «Итого» - сумма лимитов (у «подарков» лимита нет).

Анализ трат:

- **Перерасход - «развлечения»**: 8 390 при лимите 6 000, на 2 390 (39,83%) больше. Основные статьи - концерт (3 500) и боулинг (2 100).
- **На грани - «еда»**: 97,01% лимита, до лимита осталось 539. Следующая крупная покупка продуктов будет отклонена (шаг 6).
- Жильё (73,67%), здоровье (65,83%) и транспорт (57,4%) - в пределах лимитов; на образование в сентябре не тратили (0%).
- «Подарки» (2 500) без бюджета: категория попала в отчёт из-за трат, процента у неё нет.
- Всего за месяц 75 691,25, из них больше половины (53,5%) - жильё.

Правила отчёта: категории - объединение категорий с тратами за период и категорий с бюджетом (поэтому есть «образование» с нулём), сортировка по имени;
`budget` и `percent_of_budget` есть только у категорий с бюджетом; процент = потрачено / бюджет * 100 с округлением до 2 знаков.
Отчёт за один месяц показывает месячный лимит как есть; за несколько месяцев `budget` = лимит x число задетых календарных месяцев.

### В таблице

На листе «Отчёт» в `B1` - `2025-09-01`, в `B2` - `2025-09-30` (шаблон ставит их сам), затем **Cashapp → Построить отчёт**. Появляется таблица выше
с подсветкой: строка «развлечения» - красным, «еда» - жёлтым; справа - столбчатая диаграмма «Расходы по категориям (2025-09-01 … 2025-09-30)»,
в `B3` - время построения. Повторный запуск пересоздаёт таблицу и диаграмму.

### Кеш отчёта

Повторите запрос отчёта в течение 30 секунд и посмотрите счётчики кеша ledger (метрики - на `127.0.0.1:9090`):

```sh
curl -s "http://localhost:8080/api/reports/summary?from=2025-09-01&to=2025-09-30" -H "Authorization: Bearer $TOKEN" > /dev/null
curl -s 127.0.0.1:9090/metrics | grep 'ledger_cache_reads_total{cache="report"'
# ledger_cache_reads_total{cache="report",result="hit"} 1
# ledger_cache_reads_total{cache="report",result="miss"} 1
```

Первый запрос считается в PostgreSQL (miss), повторный отдаётся из Redis (hit). Построение отчёта в таблице - такой же запрос,
поэтому его повтор тоже даёт hit. Кеш сбрасывается после добавления трат, импорта с принятыми строками и изменения бюджета: запись поднимает ревизию пользователя,
и следующий запрос берёт другой ключ (`report:summary:<user>:r<ревизия>:...`), удалять ключи не нужно.

Кеш списка бюджетов (`GET /api/budgets`) по умолчанию выключен: замер показал, что на текущих объёмах он не быстрее базы (README, раздел Redis, «Измерение»). Чтобы увидеть его в работе, пересоздайте ledger с `LEDGER_CACHE_BUDGETS=on` (`LEDGER_CACHE_BUDGETS=on docker compose up -d --wait ledger`): два запроса `GET /api/budgets` дадут `ledger_cache_reads_total{cache="budgets",result="miss"}` и `...result="hit"`, а в Redis появится ключ `budgets:<user>:r<ревизия>`.

Hit и miss построчно пишутся в лог на уровне Debug. Пересоздайте ledger с `LEDGER_LOG_LEVEL=debug` (контейнер создаётся заново: прежний лог и счётчики `/metrics` обнуляются), затем сделайте те же два запроса отчёта и только после этого смотрите лог:

```sh
LEDGER_LOG_LEVEL=debug docker compose up -d --wait ledger   # ждёт, пока ledger станет healthy
curl -s "http://localhost:8080/api/reports/summary?from=2025-09-01&to=2025-09-30" -H "Authorization: Bearer $TOKEN" > /dev/null
curl -s "http://localhost:8080/api/reports/summary?from=2025-09-01&to=2025-09-30" -H "Authorization: Bearer $TOKEN" > /dev/null
docker compose logs ledger | grep cache
# ... cache miss key=report:summary:1:r<ревизия>:2025-09-01:2025-09-30
# ... cache hit key=report:summary:1:r<ревизия>:2025-09-01:2025-09-30
```

`<ревизия>` - счётчик пользователя из таблицы `user_revisions`: каждая принятая транзакция (в том числе строка импорта) и каждый `SetBudget` поднимают его на единицу, поэтому к этому шагу он уже заметно больше нуля. Точное значение:

```sh
docker compose exec -T db psql -U postgres cashapp -Atc "select revision from user_revisions where user_id = 1"
```

## 5. Экспорт CSV

```sh
curl -s -D - -o transactions-export.csv http://localhost:8080/api/transactions/export.csv -H "Authorization: Bearer $TOKEN"
# HTTP/1.1 200 OK
# Content-Disposition: attachment; filename="transactions.csv"
# Content-Type: text/csv; charset=utf-8

head -n 3 transactions-export.csv
# id,date,category,amount,description
# 22,2025-09-29,еда,1540,продукты
# 21,2025-09-28,транспорт,300,автобус за город
wc -l transactions-export.csv
# 23 transactions-export.csv
```

Строки идут новыми сверху, `id` зависят от порядка вставки (при импорте пулом воркеров он не определён), поэтому могут отличаться от примера.
В таблице то же самое делает **Cashapp → Загрузить транзакции из API** (лист «Выгрузка»). Выгрузку можно снова загрузить через
`POST /api/transactions/import`: колонка `id` при импорте игнорируется.

## 6. Превышение бюджета - 409

До лимита «еды» осталось 539, у «развлечений» лимит уже превышен:

```sh
curl -i -X POST http://localhost:8080/api/transactions \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"amount":600,"category":"еда","description":"продукты","date":"2025-09-30"}'
# HTTP/1.1 409 Conflict
# {"error":"budget exceeded"}

curl -i -X POST http://localhost:8080/api/transactions \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"amount":100,"category":"развлечения","description":"кино","date":"2025-09-30"}'
# HTTP/1.1 409 Conflict
# {"error":"budget exceeded"}
```

В таблице то же самое видно, если добавить на лист «Транзакции» строку `2025-09-30 | еда | 600 | продукты` и снова выбрать «Отправить транзакции»:
у новой строки «Статус» = «превышен бюджет категории», а уже отправленные строки (со статусом `OK`) повторно не уходят.

Необязательно, после всех шагов выше (данные изменятся): трата, которая укладывается в лимит, принимается и поднимает ревизию пользователя, поэтому кеш отчёта сбрасывается:

```sh
curl -s -X POST http://localhost:8080/api/transactions \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"amount":500,"category":"еда","description":"продукты","date":"2025-09-30"}'
# 201 {"id":23,"amount":500,"category":"еда","description":"продукты","date":"2025-09-30"}

curl -s "http://localhost:8080/api/reports/summary?from=2025-09-01&to=2025-09-30" -H "Authorization: Bearer $TOKEN"
# total 76191.25, еда: total 17961, percent_of_budget 99.78; счётчик miss в /metrics снова вырос (в логе при debug - cache miss с ключом report:summary:1:r<ревизия+1>:..., ревизия на единицу больше прежней)
```

## 7. Помесячный лимит, банковская выписка и изоляция пользователей

**Помесячный лимит.** Трата прошлого месяца не блокирует текущий (бюджет и даты - любые, ниже категория, которой нет в демо-данных):

```sh
curl -s -X POST http://localhost:8080/api/budgets -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" -d '{"category":"monthly","limit":100}'
curl -s -X POST http://localhost:8080/api/transactions -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" -d '{"amount":100,"category":"monthly","date":"2025-10-15"}'
# 201: октябрь использован целиком
curl -s -X POST http://localhost:8080/api/transactions -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" -d '{"amount":100,"category":"monthly","date":"2025-11-15"}'
# 201: в ноябре лимит свой
curl -s -X POST http://localhost:8080/api/transactions -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" -d '{"amount":1,"category":"monthly","date":"2025-11-16"}'
# 409 {"error":"budget exceeded"}
curl -s "http://localhost:8080/api/reports/summary?from=2025-10-01&to=2025-12-31" -H "Authorization: Bearer $TOKEN"
# {"from":"2025-10-01","to":"2025-12-31","total":200,"categories":[{"category":"monthly","total":200,"budget":300,"percent_of_budget":66.67}]}
```

**Банковская выписка и второй пользователь.** [sheets/examples/bank-statement.csv](../sheets/examples/bank-statement.csv) - выписка с разделителем `;`, русскими заголовками, датами
`DD.MM.YYYY HH:MM:SS`, десятичной запятой и расходами со знаком минус. Загрузим её от имени второго пользователя: у него нет бюджетов, а данные первого он не видит.

```sh
curl -s -X POST http://localhost:8080/api/auth/register -H "Content-Type: application/json" -d '{"email":"demo2@example.com","password":"secret123"}'
TOKEN2=$(curl -s -X POST http://localhost:8080/api/auth/login -H "Content-Type: application/json" -d '{"email":"demo2@example.com","password":"secret123"}' \
  | sed -E 's/.*"access_token":"([^"]+)".*/\1/')
curl -s -X POST "http://localhost:8080/api/transactions/import?workers=1" -H "Authorization: Bearer $TOKEN2" -H "Content-Type: text/csv" \
  --data-binary @sheets/examples/bank-statement.csv
# 200 {"accepted":6,"rejected":1,"errors":[{"line":6,"error":"income row skipped"}]}
```

Шесть расходов приняты (суммы берутся по модулю), строка дохода (зарплата, `+120 000,00`) отклонена с номером строки файла. Отчёт второго пользователя за сентябрь
(`GET /api/reports/summary?from=2025-09-01&to=2025-09-30` с `$TOKEN2`) даёт `total` 44340.5 и ни одной категории с бюджетом, а отчёт первого пользователя с `$TOKEN` не изменился.

## 8. Завершение

```sh
docker compose down      # данные остаются в томах
docker compose down -v   # удалить и данные
```

Туннель (cloudflared / ngrok) остановите Ctrl+C.
