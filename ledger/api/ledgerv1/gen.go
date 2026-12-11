// Package ledgerv1 - gRPC-контракт сервиса Ledger (ledger.v1.LedgerService): ledger.proto и сгенерированный по нему код.
// Пересборка из каталога ledger: go generate ./api/ledgerv1 (нужны protoc, protoc-gen-go и protoc-gen-go-grpc в PATH).
package ledgerv1

//go:generate protoc --proto_path=. --go_out=. --go_opt=paths=source_relative --go-grpc_out=. --go-grpc_opt=paths=source_relative ledger.proto
