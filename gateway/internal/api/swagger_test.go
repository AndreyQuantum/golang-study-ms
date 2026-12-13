package api

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apispec "github.com/AndreyQuantum/golang-study-ms/gateway/api"
)

func TestSwaggerRoutes(t *testing.T) {
	t.Run("spec", func(t *testing.T) {
		rec := do(t, &fakeService{}, http.MethodGet, "/swagger/openapi.yaml", "")
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Equal(t, "application/yaml; charset=utf-8", rec.Header().Get("Content-Type"))
		assert.Equal(t, string(apispec.OpenAPISpec), rec.Body.String())
	})

	t.Run("ui", func(t *testing.T) {
		rec := do(t, &fakeService{}, http.MethodGet, "/swagger/", "")
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Equal(t, "text/html; charset=utf-8", rec.Header().Get("Content-Type"))
		body := rec.Body.String()
		assert.Contains(t, body, `<div id="swagger-ui"></div>`)
		assert.Contains(t, body, `href="./swagger-ui.css"`)
		assert.Contains(t, body, `src="./swagger-ui-bundle.js"`)
		assert.NotContains(t, body, "http://")
		assert.NotContains(t, body, "https://", "страница не должна ссылаться на внешние ресурсы (CDN)")
		assert.Contains(t, body, `url: "./openapi.yaml"`)
		assert.NotContains(t, body, "standalone-preset", "неиспользуемый preset не подключается")
	})

	t.Run("static", func(t *testing.T) {
		for name, wantType := range map[string]string{
			"swagger-ui.css":                   "text/css",
			"swagger-ui-bundle.js":             "text/javascript",
			"swagger-ui-bundle.js.LICENSE.txt": "text/plain",
			"favicon-32x32.png":                "image/png",
		} {
			rec := do(t, &fakeService{}, http.MethodGet, "/swagger/"+name, "")
			require.Equal(t, http.StatusOK, rec.Code, name)
			assert.Contains(t, rec.Header().Get("Content-Type"), wantType, name)
			assert.NotEmpty(t, rec.Body.Bytes(), name)
			assert.Equal(t, "public, max-age=3600", rec.Header().Get("Cache-Control"), name)
		}
	})

	t.Run("redirect", func(t *testing.T) {
		rec := do(t, &fakeService{}, http.MethodGet, "/swagger", "")
		require.Equal(t, http.StatusMovedPermanently, rec.Code)
		assert.Equal(t, "/swagger/", rec.Header().Get("Location"))
		assert.NotContains(t, rec.Header().Get("Content-Type"), "json")
	})

	t.Run("root redirect", func(t *testing.T) {
		rec := do(t, &fakeService{}, http.MethodGet, "/", "")
		require.Equal(t, http.StatusFound, rec.Code)
		assert.Equal(t, "/swagger/", rec.Header().Get("Location"))
		assert.NotContains(t, rec.Header().Get("Content-Type"), "json")
	})

	t.Run("unknown file", func(t *testing.T) {
		requireErrorBody(t, do(t, &fakeService{}, http.MethodGet, "/swagger/nope.js", ""), http.StatusNotFound)
	})

	t.Run("method", func(t *testing.T) {
		requireErrorBody(t, do(t, &fakeService{}, http.MethodPost, "/swagger/openapi.yaml", ""), http.StatusMethodNotAllowed)
	})
}
