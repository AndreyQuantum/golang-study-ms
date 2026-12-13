-- +goose Up
-- Сумма траты строго положительная: так же требует домен (amount must be positive). Прежнее ограничение (amount <> 0)
-- пропускало отрицательные суммы при прямой записи в БД. Имя expenses_amount_check Postgres дал безымянному CHECK из 00002.
ALTER TABLE expenses DROP CONSTRAINT expenses_amount_check;
ALTER TABLE expenses ADD CONSTRAINT expenses_amount_check CHECK (amount > 0);

-- +goose Down
ALTER TABLE expenses DROP CONSTRAINT expenses_amount_check;
ALTER TABLE expenses ADD CONSTRAINT expenses_amount_check CHECK (amount <> 0);
