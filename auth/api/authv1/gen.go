// Package authv1 - gRPC-контракт сервиса Auth (auth.v1.AuthService): auth.proto и сгенерированный по нему код.
// Пересборка из каталога auth: go generate ./api/authv1 (нужны protoc, protoc-gen-go и protoc-gen-go-grpc в PATH).
package authv1

//go:generate protoc --proto_path=. --go_out=. --go_opt=paths=source_relative --go-grpc_out=. --go-grpc_opt=paths=source_relative auth.proto
