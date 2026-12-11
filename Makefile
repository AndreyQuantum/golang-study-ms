# Makefile итогового проекта (ДЗ 12). Запускать из корня репозитория: make help
# Переменные подхватываются из .env (make env создает его из .env.example).

SHELL := bash
MODULES := ledger auth gateway hw1
GOOSE := github.com/pressly/goose/v3/cmd/goose@v3.30.2

-include .env
export

# Для миграций с хоста: DATABASE_URL можно задать явно, иначе он собирается из POSTGRES_* и DB_PORT (порт опубликован на 127.0.0.1).
PG_USER := $(or $(POSTGRES_USER),postgres)
PG_PASS := $(or $(POSTGRES_PASSWORD),postgres)
PG_DB := $(or $(POSTGRES_DB),cashapp)
PG_PORT := $(or $(DB_PORT),5432)
MIGRATE_URL := $(or $(DATABASE_URL),postgres://$(PG_USER):$(PG_PASS)@127.0.0.1:$(PG_PORT)/$(PG_DB)?sslmode=disable)

.PHONY: help build test cover migrate-up migrate-down compose-up compose-down logs proto smoke env

help:
	@echo "build         - собрать бинари ledger, auth, gateway в bin/"
	@echo "test          - go test ./... во всех модулях (ledger, auth, gateway, hw1)"
	@echo "cover         - покрытие: cover.out в каждом модуле и итоговый процент"
	@echo "migrate-up    - применить миграции ledger и auth (goose, БД из .env на 127.0.0.1)"
	@echo "migrate-down  - откатить по одной миграции ledger и auth"
	@echo "compose-up    - docker compose up -d --build"
	@echo "compose-down  - docker compose down"
	@echo "logs          - поток логов gateway, ledger и db"
	@echo "proto         - сгенерировать код из proto (scripts/gen-proto.sh)"
	@echo "smoke         - сквозная проверка стенда (scripts/compose-smoke.sh)"
	@echo "env           - создать .env из .env.example со случайным JWT_SECRET"

build:
	mkdir -p bin
	cd ledger && go build -o ../bin/ledger ./cmd/ledger
	cd auth && go build -o ../bin/auth ./cmd/auth
	cd gateway && go build -o ../bin/gateway .

test:
	set -e; for m in $(MODULES); do (cd $$m && go test ./...); done

cover:
	set -e; for m in $(MODULES); do \
		(cd $$m && go test -coverprofile=cover.out ./... && echo "== $$m" && go tool cover -func=cover.out | tail -n 1); \
	done

migrate-up:
	cd ledger && go run $(GOOSE) -dir migrations postgres "$(MIGRATE_URL)" up
	cd auth && GOOSE_TABLE=auth_goose_db_version go run $(GOOSE) -dir migrations postgres "$(MIGRATE_URL)" up

migrate-down:
	cd ledger && go run $(GOOSE) -dir migrations postgres "$(MIGRATE_URL)" down
	cd auth && GOOSE_TABLE=auth_goose_db_version go run $(GOOSE) -dir migrations postgres "$(MIGRATE_URL)" down

compose-up:
	docker compose up -d --build

compose-down:
	docker compose down

logs:
	docker compose logs -f gateway ledger db

proto:
	bash scripts/gen-proto.sh

smoke:
	bash scripts/compose-smoke.sh

env:
	@if [ -f .env ]; then echo ".env уже есть, не трогаю"; else \
		secret=$$(openssl rand -hex 32) && \
		sed "s/^JWT_SECRET=.*/JWT_SECRET=$$secret/" .env.example > .env && \
		echo ".env создан со случайным JWT_SECRET"; fi
