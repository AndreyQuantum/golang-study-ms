package domain

// ValidateUserID проверяет идентификатор пользователя: он должен быть положительным.
// Сервис вызывает её первой в каждом методе, поэтому данные "ничьего" пользователя (0) не создаются.
func ValidateUserID(userID int64) error {
	if userID <= 0 {
		return &ValidationError{Field: "user_id", Message: "user_id must be positive"}
	}
	return nil
}
