-- +goose Up
-- Ревизия данных пользователя: счётчик, который растёт в той же транзакции, что и запись бюджета или расхода.
-- Кеш отчётов кладёт ревизию в ключ, поэтому после записи все реплики сразу читают другой ключ и сброс кеша не нужен.
-- Нет строки - ревизия 0 (пользователь ещё ничего не записывал).
CREATE TABLE user_revisions (
    user_id  BIGINT PRIMARY KEY,
    revision BIGINT NOT NULL CHECK (revision > 0)
);

-- +goose Down
DROP TABLE user_revisions;
