package api

import (
	"io/fs"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"

	apispec "github.com/AndreyQuantum/golang-study-ms/gateway/api"
	"github.com/AndreyQuantum/golang-study-ms/gateway/api/swaggerui"
)

// swaggerUIPage - страница Swagger UI. Статика swagger-ui-dist встроена в бинарь (пакет api/swaggerui) и отдаётся
// с этого же gateway по относительным адресам, внешних запросов страница не делает.
// Спецификация - относительным адресом ./openapi.yaml (GET /swagger/openapi.yaml).
// persistAuthorization сохраняет введённый в Authorize токен между перезагрузками страницы.
const swaggerUIPage = `<!DOCTYPE html>
<html lang="ru">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Cashapp API - Swagger UI</title>
  <link rel="icon" type="image/png" href="./favicon-32x32.png">
  <link rel="stylesheet" href="./swagger-ui.css">
</head>
<body>
  <div id="swagger-ui"></div>
  <script src="./swagger-ui-bundle.js"></script>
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

// swaggerStatic отдаёт встроенные файлы Swagger UI по GET /swagger/<файл>.
var swaggerStatic = http.StripPrefix("/swagger/", http.FileServerFS(swaggerui.Files))

func swaggerFile(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "file")
	if info, err := fs.Stat(swaggerui.Files, name); err != nil || info.IsDir() {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	// тип определяет http.FileServer по расширению, а не JSON-тип от middleware JSONContentType
	w.Header().Del("Content-Type")
	// у embed.FS нулевой ModTime, поэтому Last-Modified и ETag нет; файлы меняются только вместе с бинарём
	w.Header().Set("Cache-Control", "public, max-age=3600")
	swaggerStatic.ServeHTTP(w, r)
}

// swaggerRedirect: /swagger -> /swagger/, иначе относительный ./openapi.yaml на странице указал бы на /openapi.yaml.
func swaggerRedirect(w http.ResponseWriter, r *http.Request) {
	w.Header().Del("Content-Type") // пусть http.Redirect сам поставит text/html и короткое тело
	http.Redirect(w, r, "/swagger/", http.StatusMovedPermanently)
}

// rootRedirect отправляет GET / на Swagger UI. 302, а не 301: корень может получить свою страницу, а браузеры
// запоминают постоянные редиректы.
func rootRedirect(w http.ResponseWriter, r *http.Request) {
	w.Header().Del("Content-Type")
	http.Redirect(w, r, "/swagger/", http.StatusFound)
}

func writeRaw(w http.ResponseWriter, contentType string, body []byte) {
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(body); err != nil {
		log.Printf("write response: %v", err)
	}
}
