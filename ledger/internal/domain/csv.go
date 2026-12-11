package domain

import (
	"bytes"
	"cmp"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
)

// DateLayout - формат даты транзакции в API и CSV.
const DateLayout = "2006-01-02"

// CSVHeader - колонки экспорта транзакций в CSV, в этом порядке.
var CSVHeader = []string{"id", "date", "category", "amount", "description"}

// обязательные колонки импорта, в порядке проверки
var csvRequired = []string{"date", "category", "amount"}

var utf8BOM = []byte("\xEF\xBB\xBF")

// CSVRow - транзакция, разобранная из строки CSV. Line - номер строки файла, где начинается запись
// (заголовок в обычном файле - строка 1, первая строка данных - 2).
type CSVRow struct {
	Line int
	Tx   Transaction
}

// FormatTransactionsCSV пишет транзакции в CSV в переданном порядке: заголовок id,date,category,amount,description,
// date в формате YYYY-MM-DD (UTC), amount с точкой и без лишних нулей. Экранирование - стандартное encoding/csv.
func FormatTransactionsCSV(txs []Transaction) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	if err := w.Write(CSVHeader); err != nil {
		return nil, fmt.Errorf("write csv header: %w", err)
	}
	for _, t := range txs {
		rec := []string{
			strconv.Itoa(t.ID),
			t.Date.UTC().Format(DateLayout),
			t.Category,
			strconv.FormatFloat(t.Amount, 'f', -1, 64),
			t.Description,
		}
		if err := w.Write(rec); err != nil {
			return nil, fmt.Errorf("write csv row for transaction %d: %w", t.ID, err)
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, fmt.Errorf("flush csv: %w", err)
	}
	return buf.Bytes(), nil
}

func fileError(format string, args ...any) *ValidationError {
	return &ValidationError{Field: "file", Message: fmt.Sprintf(format, args...)}
}

// ParseTransactionsCSV разбирает CSV с транзакциями.
//
// Правила: BOM в начале игнорируется; первая непустая запись - заголовок, колонки ищутся по имени без учёта регистра
// и пробелов вокруг; обязательные date, category, amount, необязательные description и id (id игнорируется), лишние
// колонки игнорируются. Пустые строки (и строки из одних пустых полей) пропускаются, но номера строк файла сохраняются.
// Значения date, category и amount обрезаются от пробелов, description берётся как есть.
//
// Ошибки файла (пустой файл, нет обязательной колонки, повтор колонки, синтаксис CSV, больше MaxImportItems строк данных)
// возвращаются как *ValidationError с Field "file". Ошибки отдельных строк не прерывают разбор: они возвращаются в errs
// (Index = номер строки файла, Err - *ValidationError), по возрастанию строки. В rows - только строки, прошедшие
// разбор и Validate, по возрастанию строки; rows и errs не nil.
func ParseTransactionsCSV(data []byte) (rows []CSVRow, errs []ImportError, err error) {
	r := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(data, utf8BOM)))
	r.FieldsPerRecord = -1 // число полей проверяется по заголовку с понятным текстом ошибки

	rows, errs = []CSVRow{}, []ImportError{}
	var cols map[string]int // имя колонки -> индекс; nil, пока не прочитан заголовок
	var width, dataRows int
	for {
		rec, rerr := r.Read()
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return nil, nil, fileError("invalid csv: %v", rerr)
		}
		if isBlankRecord(rec) {
			continue
		}
		line, _ := r.FieldPos(0)

		if cols == nil {
			if cols, err = parseCSVHeader(rec); err != nil {
				return nil, nil, err
			}
			width = len(rec)
			continue
		}

		dataRows++
		if dataRows > MaxImportItems {
			return nil, nil, fileError("too many rows: at most %d per file", MaxImportItems)
		}
		tx, verr := parseCSVRecord(rec, width, cols)
		if verr != nil {
			errs = append(errs, ImportError{Index: line, Err: verr})
			continue
		}
		rows = append(rows, CSVRow{Line: line, Tx: tx})
	}
	if cols == nil {
		return nil, nil, fileError("csv file is empty")
	}
	// csv.Reader читает строки по порядку, сортировка - страховка контракта "по возрастанию строки"
	slices.SortStableFunc(errs, func(a, b ImportError) int { return cmp.Compare(a.Index, b.Index) })
	return rows, errs, nil
}

func isBlankRecord(rec []string) bool {
	for _, f := range rec {
		if strings.TrimSpace(f) != "" {
			return false
		}
	}
	return true
}

func parseCSVHeader(rec []string) (map[string]int, error) {
	cols := make(map[string]int, len(rec))
	for i, name := range rec {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" {
			continue
		}
		if _, dup := cols[name]; dup {
			return nil, fileError("duplicate column %q", name)
		}
		cols[name] = i
	}
	for _, name := range csvRequired {
		if _, ok := cols[name]; !ok {
			return nil, fileError("missing required column %q", name)
		}
	}
	return cols, nil
}

// parseCSVRecord собирает транзакцию из записи; первая ошибка - *ValidationError с текстом, как у валидации.
func parseCSVRecord(rec []string, width int, cols map[string]int) (Transaction, error) {
	if len(rec) != width {
		return Transaction{}, &ValidationError{Field: "row",
			Message: fmt.Sprintf("row must have %d fields, got %d", width, len(rec))}
	}
	d, err := time.Parse(DateLayout, strings.TrimSpace(rec[cols["date"]]))
	if err != nil {
		return Transaction{}, &ValidationError{Field: "date", Message: "date must be in YYYY-MM-DD format"}
	}
	amount, err := strconv.ParseFloat(strings.TrimSpace(rec[cols["amount"]]), 64)
	if err != nil {
		return Transaction{}, &ValidationError{Field: "amount", Message: "amount must be a number"}
	}
	tx := Transaction{Amount: amount, Category: strings.TrimSpace(rec[cols["category"]]), Date: d}
	if i, ok := cols["description"]; ok {
		tx.Description = rec[i]
	}
	if err := tx.Validate(); err != nil {
		return Transaction{}, err
	}
	return tx, nil
}
