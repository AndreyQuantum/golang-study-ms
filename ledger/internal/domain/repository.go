package domain

import (
	"context"
	"time"
)

// Все методы репозиториев принимают userID: каждый пользователь видит и меняет только свои бюджеты и расходы.
// Реализации не проверяют userID на положительность (это делает сервис), они только отбирают данные по нему.

// BudgetRepository - хранилище бюджетов. Описывает то, что нужно бизнес-логике, а не способ хранения.
type BudgetRepository interface {
	// Upsert добавляет бюджет пользователя или обновляет существующий по (userID, category).
	Upsert(ctx context.Context, userID int64, b Budget) error
	// GetByCategory возвращает ErrNotFound, если бюджета у пользователя нет.
	GetByCategory(ctx context.Context, userID int64, category string) (Budget, error)
	// GetByCategoryForUpdate читает бюджет и гарантирует, что он не изменится и что параллельная
	// проверка лимита по той же паре (пользователь, категория) подождёт до конца WithinTx. Вызывать только внутри
	// TxManager.WithinTx. Это не способ хранения, а требование правила "проверка лимита и вставка
	// расхода атомарны" (PostgreSQL: SELECT ... FOR UPDATE; память: уже под mutex транзакции).
	GetByCategoryForUpdate(ctx context.Context, userID int64, category string) (Budget, error)
	// List возвращает бюджеты пользователя по category по возрастанию, не nil.
	List(ctx context.Context, userID int64) ([]Budget, error)
}

// ExpenseRepository - хранилище расходов.
type ExpenseRepository interface {
	// Add сохраняет расход пользователя и присваивает ID. Сумма и дата уже нормализованы сервисом.
	Add(ctx context.Context, userID int64, t Transaction) (Transaction, error)
	// List возвращает расходы пользователя, не nil. Порядок определяет реализация.
	List(ctx context.Context, userID int64) ([]Transaction, error)
	// SumByCategory возвращает сумму расходов пользователя по категории, 0 если расходов нет. Сервис им больше
	// не пользуется (считает за месяц/интервал через SumByCategoryBetween), метод остаётся контрактом и эталоном в тестах.
	SumByCategory(ctx context.Context, userID int64, category string) (Money, error)
	// TotalsByCategory возвращает суммы пользователя по категориям за интервал дат (включительно, дни UTC)
	// по category по возрастанию, не nil. Отчёт сервиса им больше не пользуется (он считает через
	// Categories и SumByCategoryBetween), но метод остаётся контрактом и эталоном в тестах.
	TotalsByCategory(ctx context.Context, userID int64, from, to time.Time) ([]CategoryTotal, error)
	// Categories возвращает различные категории расходов пользователя за интервал дат (включительно, дни UTC),
	// по возрастанию, не nil.
	Categories(ctx context.Context, userID int64, from, to time.Time) ([]string, error)
	// SumByCategoryBetween возвращает сумму расходов пользователя по категории за интервал дат (включительно, дни UTC),
	// 0 если расходов нет.
	SumByCategoryBetween(ctx context.Context, userID int64, category string, from, to time.Time) (Money, error)
}

// RevisionRepository - ревизия данных пользователя. Кеш отчётов кладёт ревизию в ключ, поэтому любая запись,
// меняющая отчёт или бюджеты, должна поднимать ревизию в той же транзакции.
type RevisionRepository interface {
	// Bump увеличивает ревизию пользователя на 1 (первая запись создаёт ревизию 1). Вызывать только внутри
	// TxManager.WithinTx последней операцией записи: блокировка строки ревизии держится до конца транзакции,
	// а так параллельные записи одного пользователя ждут друг друга только на коммите.
	Bump(ctx context.Context, userID int64) error
	// Get возвращает текущую ревизию пользователя, 0 если записей ещё не было.
	Get(ctx context.Context, userID int64) (int64, error)
}

// Repos - набор репозиториев, привязанных к одному контексту хранения (пулу или транзакции).
type Repos struct {
	Budgets   BudgetRepository
	Expenses  ExpenseRepository
	Revisions RevisionRepository
}

// TxManager выполняет группу операций атомарно.
type TxManager interface {
	// WithinTx выполняет fn атомарно: PostgreSQL - одна транзакция БД (READ COMMITTED), память - под общим mutex.
	// repos в fn привязаны к этой транзакции. Ошибка fn откатывает транзакцию и возвращается как есть (errors.Is работает).
	WithinTx(ctx context.Context, fn func(ctx context.Context, repos Repos) error) error
}
