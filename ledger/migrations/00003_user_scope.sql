-- +goose Up
-- Данные принадлежат пользователю. Старые строки получают user_id = 0 ("ничей": сервис такие данные не отдаёт никому,
-- потому что user_id <= 0 отвергается валидацией).
ALTER TABLE budgets ADD COLUMN user_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE expenses ADD COLUMN user_id BIGINT NOT NULL DEFAULT 0;
-- DEFAULT нужен только для заполнения старых строк; дальше INSERT без user_id должен падать на NOT NULL
ALTER TABLE budgets ALTER COLUMN user_id DROP DEFAULT;
ALTER TABLE expenses ALTER COLUMN user_id DROP DEFAULT;

-- уникальность бюджета: категория в пределах пользователя
ALTER TABLE budgets DROP CONSTRAINT budgets_category_key;
ALTER TABLE budgets ADD CONSTRAINT budgets_user_category_key UNIQUE (user_id, category);

-- старый индекс (category, date) покрыт новым (user_id, category, date)
DROP INDEX IF EXISTS expenses_category_date_idx;
CREATE INDEX expenses_user_category_date_idx ON expenses (user_id, category, date);

-- +goose Down
DROP INDEX IF EXISTS expenses_user_category_date_idx;
CREATE INDEX IF NOT EXISTS expenses_category_date_idx ON expenses (category, date);

-- в одну категорию могли попасть бюджеты разных пользователей: оставляем по одному на категорию (с большим id)
DELETE FROM budgets b USING budgets n WHERE b.category = n.category AND b.id < n.id;
ALTER TABLE budgets DROP CONSTRAINT budgets_user_category_key;
ALTER TABLE budgets ADD CONSTRAINT budgets_category_key UNIQUE (category);

ALTER TABLE expenses DROP COLUMN user_id;
ALTER TABLE budgets DROP COLUMN user_id;
