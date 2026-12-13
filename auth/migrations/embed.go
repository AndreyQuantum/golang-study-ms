// Package migrations встраивает SQL-миграции goose сервиса Auth в бинарь (флаг -migrate).
// Версии хранятся в таблице auth_goose_db_version, чтобы не мешать миграциям ledger в той же базе.
package migrations

import "embed"

// FS - файлы миграций (*.sql) в корне.
//
//go:embed *.sql
var FS embed.FS
