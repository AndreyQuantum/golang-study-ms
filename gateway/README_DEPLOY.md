# Развертывание на виртуальной машине (ДЗ 12)

Стенд (db, redis, ledger, auth, gateway) поднимается одной командой `docker compose` на любой VM с Ubuntu 22.04 или новее.
Снаружи доступен только gateway (порт 8080); PostgreSQL, Redis, ledger и auth публикуются на `127.0.0.1` самой VM.

## 1. Подготовка VM

Нужны Docker Engine, плагин compose, git и openssl (в Ubuntu он есть). Установка Docker из официального репозитория:

```sh
sudo apt-get update
sudo apt-get install -y ca-certificates curl git make
sudo install -m 0755 -d /etc/apt/keyrings
sudo curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
sudo chmod a+r /etc/apt/keyrings/docker.asc
echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu $(. /etc/os-release && echo "$VERSION_CODENAME") stable" | sudo tee /etc/apt/sources.list.d/docker.list > /dev/null
sudo apt-get update
sudo apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
sudo usermod -aG docker "$USER"   # после этого перезайдите по ssh
docker compose version
```

## 2. Код и настройки

```sh
git clone https://github.com/AndreyQuantum/golang-study-ms.git
cd golang-study-ms
git checkout final-project
make env            # создает .env из .env.example со случайным JWT_SECRET
```

Без `make` то же вручную:

```sh
cp .env.example .env
sed -i "s/^JWT_SECRET=.*/JWT_SECRET=$(openssl rand -hex 32)/" .env
```

В `.env` на сервере стоит заменить пароли: `POSTGRES_PASSWORD` и, при желании, `REDIS_PASSWORD` (пустой - без пароля). Пароль Postgres действует
только при первом создании тома `pgdata`; если стенд уже запускался, смена пароля потребует `docker compose down -v` (данные будут удалены).

Если перед gateway стоит reverse proxy (nginx, haproxy, Caddy) на этой же VM, задайте `GATEWAY_BIND=127.0.0.1`, чтобы порт 8080 не торчал наружу.
Для прямого доступа по IP оставьте `GATEWAY_BIND=0.0.0.0`.

## 3. Firewall

```sh
sudo ufw allow OpenSSH
sudo ufw allow 8080/tcp
sudo ufw enable
sudo ufw status
```

Порты 5432, 6379, 50051 и 50052 открывать не нужно, и они наружу и не публикуются. Если VM у облачного провайдера, порт 8080/tcp откройте
ещё и в группе безопасности (security group) провайдера.

## 4. Запуск

```sh
docker compose up -d --build
docker compose ps       # все сервисы должны быть healthy
```

Миграции применяют сами ledger и auth при старте (флаг `-migrate` в compose).

## 5. Проверка

С любой машины подставьте адрес VM вместо `<VM_IP>`:

```sh
curl http://<VM_IP>:8080/ping       # {"message":"pong"}  - gateway жив
curl http://<VM_IP>:8080/ready      # {"status":"ready"}  - gateway видит ledger и auth
```

Защищенный вызов с токеном:

```sh
curl -s -X POST http://<VM_IP>:8080/api/auth/register \
  -H 'Content-Type: application/json' \
  -d '{"email":"me@example.com","password":"secret123"}'
# {"id":1,"email":"me@example.com"}

curl -s -X POST http://<VM_IP>:8080/api/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"email":"me@example.com","password":"secret123"}'
# {"access_token":"<токен>","token_type":"Bearer",...}

TOKEN=<значение access_token из ответа>
curl -s http://<VM_IP>:8080/api/transactions -H "Authorization: Bearer $TOKEN"
# []
```

Без заголовка `Authorization` тот же запрос вернет `401 {"error":"missing or invalid token"}`. Документация API - `http://<VM_IP>:8080/swagger/`.

Логи: `make logs` (или `docker compose logs -f gateway ledger db`). Остановка: `docker compose down` (данные в томе `pgdata` сохраняются).

## 6. Обновление

```sh
git pull
docker compose up -d --build
```

## Временный публичный адрес для Google Sheets

Скрипт Apps Script выполняется на серверах Google и до `localhost` не достучится. Если стенд запущен на своей машине, а не на VM с публичным адресом,
откройте gateway через cloudflared (регистрация не нужна):

```sh
cloudflared tunnel --url http://localhost:8080
```

В выводе появится адрес вида `https://<случайные-слова>.trycloudflare.com`. Проверьте `curl https://<адрес>/ping` и укажите этот адрес в таблице
(меню Cashapp, Настройки API; подробнее - [sheets/README.md](../sheets/README.md)). Адрес меняется при каждом запуске туннеля, а сам туннель открывает API
всем, кто знает адрес: не держите его включенным дольше демонстрации.
