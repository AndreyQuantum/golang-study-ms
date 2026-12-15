package main

import (
	"context"
	"errors"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/ledger"
)

// failing - сервис, у которого каждый вызов завершается ошибкой (ledger недоступен).
type failing struct{ ledger.Service }

var errDown = errors.New("down")

func (failing) ListBudgets(context.Context, int64) ([]ledger.Budget, error) { return nil, errDown }

func (failing) GetReportSummary(context.Context, int64, time.Time, time.Time) (ledger.ReportSummary, error) {
	return ledger.ReportSummary{}, errDown
}
