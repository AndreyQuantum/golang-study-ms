package api

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpenAPISpecEmbedded(t *testing.T) {
	onDisk, err := os.ReadFile("openapi.yaml")
	require.NoError(t, err)
	assert.Equal(t, onDisk, OpenAPISpec, "встроенная спецификация совпадает с файлом")
	assert.True(t, strings.HasPrefix(string(OpenAPISpec), "openapi: 3."))
}
