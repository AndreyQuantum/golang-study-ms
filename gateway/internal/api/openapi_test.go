package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	apispec "github.com/AndreyQuantum/golang-study-ms/gateway/api"
)

type specResponse struct {
	Ref     string                    `yaml:"$ref"`
	Content map[string]specMediaType  `yaml:"content"`
	Headers map[string]map[string]any `yaml:"headers"`
}

type specMediaType struct {
	Example  any                       `yaml:"example"`
	Examples map[string]map[string]any `yaml:"examples"`
}

type specOperation struct {
	Security  *[]map[string][]string  `yaml:"security"`
	Responses map[string]specResponse `yaml:"responses"`
}

type spec struct {
	Paths      map[string]map[string]specOperation `yaml:"paths"`
	Components struct {
		Responses map[string]specResponse `yaml:"responses"`
	} `yaml:"components"`
}

func loadSpec(t *testing.T) spec {
	t.Helper()
	var s spec
	require.NoError(t, yaml.Unmarshal(apispec.OpenAPISpec, &s))
	require.NotEmpty(t, s.Paths)
	return s
}

// resolve подставляет $ref из components/responses.
func (s spec) resolve(t *testing.T, r specResponse) specResponse {
	t.Helper()
	if r.Ref == "" {
		return r
	}
	name := strings.TrimPrefix(r.Ref, "#/components/responses/")
	got, ok := s.Components.Responses[name]
	require.True(t, ok, "нет компонента %s", r.Ref)
	return got
}

// errorTexts - все тексты "error" из примеров ответа.
func errorTexts(r specResponse) []string {
	var out []string
	add := func(v any) {
		if m, ok := v.(map[string]any); ok {
			if e, ok := m["error"].(string); ok {
				out = append(out, e)
			}
		}
	}
	for _, mt := range r.Content {
		add(mt.Example)
		for _, ex := range mt.Examples {
			add(ex["value"])
		}
	}
	return out
}

// Каждый маршрут роутера (с WithAuth) описан в спецификации и наоборот; /swagger (редирект на /swagger/) и статика /swagger/{file} не описываются.
func TestOpenAPIPathsMatchRouter(t *testing.T) {
	s := loadSpec(t)
	documented := map[string]bool{}
	for path, ops := range s.Paths {
		for method := range ops {
			documented[strings.ToUpper(method)+" "+path] = true
		}
	}
	routes := routeSet(t, newAuthRouter(&fakeService{}, &fakeAuthClient{}))
	delete(routes, "GET /") // редирект на /swagger/
	delete(routes, "GET /swagger")
	delete(routes, "GET /swagger/{file}") // встроенная статика Swagger UI
	assert.Equal(t, routes, documented)
}

// Публичность в спецификации совпадает с фактической: security: [] только у публичных, у остальных есть 401.
func TestOpenAPISecurityMatchesRouter(t *testing.T) {
	public := map[string]bool{
		"GET /ping": true, "GET /ready": true, "GET /swagger/": true, "GET /swagger/openapi.yaml": true,
		"POST /api/auth/register": true, "POST /api/auth/login": true,
	}
	s := loadSpec(t)
	for path, ops := range s.Paths {
		for method, op := range ops {
			key := strings.ToUpper(method) + " " + path
			isPublic := op.Security != nil && len(*op.Security) == 0
			assert.Equal(t, public[key], isPublic, "%s: security", key)
			if !public[key] {
				r, ok := op.Responses["401"]
				if assert.True(t, ok, "%s: нет ответа 401", key) {
					assert.Equal(t, []string{"missing or invalid token"}, errorTexts(s.resolve(t, r)), key)
				}
				// защищённые маршруты обслуживает ledger за gRPC: его недоступность - 503
				r, ok = op.Responses["503"]
				if assert.True(t, ok, "%s: нет ответа 503", key) {
					assert.Equal(t, []string{"ledger service unavailable"}, errorTexts(s.resolve(t, r)), key)
				}
			}
		}
	}
	unauthorized := s.Components.Responses["Unauthorized"]
	assert.Contains(t, unauthorized.Headers, "WWW-Authenticate")
}

// Тексты ошибок в примерах спецификации - те, что gateway реально отдаёт.
func TestOpenAPIErrorExamplesMatchBehavior(t *testing.T) {
	s := loadSpec(t)
	tests := []struct {
		key, status string
		want        []string // каждый текст должен быть среди примеров
	}{
		{"POST /api/auth/register", "400", []string{"email is invalid", "password must be at least 8 characters"}},
		{"POST /api/auth/register", "409", []string{"user already exists"}},
		{"POST /api/auth/register", "503", []string{"auth service unavailable"}},
		{"POST /api/auth/register", "504", []string{"request timeout"}},
		{"POST /api/auth/login", "401", []string{"invalid email or password"}},
		{"POST /api/auth/login", "503", []string{"auth service unavailable"}},
		{"POST /api/auth/login", "504", []string{"request timeout"}},
		{"POST /api/transactions/import", "400", []string{
			"request body must not be empty", "request body too large", "csv file is empty",
			`missing required column "amount"`, "too many rows: at most 1000 per file", workersMessage}},
		{"POST /api/transactions/import", "504", []string{"request timeout"}},
		{"POST /api/transactions/bulk", "400", []string{workersMessage, errBulkNotArray.Error(), tooManyMessage}},
		{"GET /api/reports/summary", "400", []string{"from query parameter is required", "to must be in YYYY-MM-DD format", "from must not be after to"}},
	}
	for _, tt := range tests {
		t.Run(tt.key+" "+tt.status, func(t *testing.T) {
			method, path, _ := strings.Cut(tt.key, " ")
			op, ok := s.Paths[path][strings.ToLower(method)]
			require.True(t, ok)
			r, ok := op.Responses[tt.status]
			require.True(t, ok, "нет ответа %s", tt.status)
			got := errorTexts(s.resolve(t, r))
			for _, want := range tt.want {
				assert.Contains(t, got, want)
			}
		})
	}
}

// Примеры успешных ответов из спецификации разбираются в DTO gateway без неизвестных полей.
func TestOpenAPISuccessExamplesFitDTO(t *testing.T) {
	s := loadSpec(t)
	tests := []struct {
		key, status string
		dst         func() any
	}{
		{"POST /api/auth/register", "201", func() any { return &UserResponse{} }},
		{"POST /api/auth/login", "200", func() any { return &TokenResponse{} }},
		{"POST /api/transactions/import", "200", func() any { return &CSVImportResponse{} }},
		{"POST /api/transactions/import", "504", func() any { return &CSVImportTimeoutResponse{} }},
		{"GET /api/reports/summary", "200", func() any { return &ReportSummaryResponse{} }},
	}
	for _, tt := range tests {
		t.Run(tt.key+" "+tt.status, func(t *testing.T) {
			method, path, _ := strings.Cut(tt.key, " ")
			r := s.resolve(t, s.Paths[path][strings.ToLower(method)].Responses[tt.status])
			mt, ok := r.Content["application/json"]
			require.True(t, ok)
			raw, err := json.Marshal(mt.Example)
			require.NoError(t, err)
			dec := json.NewDecoder(strings.NewReader(string(raw)))
			dec.DisallowUnknownFields()
			require.NoError(t, dec.Decode(tt.dst()), string(raw))
		})
	}
}
