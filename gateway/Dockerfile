# syntax=docker/dockerfile:1
# Контекст сборки - КОРЕНЬ репозитория: gateway зависит от соседних модулей ledger и auth через replace => ../ledger и ../auth.
# Сборка из корня: docker build -f gateway/Dockerfile -t cashapp-gateway .

FROM golang:1.26-alpine AS builder
WORKDIR /src
# сначала только манифесты модулей: слой с зависимостями кешируется, пока go.mod/go.sum не менялись
COPY ledger/go.mod ledger/go.sum ./ledger/
COPY auth/go.mod auth/go.sum ./auth/
COPY gateway/go.mod gateway/go.sum ./gateway/
RUN cd gateway && go mod download
COPY ledger/ ./ledger/
COPY auth/ ./auth/
COPY gateway/ ./gateway/
WORKDIR /src/gateway
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/gateway .

FROM alpine:latest AS runner
RUN addgroup -S app && adduser -S -G app app
WORKDIR /app
COPY --from=builder /out/gateway /app/gateway
USER app
EXPOSE 8080
# в образе есть wget из busybox: им работает healthcheck (GET /ping)
HEALTHCHECK --interval=10s --timeout=3s --start-period=10s --retries=3 CMD ["wget", "-qO-", "http://localhost:8080/ping"]
# exec-форма: процесс получает SIGTERM от docker stop и завершается через graceful shutdown
ENTRYPOINT ["/app/gateway"]
