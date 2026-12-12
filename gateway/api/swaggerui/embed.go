// Package swaggerui встраивает в бинарь gateway статику Swagger UI (swagger-ui-dist 5.36.0, лицензия Apache-2.0, см. LICENSE и NOTICE),
// чтобы страница /swagger/ работала без CDN и без доступа в интернет.
package swaggerui

import "embed"

// Files - файлы swagger-ui-dist, нужные странице: стили, основной бандл с файлом лицензий сторонних библиотек и значок.
//
//go:embed swagger-ui.css swagger-ui-bundle.js swagger-ui-bundle.js.LICENSE.txt favicon-32x32.png LICENSE NOTICE
var Files embed.FS
