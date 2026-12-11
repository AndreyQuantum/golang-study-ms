// Package migrations встраивает SQL-миграции goose в бинарь: их применяет ledgerapp.Migrate (internal/app),
// а те же файлы на диске по-прежнему подходят для goose CLI (goose -dir ./ledger/migrations ...).
package migrations

import "embed"

// FS - все миграции каталога (*.sql) в корне файловой системы.
//
//go:embed *.sql
var FS embed.FS
