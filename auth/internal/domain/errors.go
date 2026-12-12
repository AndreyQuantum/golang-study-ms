package domain

import "errors"

// ValidationError - ошибка входных данных: Field - имя поля, Message - текст для клиента.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	return e.Message
}

var (
	// ErrUserExists - пользователь с таким email уже зарегистрирован.
	ErrUserExists = errors.New("user already exists")
	// ErrInvalidCredentials - неизвестный email или неверный пароль (снаружи их не различаем).
	ErrInvalidCredentials = errors.New("invalid email or password")
	// ErrNotFound - запись не найдена в хранилище.
	ErrNotFound = errors.New("not found")
	// ErrInvalidToken - токен не прошёл проверку (подпись, алгоритм, срок, issuer, формат).
	ErrInvalidToken = errors.New("invalid token")
)
