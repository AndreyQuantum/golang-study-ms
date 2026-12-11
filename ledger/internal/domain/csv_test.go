package domain

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func date(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

func TestFormatTransactionsCSV(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   []Transaction
		want string
	}{
		{"empty list - header only", nil, "id,date,category,amount,description\n"},
		{"plain rows keep order", []Transaction{
			{ID: 2, Amount: 450, Category: "еда", Description: "ланч", Date: date(2025, 9, 10)},
			{ID: 1, Amount: 12.5, Category: "такси", Date: date(2025, 9, 1)},
		}, "id,date,category,amount,description\n2,2025-09-10,еда,450,ланч\n1,2025-09-01,такси,12.5,\n"},
		{"amount without extra zeros", []Transaction{
			{ID: 3, Amount: 0.1, Category: "a", Date: date(2025, 1, 2)},
			{ID: 4, Amount: 1e6, Category: "a", Date: date(2025, 1, 2)},
			{ID: 5, Amount: 999999999999.99, Category: "a", Date: date(2025, 1, 2)},
		}, "id,date,category,amount,description\n3,2025-01-02,a,0.1,\n4,2025-01-02,a,1000000,\n5,2025-01-02,a,999999999999.99,\n"},
		{"csv escaping", []Transaction{
			{ID: 7, Amount: 1, Category: "a,b", Description: "сказал \"привет\"\nвторая строка", Date: date(2025, 1, 2)},
		}, "id,date,category,amount,description\n7,2025-01-02,\"a,b\",1,\"сказал \"\"привет\"\"\nвторая строка\"\n"},
		{"date in UTC", []Transaction{
			{ID: 8, Amount: 1, Category: "a", Date: time.Date(2025, 1, 2, 23, 0, 0, 0, time.FixedZone("x", -3*3600))},
		}, "id,date,category,amount,description\n8,2025-01-03,a,1,\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := FormatTransactionsCSV(tt.in)
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(got))
		})
	}
}

func TestParseTransactionsCSV(t *testing.T) {
	t.Parallel()
	tx := func(amount float64, category, desc string, d time.Time) Transaction {
		return Transaction{Amount: amount, Category: category, Description: desc, Date: d}
	}
	tests := []struct {
		name     string
		in       string
		wantRows []CSVRow
		wantErrs map[int]string // номер строки -> текст ошибки
	}{
		{
			name: "export format",
			in:   "id,date,category,amount,description\n2,2025-09-10,еда,450,ланч\n1,2025-09-01,такси,12.5,\n",
			wantRows: []CSVRow{
				{Line: 2, Tx: tx(450, "еда", "ланч", date(2025, 9, 10))},
				{Line: 3, Tx: tx(12.5, "такси", "", date(2025, 9, 1))},
			},
		},
		{
			name:     "bom is ignored",
			in:       "\xEF\xBB\xBFdate,category,amount\n2025-09-10,еда,1\n",
			wantRows: []CSVRow{{Line: 2, Tx: tx(1, "еда", "", date(2025, 9, 10))}},
		},
		{
			name:     "header case and spaces, columns in any order, extra columns ignored",
			in:       " Amount ,CATEGORY, note ,Date,Description\n10.5,еда,x,2025-09-10,ужин\n",
			wantRows: []CSVRow{{Line: 2, Tx: tx(10.5, "еда", "ужин", date(2025, 9, 10))}},
		},
		{
			name:     "id is ignored",
			in:       "id,date,category,amount\n999,2025-09-10,еда,1\nabc,2025-09-11,еда,2\n",
			wantRows: []CSVRow{{Line: 2, Tx: tx(1, "еда", "", date(2025, 9, 10))}, {Line: 3, Tx: tx(2, "еда", "", date(2025, 9, 11))}},
		},
		{
			name: "empty lines are skipped but counted",
			in:   "date,category,amount\n\n2025-09-10,еда,1\n   \n,,\n\n2025-09-11,еда,2\n\n",
			wantRows: []CSVRow{
				{Line: 3, Tx: tx(1, "еда", "", date(2025, 9, 10))},
				{Line: 7, Tx: tx(2, "еда", "", date(2025, 9, 11))},
			},
		},
		{
			name:     "crlf line endings and spaces around values",
			in:       "date,category,amount,description\r\n 2025-09-10 , еда , 1 , с пробелами \r\n",
			wantRows: []CSVRow{{Line: 2, Tx: tx(1, "еда", " с пробелами ", date(2025, 9, 10))}},
		},
		{
			name: "multiline quoted field keeps file line numbers",
			in:   "date,category,amount,description\n2025-09-10,еда,1,\"две\nстроки\"\n2025-09-11,еда,-1,\n",
			wantRows: []CSVRow{
				{Line: 2, Tx: tx(1, "еда", "две\nстроки", date(2025, 9, 10))},
			},
			wantErrs: map[int]string{4: "amount must be positive"},
		},
		{
			name: "row errors by file line",
			in: "date,category,amount\n" +
				"10.09.2025,еда,1\n" + // 2
				"2025-09-10,еда,abc\n" + // 3
				"2025-09-10,еда,12,5\n" + // 4: лишнее поле
				"2025-09-10,,1\n" + // 5
				"2025-09-10,еда,0\n" + // 6
				"2025-09-10,еда,1e13\n" + // 7
				"2025-09-10,еда\n" + // 8: не хватает поля
				",еда,1\n" + // 9
				"2025-02-30,еда,1\n" + // 10
				"2025-09-10,еда,\n" + // 11
				"2025-09-10,еда,2\n", // 12
			wantRows: []CSVRow{{Line: 12, Tx: tx(2, "еда", "", date(2025, 9, 10))}},
			wantErrs: map[int]string{
				2:  "date must be in YYYY-MM-DD format",
				3:  "amount must be a number",
				4:  "row must have 3 fields, got 4",
				5:  "category must not be empty",
				6:  "amount must be positive",
				7:  "amount must be between 0.01 and 999999999999.99",
				8:  "row must have 3 fields, got 2",
				9:  "date must be in YYYY-MM-DD format",
				10: "date must be in YYYY-MM-DD format",
				11: "amount must be a number",
			},
		},
		{
			name:     "date error wins over amount error",
			in:       "date,category,amount\nbad,еда,abc\n",
			wantErrs: map[int]string{2: "date must be in YYYY-MM-DD format"},
		},
		{
			name: "header only",
			in:   "date,category,amount\n",
		},
		{
			name: "header without trailing newline and leading blank lines",
			in:   "\n\ndate,category,amount\n2025-09-10,еда,1",
			wantRows: []CSVRow{
				{Line: 4, Tx: tx(1, "еда", "", date(2025, 9, 10))},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rows, errs, err := ParseTransactionsCSV([]byte(tt.in))
			require.NoError(t, err)
			if tt.wantRows == nil {
				tt.wantRows = []CSVRow{}
			}
			assert.Equal(t, tt.wantRows, rows)

			got := map[int]string{}
			prev := 0
			for _, e := range errs {
				assert.Greater(t, e.Index, prev, "ошибки отсортированы по строке")
				prev = e.Index
				var ve *ValidationError
				require.True(t, errors.As(e, &ve), "строковая ошибка - *ValidationError: %v", e)
				got[e.Index] = e.Err.Error()
			}
			if tt.wantErrs == nil {
				tt.wantErrs = map[int]string{}
			}
			assert.Equal(t, tt.wantErrs, got)
		})
	}
}

func TestParseTransactionsCSVFileErrors(t *testing.T) {
	t.Parallel()
	rows := func(n int) string {
		var b strings.Builder
		b.WriteString("date,category,amount\n")
		for i := range n {
			fmt.Fprintf(&b, "2025-09-10,c%d,1\n", i)
		}
		return b.String()
	}
	tests := []struct {
		name    string
		in      string
		wantMsg string
	}{
		{"empty", "", "csv file is empty"},
		{"only bom", "\xEF\xBB\xBF", "csv file is empty"},
		{"only blank lines", "\n\n  \n", "csv file is empty"},
		{"no header - data first", "2025-09-10,еда,1\n", `missing required column "date"`},
		{"missing amount", "date,category,description\n2025-09-10,еда,x\n", `missing required column "amount"`},
		{"missing category", "Date,Amount\n", `missing required column "category"`},
		{"duplicate column", "date,category,amount,Amount\n", `duplicate column "amount"`},
		{"too many rows", rows(MaxImportItems + 1), "too many rows: at most 1000 per file"},
		{"broken quotes", "date,category,amount\n2025-09-10,\"еда,1\n", "invalid csv"},
		{"bare quote", "date,category,amount\n2025-09-10,е\"да,1\n", "invalid csv"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := ParseTransactionsCSV([]byte(tt.in))
			var ve *ValidationError
			require.ErrorAs(t, err, &ve)
			assert.Equal(t, "file", ve.Field)
			assert.Contains(t, ve.Message, tt.wantMsg)
		})
	}

	t.Run("exactly the limit is fine, blank lines do not count", func(t *testing.T) {
		t.Parallel()
		got, errs, err := ParseTransactionsCSV([]byte(rows(MaxImportItems) + "\n\n\n"))
		require.NoError(t, err)
		assert.Len(t, got, MaxImportItems)
		assert.Empty(t, errs)
	})

	t.Run("rejected rows count toward the limit", func(t *testing.T) {
		t.Parallel()
		_, _, err := ParseTransactionsCSV([]byte(rows(MaxImportItems) + "bad,x,1\n"))
		var ve *ValidationError
		require.ErrorAs(t, err, &ve)
		assert.Equal(t, "file", ve.Field)
	})
}

func TestCSVRoundTrip(t *testing.T) {
	t.Parallel()
	in := []Transaction{
		{ID: 3, Amount: 0.1, Category: "еда", Description: "a,\"b\"\nc", Date: date(2025, 9, 10)},
		{ID: 2, Amount: 450, Category: "такси", Date: date(2025, 9, 1)},
		{ID: 1, Amount: 999999999999.99, Category: "x", Description: "  ", Date: date(2024, 2, 29)},
	}
	raw, err := FormatTransactionsCSV(in)
	require.NoError(t, err)
	rows, errs, err := ParseTransactionsCSV(raw)
	require.NoError(t, err)
	require.Empty(t, errs)
	require.Len(t, rows, len(in))
	for i, r := range rows {
		want := in[i]
		want.ID = 0
		assert.Equal(t, want, r.Tx)
	}
}
