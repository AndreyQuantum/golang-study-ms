package service

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
)

const (
	// defaultHeartbeat - как часто расчёт отчёта сообщает в лог, что он ещё идёт.
	defaultHeartbeat = 400 * time.Millisecond
	// defaultMaxWorkers - сколько категорий считается одновременно: больше запросов, чем соединений в пуле, не нужно.
	defaultMaxWorkers = 8
)

// Option настраивает service.New.
type Option func(*service)

// WithHeartbeatInterval задаёт период heartbeat. d <= 0 игнорируется.
func WithHeartbeatInterval(d time.Duration) Option {
	return func(s *service) {
		if d > 0 {
			s.heartbeat = d
		}
	}
}

// WithLogf задаёт функцию лога. nil игнорируется.
func WithLogf(f func(format string, args ...any)) Option {
	return func(s *service) {
		if f != nil {
			s.logf = f
		}
	}
}

// WithMaxWorkers ограничивает число одновременных запросов отчёта к хранилищу. n < 1 игнорируется.
func WithMaxWorkers(n int) Option {
	return func(s *service) {
		if n >= 1 {
			s.maxWorkers = n
		}
	}
}

// GetReportSummary считает отчёт по категориям за интервал: сначала список категорий с расходами и список бюджетов,
// затем по одной горутине на категорию с расходами (сумма за период), результаты сводятся после sync.WaitGroup.
// Категории отчёта - объединение категорий с расходами и категорий с бюджетом, по имени по возрастанию (порядок байт,
// одинаковый для memory и pg). Лимит бюджета - на календарный месяц, поэтому Budget в отчёте = лимит x число
// месяцев интервала (за один месяц - ровно лимит). У категории с бюджетом заполнены Budget и PercentOfBudget
// (Total/Budget*100, 2 знака), у категории с бюджетом без расходов Total и процент равны 0. Total отчёта - сумма расходов за период.
//
// Каждая горутина пишет только в свой слот sums, общего map нет. Первая ошибка отменяет остальных,
// отмена ctx прерывает расчёт; в обоих случаях метод возвращает ошибку, в которой работает errors.Is
// (context.Canceled, context.DeadlineExceeded). Пока идёт расчёт, раз в heartbeat пишется строка в лог;
// горутина heartbeat гарантированно завершена к возврату из метода.
func (s *service) GetReportSummary(parent context.Context, userID int64, from, to time.Time) (domain.ReportSummary, error) {
	if err := domain.ValidateUserID(userID); err != nil {
		return domain.ReportSummary{}, err
	}
	if err := validateInterval(from, to); err != nil {
		return domain.ReportSummary{}, err
	}
	from, to = dayUTC(from), dayUTC(to)
	fromStr, toStr := from.Format(dateLayout), to.Format(dateLayout)

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer s.startHeartbeat(ctx, fromStr, toStr)()

	// abort логирует причину и оборачивает её: если отменён родитель, возвращается его причина,
	// а не наведённый context.Canceled от derived ctx.
	abort := func(err error) (domain.ReportSummary, error) {
		if perr := parent.Err(); perr != nil {
			err = perr
		}
		s.logf("report: calculation aborted: %v", err)
		return domain.ReportSummary{}, fmt.Errorf("report %s..%s: %w", fromStr, toStr, err)
	}

	cats, err := s.repos.Expenses.Categories(ctx, userID, from, to)
	if err != nil {
		return abort(err)
	}
	budgets, err := s.repos.Budgets.List(ctx, userID)
	if err != nil {
		return abort(err)
	}

	var (
		wg       sync.WaitGroup
		once     sync.Once
		firstErr error
		sums     = make([]domain.Money, len(cats))
		sem      = make(chan struct{}, s.maxWorkers)
	)
	// fail запоминает первую ошибку и отменяет остальных воркеров; firstErr пишется только внутри Once.
	fail := func(err error) {
		once.Do(func() {
			firstErr = err
			cancel()
		})
	}
	for i, c := range cats {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				fail(ctx.Err())
				return
			}
			if err := ctx.Err(); err != nil {
				fail(err)
				return
			}
			m, err := s.repos.Expenses.SumByCategoryBetween(ctx, userID, c, from, to)
			if err != nil {
				fail(err)
				return
			}
			sums[i] = m
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return abort(firstErr)
	}

	return buildReport(fromStr, toStr, cats, sums, budgets, monthsInInterval(from, to)), nil
}

// buildReport сводит суммы категорий с расходами (cats[i] -> sums[i]) и бюджеты в отчёт: объединение категорий
// по имени по возрастанию; у категорий с бюджетом - лимит за интервал (месячный лимит x months, число календарных
// месяцев, которые задевает интервал) и процент трат от него.
func buildReport(from, to string, cats []string, sums []domain.Money, budgets []domain.Budget, months int) domain.ReportSummary {
	spent := make(map[string]domain.Money, len(cats)+len(budgets))
	var total domain.Money
	for i, c := range cats {
		spent[c] = sums[i]
		total += sums[i]
	}
	limits := make(map[string]domain.Money, len(budgets))
	for _, b := range budgets {
		limits[b.Category] = limitForMonths(domain.MoneyFromFloat(b.Limit), months)
		if _, ok := spent[b.Category]; !ok {
			spent[b.Category] = 0
		}
	}

	names := slices.Sorted(maps.Keys(spent))
	report := domain.ReportSummary{
		From:       from,
		To:         to,
		Total:      total.Float(),
		Categories: make([]domain.CategoryTotal, 0, len(names)),
	}
	for _, c := range names {
		ct := domain.CategoryTotal{Category: c, Total: spent[c].Float()}
		if limit, ok := limits[c]; ok {
			budget, percent := limit.Float(), spent[c].PercentOf(limit)
			ct.Budget, ct.PercentOfBudget = &budget, &percent
		}
		report.Categories = append(report.Categories, ct)
	}
	return report
}

// limitForMonths возвращает месячный лимит x months; при переполнении int64 (очень длинный интервал и большой
// лимит) возвращает math.MaxInt64, чтобы бюджет не стал отрицательным.
func limitForMonths(limit domain.Money, months int) domain.Money {
	if months > 0 && limit > math.MaxInt64/domain.Money(months) {
		return math.MaxInt64
	}
	return limit * domain.Money(months)
}

// startHeartbeat запускает горутину, которая раз в s.heartbeat пишет в лог, что расчёт идёт.
// Возвращаемая stop останавливает тикер и ждёт завершения горутины, поэтому после stop она не живёт.
// Горутина читает только ctx, done и свои копии строк дат.
func (s *service) startHeartbeat(ctx context.Context, from, to string) (stop func()) {
	done := make(chan struct{})
	stopped := make(chan struct{})
	ticker := time.NewTicker(s.heartbeat)
	go func() {
		defer close(stopped)
		defer s.logf("report: heartbeat stopped")
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				s.logf("report: calculating %s..%s", from, to)
			case <-done:
				return
			case <-ctx.Done():
				return
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
	}
}
