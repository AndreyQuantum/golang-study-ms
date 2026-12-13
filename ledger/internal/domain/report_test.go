package domain

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ptr(v float64) *float64 { return &v }

func TestCategoryTotalJSON(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   CategoryTotal
		want string
	}{
		{"without budget", CategoryTotal{Category: "такси", Total: 10}, `{"category":"такси","total":10}`},
		{"with budget", CategoryTotal{Category: "еда", Total: 450, Budget: ptr(500), PercentOfBudget: ptr(90)},
			`{"category":"еда","total":450,"budget":500,"percent_of_budget":90}`},
		{"budget without expenses keeps zero percent", CategoryTotal{Category: "кино", Total: 0, Budget: ptr(100), PercentOfBudget: ptr(0)},
			`{"category":"кино","total":0,"budget":100,"percent_of_budget":0}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			raw, err := json.Marshal(tt.in)
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(raw))

			var back CategoryTotal
			require.NoError(t, json.Unmarshal(raw, &back))
			assert.Equal(t, tt.in, back, "отчёт из кеша (JSON) совпадает с исходным")
		})
	}
}
