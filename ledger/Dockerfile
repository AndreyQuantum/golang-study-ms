# syntax=docker/dockerfile:1
# Контекст сборки - корень репозитория (так же, как у gateway и auth).
# Сборка из корня: docker build -f ledger/Dockerfile -t cashapp-ledger .
# Образ - gRPC-сервис ledger (ledger.v1.LedgerService) на :50051 и бинарь healthcheck (grpc.health.v1).

FROM golang:1.26-alpine AS builder
WORKDIR /src
# сначала только манифесты модуля: слой с зависимостями кешируется, пока go.mod/go.sum не менялись
COPY ledger/go.mod ledger/go.sum ./ledger/
RUN cd ledger && go mod download
COPY ledger/ ./ledger/
WORKDIR /src/ledger
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/ledger ./cmd/ledger \
 && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/healthcheck ./cmd/healthcheck

FROM alpine:latest AS runner
RUN addgroup -S app && adduser -S -G app app
WORKDIR /app
COPY --from=builder /out/ledger /app/ledger
COPY --from=builder /out/healthcheck /app/healthcheck
USER app
EXPOSE 50051
HEALTHCHECK --interval=5s --timeout=3s --start-period=10s --retries=10 CMD ["/app/healthcheck", "-addr", "localhost:50051"]
# exec-форма: процесс получает SIGTERM от docker stop и завершается через graceful shutdown (в логе "ledger stopped").
# Миграции: docker run ... cashapp-ledger -migrate (в compose - command: ["-migrate"]).
ENTRYPOINT ["/app/ledger"]
