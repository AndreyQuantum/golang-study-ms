// Команда loadbench - нагрузка на gRPC ledger и снятие метрик кеша: помогает ответить, окупается ли кеш отчёта и кеш списка бюджетов.
//
// Что делает: при -seed засевает данные пользователя (бюджеты и траты за период), затем шлёт -n запросов
// (методы report или budgets) в -c параллельных потоках после прогрева, снимает GET /metrics до и после прогона и
// печатает клиентские задержки (среднее, p50, p95, p99 по точной выборке) и по приращению гистограмм
// ledger_cache_* среднее (sum/count) и p50/p95 (оценка по бакетам): чтение ревизии, GET и SET в Redis, расчёт из базы (source),
// а также приращение счётчиков чтений кеша (hit, miss, bypass, error): по ним видно, в каком режиме прошёл прогон.
// Режим задаёт стенд, а не программа: Redis работает и кеш тёплый (путь попадания: ревизия + GET) либо Redis остановлен
// (чистый путь из базы: source). Кеш списка бюджетов по умолчанию выключен: для замера метода budgets ledger запускают
// с LEDGER_CACHE_BUDGETS=on (при выключенном кеше у budgets нет ни гистограмм, ни счётчиков, печатаются только клиентские
// задержки). Перед нагрузкой один раз ждёт готовности ledger не дольше -timeout. Команда воспроизведения - в README.md, раздел Redis, «Измерение».
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/rand"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/ledger"
	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgerclient"
	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"
)

const dateLayout = "2006-01-02"

// Методы нагрузки.
const (
	methodBudgets = "budgets"
	methodReport  = "report"
)

// config - параметры запуска.
type config struct {
	addr        string // адрес gRPC ledger
	metricsAddr string // адрес метрик ledger (host:port или URL)
	userID      int64
	n           int // число измеряемых запросов
	conc        int // параллельность
	warmup      int // число прогревочных запросов (не входят в измерение)
	method      string
	from, to    time.Time // период отчёта и разброс трат при засеве
	seed        bool
	budgets     int           // число бюджетов при засеве
	txs         int           // число трат при засеве
	rpcTimeout  time.Duration // предел одного RPC и ожидания готовности ledger
}

// parseFlags разбирает флаги и проверяет их.
func parseFlags(args []string, out io.Writer) (config, error) {
	fs := flag.NewFlagSet("loadbench", flag.ContinueOnError)
	fs.SetOutput(out)
	var c config
	var from, to string
	fs.StringVar(&c.addr, "addr", "127.0.0.1:50051", "адрес gRPC ledger")
	fs.StringVar(&c.metricsAddr, "metrics", "127.0.0.1:9090", "адрес метрик ledger (host:port или URL)")
	fs.Int64Var(&c.userID, "user", 9001, "id пользователя (для замера - отдельный, засеянный)")
	fs.IntVar(&c.n, "n", 3000, "число измеряемых запросов")
	fs.IntVar(&c.conc, "c", 8, "параллельность")
	fs.IntVar(&c.warmup, "warmup", 200, "число прогревочных запросов до замера")
	fs.StringVar(&c.method, "method", methodReport, "метод: report или budgets (для гистограмм кеша бюджетов ledger запускают с LEDGER_CACHE_BUDGETS=on, иначе только клиентские задержки)")
	fs.StringVar(&from, "from", "2026-01-01", "начало периода отчёта и засева (YYYY-MM-DD)")
	fs.StringVar(&to, "to", "2026-03-31", "конец периода отчёта и засева (YYYY-MM-DD)")
	fs.BoolVar(&c.seed, "seed", false, "засеять данные пользователя и выйти (повторный засев добавляет траты ещё раз)")
	fs.IntVar(&c.budgets, "seed-budgets", 12, "число бюджетов при засеве")
	fs.IntVar(&c.txs, "seed-txs", 2000, "число трат при засеве")
	fs.DurationVar(&c.rpcTimeout, "timeout", 30*time.Second, "предел одного RPC и однократного ожидания готовности ledger перед нагрузкой")
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	if fs.NArg() > 0 {
		return config{}, fmt.Errorf("лишние аргументы: %v", fs.Args())
	}
	var err error
	if c.from, err = time.Parse(dateLayout, from); err != nil {
		return config{}, fmt.Errorf("-from: %w", err)
	}
	if c.to, err = time.Parse(dateLayout, to); err != nil {
		return config{}, fmt.Errorf("-to: %w", err)
	}
	switch {
	case c.to.Before(c.from):
		return config{}, errors.New("-to раньше -from")
	case c.method != methodBudgets && c.method != methodReport:
		return config{}, fmt.Errorf("-method: %q, нужно budgets или report", c.method)
	case c.userID <= 0:
		return config{}, errors.New("-user должен быть положительным")
	case c.n <= 0 || c.conc <= 0 || c.warmup < 0:
		return config{}, errors.New("-n и -c должны быть положительными, -warmup не отрицательным")
	case c.rpcTimeout <= 0:
		return config{}, errors.New("-timeout должен быть положительным")
	case c.budgets <= 0 || c.txs <= 0:
		return config{}, errors.New("-seed-budgets и -seed-txs должны быть положительными")
	}
	return c, nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	cfg, err := parseFlags(os.Args[1:], os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "loadbench:", err)
		os.Exit(2)
	}
	conn, err := dial(cfg.addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "loadbench:", err)
		os.Exit(1)
	}
	defer conn.Close()
	if err := waitReady(ctx, conn, cfg.rpcTimeout); err != nil {
		fmt.Fprintln(os.Stderr, "loadbench:", err)
		os.Exit(1)
	}
	svc := ledgerclient.New(conn)
	if cfg.seed {
		err = seed(ctx, svc, cfg, os.Stdout)
	} else {
		err = measure(ctx, svc, cfg, scrape, os.Stdout)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "loadbench:", err)
		os.Exit(1)
	}
}

// dial создаёт клиента gRPC. Без WaitForReady: готовность ждёт один раз waitReady до нагрузки,
// а при недоступном ledger каждый RPC падает Unavailable сразу, не растягивая прогон.
func dial(addr string) (*grpc.ClientConn, error) {
	return grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
}

// waitReady один раз ждёт, пока соединение станет Ready, но не дольше timeout (0 - без предела, до отмены ctx).
func waitReady(ctx context.Context, conn *grpc.ClientConn, timeout time.Duration) error {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	conn.Connect()
	for {
		st := conn.GetState()
		if st == connectivity.Ready {
			return nil
		}
		if !conn.WaitForStateChange(ctx, st) {
			return fmt.Errorf("ledger %s недоступен (состояние %s): %w", conn.Target(), st, ctx.Err())
		}
	}
}

// withTimeout ограничивает один RPC значением -timeout.
func withTimeout(ctx context.Context, cfg config) (context.Context, context.CancelFunc) {
	if cfg.rpcTimeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, cfg.rpcTimeout)
}

// seed засевает пользователя: бюджеты с огромным лимитом (траты не должны упираться в 409) и траты, равномерно по периоду.
func seed(ctx context.Context, svc ledger.Service, cfg config, out io.Writer) error {
	cats := make([]string, cfg.budgets)
	for i := range cats {
		cats[i] = fmt.Sprintf("category-%02d", i+1)
		rctx, cancel := withTimeout(ctx, cfg)
		err := svc.SetBudget(rctx, cfg.userID, ledger.Budget{Category: cats[i], Limit: 1e9})
		cancel()
		if err != nil {
			return fmt.Errorf("бюджет %s: %w", cats[i], err)
		}
	}
	rng := rand.New(rand.NewSource(1))
	days := int(cfg.to.Sub(cfg.from).Hours()/24) + 1
	var txs []ledger.Transaction
	for i := 0; i < cfg.txs; i++ {
		txs = append(txs, ledger.Transaction{
			Amount:      float64(1+rng.Intn(10000)) / 100,
			Category:    cats[rng.Intn(len(cats))],
			Description: fmt.Sprintf("bench %d", i),
			Date:        cfg.from.AddDate(0, 0, rng.Intn(days)),
		})
	}
	// Импорт принимает не больше MaxImportItems трат за вызов, поэтому идём пачками.
	for lo := 0; lo < len(txs); lo += ledger.MaxImportItems {
		batch := txs[lo:min(lo+ledger.MaxImportItems, len(txs))]
		rctx, cancel := withTimeout(ctx, cfg)
		sum, err := svc.ImportTransactions(rctx, cfg.userID, batch, ledger.DefaultImportWorkers)
		cancel()
		if err != nil {
			return fmt.Errorf("импорт трат: %w", err)
		}
		if sum.Rejected > 0 || sum.Accepted != len(batch) {
			return fmt.Errorf("импорт трат: принято %d из %d, отклонено %d", sum.Accepted, len(batch), sum.Rejected)
		}
	}
	fmt.Fprintf(out, "засеяно: пользователь %d, бюджетов %d, трат %d за %s..%s\n",
		cfg.userID, cfg.budgets, len(txs), cfg.from.Format(dateLayout), cfg.to.Format(dateLayout))
	return nil
}

// call - один запрос выбранного метода.
func call(ctx context.Context, svc ledger.Service, cfg config) error {
	ctx, cancel := withTimeout(ctx, cfg)
	defer cancel()
	if cfg.method == methodReport {
		_, err := svc.GetReportSummary(ctx, cfg.userID, cfg.from, cfg.to)
		return err
	}
	_, err := svc.ListBudgets(ctx, cfg.userID)
	return err
}

// runLoad шлёт n запросов в conc потоках и возвращает задержки успешных запросов и число ошибок.
func runLoad(ctx context.Context, svc ledger.Service, cfg config, n int) ([]time.Duration, int64) {
	var next, errs atomic.Int64
	var mu sync.Mutex
	lat := make([]time.Duration, 0, n)
	var wg sync.WaitGroup
	for w := 0; w < cfg.conc; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			local := make([]time.Duration, 0, n/cfg.conc+1)
			for ctx.Err() == nil && next.Add(1) <= int64(n) {
				start := time.Now()
				if err := call(ctx, svc, cfg); err != nil {
					errs.Add(1)
					continue
				}
				local = append(local, time.Since(start))
			}
			mu.Lock()
			lat = append(lat, local...)
			mu.Unlock()
		}()
	}
	wg.Wait()
	return lat, errs.Load()
}

// measure: прогрев, снимок метрик, прогон, снимок метрик и печать итогов.
func measure(ctx context.Context, svc ledger.Service, cfg config, scrapeFn func(string) (snapshot, error), out io.Writer) error {
	if cfg.warmup > 0 {
		if _, errs := runLoad(ctx, svc, cfg, cfg.warmup); errs == int64(cfg.warmup) {
			return errors.New("прогрев: все запросы завершились ошибкой (ledger недоступен или пользователь не засеян?)")
		}
	}
	before, err := scrapeFn(cfg.metricsAddr)
	if err != nil {
		return err
	}
	start := time.Now()
	lat, errs := runLoad(ctx, svc, cfg, cfg.n)
	elapsed := time.Since(start)
	if err := ctx.Err(); err != nil {
		return err
	}
	after, err := scrapeFn(cfg.metricsAddr)
	if err != nil {
		return err
	}
	if len(lat) == 0 {
		return errors.New("ни один запрос не удался")
	}
	report(out, cfg, lat, errs, elapsed, before, after)
	return nil
}

// ms форматирует секунды в миллисекундах; NaN (нет наблюдений) - прочерк.
func ms(sec float64) string {
	if math.IsNaN(sec) {
		return "-"
	}
	return fmt.Sprintf("%.3f", sec*1000)
}

// report печатает итоги прогона.
func report(out io.Writer, cfg config, lat []time.Duration, errs int64, elapsed time.Duration, before, after snapshot) {
	fmt.Fprintf(out, "метод %s, пользователь %d, запросов %d (успешно %d, ошибок %d), параллельность %d, %.2f c, %.0f запросов/с\n",
		cfg.method, cfg.userID, cfg.n, len(lat), errs, cfg.conc, elapsed.Seconds(), float64(len(lat))/elapsed.Seconds())

	s := sortedCopy(lat)
	var total time.Duration
	for _, d := range s {
		total += d
	}
	fmt.Fprintf(out, "\nклиент (end-to-end), мс: среднее %s, p50 %s, p95 %s, p99 %s\n",
		ms((total / time.Duration(len(s))).Seconds()), ms(percentile(s, 0.5).Seconds()),
		ms(percentile(s, 0.95).Seconds()), ms(percentile(s, 0.99).Seconds()))

	cacheName := cfg.method
	cache := map[string]string{"cache": cacheName}
	counts := map[string]float64{}
	fmt.Fprintf(out, "\nсчётчики чтений кеша за прогон (cache=%s):", cacheName)
	for _, r := range []string{"hit", "miss", "error", "bypass"} {
		l := map[string]string{"cache": cacheName, "result": r}
		counts[r] = after.counter("ledger_cache_reads_total", l) - before.counter("ledger_cache_reads_total", l)
		fmt.Fprintf(out, " %s=%.0f", r, counts[r])
	}
	fmt.Fprintln(out)

	type row struct {
		name   string
		metric string
		labels map[string]string
	}
	rows := []row{
		{"ревизия (PostgreSQL)", "ledger_cache_revision_read_duration_seconds", nil},
		{"GET Redis", "ledger_cache_op_duration_seconds", map[string]string{"cache": cacheName, "op": "get"}},
		{"SET Redis", "ledger_cache_op_duration_seconds", map[string]string{"cache": cacheName, "op": "set"}},
		{"source (расчёт из базы)", "ledger_cache_source_duration_seconds", cache},
	}
	fmt.Fprintf(out, "\nгистограммы ledger за прогон: наблюдений, среднее мс (sum/count), p50 мс, p95 мс (оценка по бакетам)\n")
	hs := map[string]hist{}
	for _, r := range rows {
		h := after.hist(r.metric, r.labels).sub(before.hist(r.metric, r.labels))
		hs[r.name] = h
		fmt.Fprintf(out, "  %-26s %7d  %9s  %9s  %9s\n", r.name, h.count, ms(h.mean()), ms(h.quantile(0.5)), ms(h.quantile(0.95)))
	}
	rev, get := hs["ревизия (PostgreSQL)"], hs["GET Redis"]
	switch {
	case rev.count > 0 && get.count > 0 && counts["hit"] > 0 && counts["error"] == 0:
		fmt.Fprintf(out, "\nпуть попадания: ревизия + GET, среднее %s мс\n", ms(rev.mean()+get.mean()))
	case get.count > 0:
		fmt.Fprintln(out, "\nнет попаданий без ошибок: путь попадания не измерен (GET в гистограмме - только пробы или ошибки)")
	}
	if src := hs["source (расчёт из базы)"]; src.count > 0 {
		fmt.Fprintf(out, "source, среднее %s мс\n", ms(src.mean()))
	}
	if cfg.method == methodBudgets && counts["hit"]+counts["miss"]+counts["error"]+counts["bypass"] == 0 {
		fmt.Fprintln(out, "\nкеш бюджетов выключен (ledger запущен без LEDGER_CACHE_BUDGETS=on): чтения кеша не было, выше только клиентские задержки и source отсутствует; это путь из базы без кеша")
	}
	fmt.Fprintln(out, "\nотношение для решения: среднее(ревизия + GET) из прогона с тёплым кешем / среднее(source) из прогона с остановленным Redis")
}
