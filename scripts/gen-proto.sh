#!/usr/bin/env bash
# Генерация Go-кода из proto/*/v1/*.proto (контракты лежат в корне репозитория, как требует ДЗ 12).
#
# По умолчанию protoc ставить не нужно: скрипт запускает контейнер golang:1.26, ставит в нём protobuf-compiler
# (protoc 3.21.12) и плагины protoc-gen-go v1.36.12 и protoc-gen-go-grpc v1.6.2 (версии из заголовков *.pb.go).
# Сгенерированный код остаётся в ledger/api/ledgerv1 и auth/api/authv1 (go_package в .proto не менялся).
#
#   scripts/gen-proto.sh                 # через docker
#   GEN_PROTO_LOCAL=1 scripts/gen-proto.sh   # protoc и плагины из PATH (protoc 3.21.12, плагины тех же версий)
set -euo pipefail

PROTOC_GEN_GO_VERSION="${PROTOC_GEN_GO_VERSION:-v1.36.12}"
PROTOC_GEN_GO_GRPC_VERSION="${PROTOC_GEN_GO_GRPC_VERSION:-v1.6.2}"
GO_IMAGE="${GO_IMAGE:-golang:1.26}"
MODULE_PREFIX="github.com/AndreyQuantum/golang-study-ms"

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# на Windows (Git Bash) docker ждёт путь в виде C:/...
if command -v cygpath >/dev/null 2>&1; then hostroot="$(cygpath -m "$root")"; else hostroot="$root"; fi

generate() {
	cd "$root"
	protoc -I proto \
		--go_out=ledger --go_opt=module="$MODULE_PREFIX/ledger" \
		--go-grpc_out=ledger --go-grpc_opt=module="$MODULE_PREFIX/ledger" \
		proto/ledger/v1/ledger.proto
	protoc -I proto \
		--go_out=auth --go_opt=module="$MODULE_PREFIX/auth" \
		--go-grpc_out=auth --go-grpc_opt=module="$MODULE_PREFIX/auth" \
		proto/auth/v1/auth.proto
}

if [ "${1:-}" = "--inner" ]; then
	# внутри контейнера: ставим protoc и плагины, затем генерируем
	export DEBIAN_FRONTEND=noninteractive
	apt-get update -qq
	apt-get install -y -qq protobuf-compiler >/dev/null
	GOBIN=/usr/local/bin go install "google.golang.org/protobuf/cmd/protoc-gen-go@${PROTOC_GEN_GO_VERSION}"
	GOBIN=/usr/local/bin go install "google.golang.org/grpc/cmd/protoc-gen-go-grpc@${PROTOC_GEN_GO_GRPC_VERSION}"
	generate
	# контейнер работает от root: возвращаем сгенерированные файлы владельцу репозитория (важно на Linux-хосте)
	chown -R --reference=/src/proto ledger/api auth/api 2>/dev/null || true
	exit 0
fi

if [ "${GEN_PROTO_LOCAL:-}" = "1" ]; then
	generate
	exit 0
fi

# MSYS_NO_PATHCONV: Git Bash на Windows не должен переписывать пути /src и /cache в аргументах docker
export MSYS_NO_PATHCONV=1
docker run --rm \
	-v "$hostroot:/src" -w /src \
	-v cashapp-gen-proto-gomod:/go/pkg/mod \
	-e PROTOC_GEN_GO_VERSION -e PROTOC_GEN_GO_GRPC_VERSION \
	"$GO_IMAGE" bash scripts/gen-proto.sh --inner
