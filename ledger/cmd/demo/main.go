// Команда demo - демо-программа из ранних ДЗ: показывает CheckValid, загружает бюджеты из JSON (-seed), добавляет
// примеры транзакций (-demo) и печатает бюджеты, транзакции и отчёт (дважды: cache miss, затем cache hit).
// Уровень логов - LOG_LEVEL (debug|info|warn|error); по умолчанию debug, чтобы hit/miss были видны.
// Работает с PostgreSQL и Redis напрямую через ledgerapp.New, без gRPC; сам сервис ledger - команда cmd/ledger.
//
//	go run ./cmd/demo -demo   (по умолчанию загружает budgets.json из текущей папки; -seed "" отключает)
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"os"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/ledger"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/loglevel"
	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgerapp"
)

func main() {
	seed := flag.String("seed", "budgets.json", "path to a JSON file with budgets to load into the database (empty string disables loading)")
	demo := flag.Bool("demo", false, "add sample transactions for the current month")
	user := flag.Int64("user", defaultDemoUserID, "user id, on whose behalf the demo works (default is far from ids of registered users)")
	flag.Parse()
	demoUserID = *user

	// hit/miss кеша пишутся на уровне Debug: демо показывает их по умолчанию, LOG_LEVEL переопределяет уровень.
	level := os.Getenv("LOG_LEVEL")
	if level == "" {
		level = "debug"
	}
	if _, err := loglevel.Apply(level); err != nil {
		log.Fatalf("demo: %v", err)
	}

	fmt.Println("Ledger service started")
	demoCheckValid()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	svc, closeFn, err := ledgerapp.New(ctx)
	if err != nil {
		log.Fatalf("init ledger: %v\ncheck that PostgreSQL and Redis are running, DATABASE_URL / DB_* / REDIS_* are correct and migrations are applied (goose up)", err)
	}
	if err := run(ctx, svc, *seed, *demo); err != nil {
		log.Printf("%v", err)
		if cerr := closeFn(); cerr != nil {
			log.Printf("close ledger: %v", cerr)
		}
		os.Exit(1)
	}
	if err := closeFn(); err != nil {
		log.Printf("close ledger: %v", err)
	}
}

func run(ctx context.Context, svc ledger.Service, seed string, demo bool) error {
	if seed != "" {
		if err := seedBudgets(ctx, svc, seed); err != nil {
			return fmt.Errorf("seed budgets: %w", err)
		}
	}

	if demo {
		runDemo(ctx, svc)
	}

	printBudgets(ctx, svc)
	printTransactions(ctx, svc)
	printReport(ctx, svc)
	return nil
}

func demoCheckValid() {
	fmt.Println("\n== CheckValid: одна функция, разные типы")
	date := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	items := []struct {
		name string
		v    ledger.Validatable
	}{
		{"Transaction (валидная)", ledger.Transaction{Amount: 100, Category: "food", Date: date}},
		{"Transaction (amount = NaN)", ledger.Transaction{Amount: math.NaN(), Category: "food", Date: date}},
		{"Budget (валидный)", ledger.Budget{Category: "food", Limit: 5000}},
		{"Budget (лимит 0)", ledger.Budget{Category: "food", Limit: 0}},
	}
	for _, it := range items {
		if err := ledger.CheckValid(it.v); err != nil {
			fmt.Printf("%-27s -> ошибка: %v\n", it.name, err)
			continue
		}
		fmt.Printf("%-27s -> OK\n", it.name)
	}
	fmt.Println()
}

// defaultDemoUserID - пользователь демо по умолчанию: сервис хранит данные по пользователям, а у демо входа нет.
// Id взят заведомо большим, чтобы демо не затрагивало первых зарегистрированных пользователей стенда (у них id 1, 2, ...).
const defaultDemoUserID int64 = 1000000

// demoUserID - id пользователя, от имени которого работает демо; меняется флагом -user.
var demoUserID = defaultDemoUserID

// seedBudgets читает JSON с бюджетами потоком (os.Open + bufio.Reader, ДЗ 3) и сохраняет их через ledger.LoadBudgets.
func seedBudgets(ctx context.Context, svc ledger.Service, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open budgets file: %w", err)
	}
	defer func() { _ = f.Close() }()

	if err := ledger.LoadBudgets(ctx, svc, demoUserID, bufio.NewReader(f)); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	budgets, err := svc.ListBudgets(ctx, demoUserID)
	if err != nil {
		return fmt.Errorf("list budgets: %w", err)
	}
	fmt.Printf("Загружено бюджетов из %s, в базе всего: %d\n", path, len(budgets))
	return nil
}

func runDemo(ctx context.Context, svc ledger.Service) {
	now := time.Now().UTC()
	day := func(d int) time.Time {
		return time.Date(now.Year(), now.Month(), d, 0, 0, 0, 0, time.UTC)
	}
	steps := []struct {
		title string
		tx    ledger.Transaction
	}{
		{"в пределах лимита", ledger.Transaction{Amount: 450.50, Category: "food", Description: "Продукты", Date: day(1)}},
		{"превышает лимит", ledger.Transaction{Amount: 4800, Category: "food", Description: "Ресторан", Date: day(2)}},
		{"категория без бюджета", ledger.Transaction{Amount: 10000, Category: "health", Description: "Стоматолог", Date: day(3)}},
		{"невалидная (отрицательная сумма)", ledger.Transaction{Amount: -500, Category: "food", Description: "Возврат", Date: day(4)}},
	}
	for _, s := range steps {
		fmt.Printf("\n== Демо: %s\n", s.title)
		addTransaction(ctx, svc, s.tx)
	}
}

func addTransaction(ctx context.Context, svc ledger.Service, tx ledger.Transaction) {
	_, err := svc.AddTransaction(ctx, demoUserID, tx)
	var ve *ledger.ValidationError
	switch {
	case err == nil:
		fmt.Printf("OK: %q (%s, %.2f) добавлена\n", tx.Description, tx.Category, tx.Amount)
	case errors.Is(err, ledger.ErrBudgetExceeded):
		fmt.Printf("ОТКАЗ: %q не добавлена: %v\n", tx.Description, err)
	case errors.As(err, &ve):
		fmt.Printf("ОТКАЗ (валидация): %q не добавлена: %v\n", tx.Description, err)
	default:
		fmt.Printf("ОШИБКА: %q: %v\n", tx.Description, err)
	}
}

func printBudgets(ctx context.Context, svc ledger.Service) {
	budgets, err := svc.ListBudgets(ctx, demoUserID)
	if err != nil {
		log.Printf("list budgets: %v", err)
		return
	}
	fmt.Println("\nБюджеты:")
	for _, b := range budgets {
		fmt.Printf("  %-13s %8.2f\n", b.Category, b.Limit)
	}
}

func printTransactions(ctx context.Context, svc ledger.Service) {
	txs, err := svc.ListTransactions(ctx, demoUserID)
	if err != nil {
		log.Printf("list transactions: %v", err)
		return
	}
	fmt.Println("\nТранзакции:")
	for _, t := range txs {
		fmt.Printf("#%d | %s | %-13s | %8.2f | %s\n",
			t.ID, t.Date.Format("2006-01-02"), t.Category, t.Amount, t.Description)
	}
}

func printReport(ctx context.Context, svc ledger.Service) {
	now := time.Now().UTC()
	from := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 1, -1)

	fmt.Printf("\nОтчет за %s - %s (запрашиваем дважды, смотрите cache miss / cache hit в логе):\n",
		from.Format("2006-01-02"), to.Format("2006-01-02"))
	for range 2 {
		report, err := svc.GetReportSummary(ctx, demoUserID, from, to)
		if err != nil {
			log.Printf("report summary: %v", err)
			return
		}
		fmt.Printf("  итого: %.2f\n", report.Total)
		for _, c := range report.Categories {
			fmt.Printf("  %-13s %8.2f\n", c.Category, c.Total)
		}
	}
}
