# syntax=docker/dockerfile:1
# Контекст сборки - корень репозитория (так же, как у gateway и ledger).
# Сборка из корня: docker build -f auth/Dockerfile -t cashapp-auth .

FROM golang:1.26-alpine AS builder
WORKDIR /src
# сначала только манифесты модуля: слой с зависимостями кешируется, пока go.mod/go.sum не менялись
COPY auth/go.mod auth/go.sum ./auth/
RUN cd auth && go mod download
COPY auth/ ./auth/
WORKDIR /src/auth
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/auth ./cmd/auth

FROM alpine:latest AS runner
RUN addgroup -S app && adduser -S -G app app
WORKDIR /app
COPY --from=builder /out/auth /app/auth
USER app
EXPOSE 50052
# exec-форма: процесс получает SIGTERM от docker stop и завершается через graceful shutdown
ENTRYPOINT ["/app/auth"]
