package domain

import (
	"bytes"
	"cmp"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
)

// DateLayout - формат даты транзакции в API и CSV.
const DateLayout = "2006-01-02"

// CSVHeader - колонки экспорта транзакций в CSV, в этом порядке.
var CSVHeader = []string{"id", "date", "category", "amount", "description"}

// обязательные колонки импорта, в порядке проверки
var csvRequired = []string{"date", "category", "amount"}

// csvHeaderSynonyms - допустимые названия колонок импорта (после нормализации: нижний регистр, одиночные пробелы).
// Порядок в списке - приоритет: если в файле несколько подходящих колонок (например, "сумма операции" и "сумма платежа"),
// берётся та, что левее в списке.
var csvHeaderSynonyms = map[string][]string{
	"date":        {"date", "дата операции", "дата", "дата платежа"},
	"category":    {"category", "категория"},
	"amount":      {"amount", "сумма операции", "сумма", "сумма платежа"},
	"description": {"description", "описание", "назначение платежа", "комментарий"},
}

// форматы даты в импорте: ISO, DD.MM.YYYY и DD.MM.YYYY с временем (время отбрасывается)
var csvDateLayouts = []string{DateLayout, "02.01.2006", "02.01.2006 15:04", "02.01.2006 15:04:05"}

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

// ParseTransactionsCSV разбирает CSV с транзакциями: собственный экспорт и банковские выписки.
//
// Кодировка: BOM в начале снимается; данные, не являющиеся валидным UTF-8, декодируются как Windows-1251.
// Разделитель (запятая, точка с запятой или табуляция) определяется по первой непустой строке. Первая непустая запись -
// заголовок, колонки ищутся без учёта регистра и лишних пробелов, с русскими синонимами (см. csvHeaderSynonyms);
// обязательные date, category, amount, необязательные description и id (id игнорируется), лишние колонки игнорируются.
// Пустые строки (и строки из одних пустых полей) пропускаются, но номера строк файла сохраняются.
// Значения date, category и amount обрезаются от пробелов, description берётся как есть.
//
// Дата: YYYY-MM-DD, DD.MM.YYYY, DD.MM.YYYY HH:MM[:SS]. Сумма: пробелы и неразрывные пробелы - разделители тысяч,
// десятичная запятая или точка, знак минус, валюта в конце ("руб", "₽", "RUB").
//
// Знак суммы: если в файле есть хотя бы одна отрицательная сумма, это банковская выписка: отрицательные строки -
// расходы (берётся модуль), положительные - доход, они отклоняются ("income row skipped"). Иначе суммы должны быть > 0.
//
// Ошибки файла (пустой файл, нет обязательной колонки, повтор колонки, синтаксис CSV, больше MaxImportItems строк данных)
// возвращаются как *ValidationError с Field "file". Ошибки отдельных строк не прерывают разбор: они возвращаются в errs
// (Index = номер строки файла, Err - *ValidationError), по возрастанию строки. В rows - только строки, прошедшие
// разбор и Validate, по возрастанию строки; rows и errs не nil.
func ParseTransactionsCSV(data []byte) (rows []CSVRow, errs []ImportError, err error) {
	text := decodeCSV(data)
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord = -1 // число полей проверяется по заголовку с понятным текстом ошибки
	r.Comma = detectDelimiter(text)

	rows, errs = []CSVRow{}, []ImportError{}
	var cols map[string]int // каноническое имя колонки -> индекс; nil, пока не прочитан заголовок
	var width, dataRows int
	var parsed []parsedRow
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
		p, verr := parseCSVRecord(rec, width, cols)
		p.line, p.err = line, verr
		parsed = append(parsed, p)
	}
	if cols == nil {
		return nil, nil, fileError("csv file is empty")
	}

	statement := false // есть отрицательная сумма - выписка банка
	for _, p := range parsed {
		if p.err == nil && p.tx.Amount < 0 {
			statement = true
			break
		}
	}
	for _, p := range parsed {
		verr := p.err
		if verr == nil && statement {
			switch {
			case p.tx.Amount > 0:
				verr = &ValidationError{Field: "amount", Message: "income row skipped"}
			default:
				p.tx.Amount = -p.tx.Amount
			}
		}
		if verr == nil {
			if e := p.tx.Validate(); e != nil {
				verr = e
			}
		}
		if verr != nil {
			errs = append(errs, ImportError{Index: p.line, Err: verr})
			continue
		}
		rows = append(rows, CSVRow{Line: p.line, Tx: p.tx})
	}
	// записи читаются по порядку, сортировка - страховка контракта "по возрастанию строки"
	slices.SortStableFunc(errs, func(a, b ImportError) int { return cmp.Compare(a.Index, b.Index) })
	return rows, errs, nil
}

// parsedRow - строка файла после разбора полей, до применения правила знака и Validate.
type parsedRow struct {
	line int
	tx   Transaction
	err  error
}

// decodeCSV снимает BOM и приводит данные к UTF-8: не валидный UTF-8 читается как Windows-1251.
func decodeCSV(data []byte) string {
	data = bytes.TrimPrefix(data, utf8BOM)
	if utf8.Valid(data) {
		return string(data)
	}
	out, err := charmap.Windows1251.NewDecoder().Bytes(data)
	if err != nil { // Windows-1251 в x/text декодирует любые байты; запасной путь на всякий случай
		return strings.ToValidUTF8(string(data), "\uFFFD")
	}
	return string(out)
}

// detectDelimiter выбирает разделитель по первой непустой строке: запятая, точка с запятой или табуляция,
// кого больше вне кавычек; при равенстве (и если их нет) - запятая.
func detectDelimiter(text string) rune {
	text = headerLine(text)
	counts := map[rune]int{}
	inQuotes := false
scan:
	for _, c := range text {
		switch {
		case c == '"':
			inQuotes = !inQuotes
		case inQuotes:
		case c == '\n':
			break scan
		case c == ',' || c == ';' || c == '\t':
			counts[c]++
		}
	}
	best, bestN := ',', counts[',']
	for _, d := range []rune{';', '\t'} {
		if counts[d] > bestN {
			best, bestN = d, counts[d]
		}
	}
	return best
}

// headerLine возвращает начало текста с первой строки, где есть что-то кроме разделителей и пробелов
// (строки вида ",," в начале выгрузок Excel пропускаются, как пустые записи в разборе).
// csvBlankChars - символы, из которых состоят пустые поля и строки-разделители (",,", ";;" после выгрузки Excel).
const csvBlankChars = ",;\t \r\u00a0\ufeff"

func headerLine(text string) string {
	for rest := text; rest != ""; {
		line, next, _ := strings.Cut(rest, "\n")
		if strings.Trim(line, csvBlankChars) != "" {
			return rest
		}
		rest = next
	}
	return ""
}

func isBlankRecord(rec []string) bool {
	for _, f := range rec {
		if strings.Trim(f, csvBlankChars) != "" {
			return false
		}
	}
	return true
}

// normalizeHeader приводит название колонки к нижнему регистру и одиночным пробелам (неразрывные тоже пробелы).
func normalizeHeader(name string) string {
	return strings.ToLower(strings.Join(strings.Fields(name), " "))
}

// parseCSVHeader сопоставляет колонки файла каноническим именам. Одно и то же название дважды - ошибка файла;
// разные синонимы одной колонки - берётся более приоритетный.
func parseCSVHeader(rec []string) (map[string]int, error) {
	names := make(map[string]int, len(rec)) // нормализованное название -> индекс
	for i, name := range rec {
		name = normalizeHeader(name)
		if name == "" {
			continue
		}
		if _, dup := names[name]; dup {
			return nil, fileError("duplicate column %q", name)
		}
		names[name] = i
	}
	cols := make(map[string]int, len(csvHeaderSynonyms))
	for canon, synonyms := range csvHeaderSynonyms {
		for _, s := range synonyms {
			if i, ok := names[s]; ok {
				cols[canon] = i
				break
			}
		}
	}
	for _, name := range csvRequired {
		if _, ok := cols[name]; !ok {
			return nil, fileError("missing required column %q", name)
		}
	}
	return cols, nil
}

// parseCSVRecord собирает транзакцию из записи (знак суммы здесь не проверяется); первая ошибка - *ValidationError.
func parseCSVRecord(rec []string, width int, cols map[string]int) (parsedRow, error) {
	if len(rec) != width {
		return parsedRow{}, &ValidationError{Field: "row",
			Message: fmt.Sprintf("row must have %d fields, got %d", width, len(rec))}
	}
	d, ok := parseCSVDate(rec[cols["date"]])
	if !ok {
		return parsedRow{}, &ValidationError{Field: "date", Message: "date must be in YYYY-MM-DD or DD.MM.YYYY format"}
	}
	amount, ok := parseCSVAmount(rec[cols["amount"]])
	if !ok {
		return parsedRow{}, &ValidationError{Field: "amount", Message: "amount must be a number"}
	}
	tx := Transaction{Amount: amount, Category: strings.TrimSpace(rec[cols["category"]]), Date: d}
	if i, ok := cols["description"]; ok {
		tx.Description = rec[i]
	}
	if tx.Category == "" { // ошибку категории отдаём сразу, до правила знака
		return parsedRow{}, &ValidationError{Field: "category", Message: "category must not be empty"}
	}
	return parsedRow{tx: tx}, nil
}

// parseCSVDate разбирает дату по csvDateLayouts; время суток отбрасывается.
func parseCSVDate(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	for _, layout := range csvDateLayouts {
		if d, err := time.Parse(layout, s); err == nil {
			return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC), true
		}
	}
	return time.Time{}, false
}

// csvCurrencySuffixes - допустимые обозначения валюты в конце суммы (регистр не важен, пробелов к этому моменту нет);
// длинные суффиксы раньше коротких.
var csvCurrencySuffixes = []string{"руб.", "руб", "р.", "₽", "rub", "rur"}

// csvAmountRe - допустимый вид суммы после снятия пробелов и валюты: необязательный знак, цифры и разделители ",.".
var csvAmountRe = regexp.MustCompile(`^[+-]?([0-9][0-9.,]*[0-9]|[0-9]|[.,][0-9]+)$`)

// trimCurrency снимает с конца суммы одно известное обозначение валюты.
func trimCurrency(s string) string {
	low := strings.ToLower(s)
	for _, suf := range csvCurrencySuffixes {
		if strings.HasSuffix(low, suf) {
			return s[:len(s)-len(suf)]
		}
	}
	return s
}

// parseCSVAmount разбирает сумму: пробелы (в том числе неразрывные) убираются, "−" считается минусом, запятая или точка -
// десятичный разделитель (если есть оба, десятичный - правый), известная валюта в конце (руб, руб., р., ₽, RUB, RUR) отбрасывается, любой другой
// текст - не число.
func parseCSVAmount(s string) (float64, bool) {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return -1
		case r == '\u2212': // типографский минус
			return '-'
		}
		return r
	}, s)
	s = trimCurrency(s)
	if !csvAmountRe.MatchString(s) {
		return 0, false
	}
	comma, dot := strings.LastIndexByte(s, ','), strings.LastIndexByte(s, '.')
	switch {
	case comma >= 0 && dot >= 0 && comma > dot: // 1.234,50
		s = strings.ReplaceAll(strings.ReplaceAll(s, ".", ""), ",", ".")
	case comma >= 0 && dot >= 0: // 1,234.50
		s = strings.ReplaceAll(s, ",", "")
	case comma >= 0:
		s = strings.ReplaceAll(s, ",", ".")
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}
