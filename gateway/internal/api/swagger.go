package api

import (
	"log"
	"net/http"

	apispec "github.com/AndreyQuantum/golang-study-ms/gateway/api"
)

// swaggerUIPage - страница Swagger UI. Статика swagger-ui-dist берётся с CDN unpkg (мажорная версия 5),
// спецификация - относительным адресом ./openapi.yaml, то есть с этого же gateway (GET /swagger/openapi.yaml).
// persistAuthorization сохраняет введённый в Authorize токен между перезагрузками страницы.
const swaggerUIPage = `<!DOCTYPE html>
<html lang="ru">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Cashapp API - Swagger UI</title>
  <link rel="stylesheet" href="https://unpkg.com/swagger-ui-dist@5/swagger-ui.css">
</head>
<body>
  <div id="swagger-ui"></div>
  <script src="https://unpkg.com/swagger-ui-dist@5/swagger-ui-bundle.js" crossorigin></script>
  <script>
    window.onload = function () {
      window.ui = SwaggerUIBundle({
        url: "./openapi.yaml",
        dom_id: "#swagger-ui",
        deepLinking: true,
        persistAuthorization: true
      });
    };
  </script>
</body>
</html>
`

// Обработчики swagger выставляют свой Content-Type и перекрывают JSON-тип от middleware JSONContentType.

func swaggerSpec(w http.ResponseWriter, _ *http.Request) {
	writeRaw(w, "application/yaml; charset=utf-8", apispec.OpenAPISpec)
}

func swaggerUI(w http.ResponseWriter, _ *http.Request) {
	writeRaw(w, "text/html; charset=utf-8", []byte(swaggerUIPage))
}

// swaggerRedirect: /swagger -> /swagger/, иначе относительный ./openapi.yaml на странице указал бы на /openapi.yaml.
func swaggerRedirect(w http.ResponseWriter, r *http.Request) {
	w.Header().Del("Content-Type") // пусть http.Redirect сам поставит text/html и короткое тело
	http.Redirect(w, r, "/swagger/", http.StatusMovedPermanently)
}

func writeRaw(w http.ResponseWriter, contentType string, body []byte) {
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(body); err != nil {
		log.Printf("write response: %v", err)
	}
}
