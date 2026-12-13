// Package ledgertest - сервис ledger на репозиториях в памяти для тестов и демо без БД.
//
// Пакет не знает про PostgreSQL, Redis и goose: тесты gateway подключают его, не затягивая драйверы БД
// в транзитивные зависимости (это проверяет gateway/arch_test.go).
package ledgertest

import (
	"github.com/AndreyQuantum/golang-study-ms/ledger"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/repository/memory"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/service"
)

// NewInMemory собирает сервис на репозиториях в памяти, без кеша. Каждый вызов даёт независимое хранилище.
func NewInMemory() ledger.Service {
	st := memory.New()
	return service.New(st.Repos(), st)
}
