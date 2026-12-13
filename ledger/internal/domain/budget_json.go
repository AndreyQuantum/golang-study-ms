package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// ParseBudgets читает список бюджетов из JSON и проверяет каждый из них.
func ParseBudgets(rd io.Reader) ([]Budget, error) {
	dec := json.NewDecoder(rd)
	dec.DisallowUnknownFields()

	var budgets []Budget
	if err := dec.Decode(&budgets); err != nil {
		return nil, fmt.Errorf("parse budgets json: %w", err)
	}
	if budgets == nil {
		return nil, fmt.Errorf("parse budgets json: expected an array of budgets, got null")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse budgets json: unexpected data after the array")
	}
	for i, b := range budgets {
		if err := b.Validate(); err != nil {
			return nil, fmt.Errorf("budget #%d: %w", i, err)
		}
	}
	return budgets, nil
}
