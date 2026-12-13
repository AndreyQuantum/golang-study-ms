package grpcserver

import (
	"bytes"
	"context"
	"log"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRecoveryInterceptor(t *testing.T) {
	info := &grpc.UnaryServerInfo{FullMethod: "/test.v1.Service/Method"}
	tests := []struct {
		name     string
		handler  grpc.UnaryHandler
		wantResp any
		wantCode codes.Code
		wantLog  string
	}{
		{
			name:     "паника со строкой",
			handler:  func(context.Context, any) (any, error) { panic("boom") },
			wantCode: codes.Internal,
			wantLog:  "panic in /test.v1.Service/Method: boom",
		},
		{
			name:     "паника с ошибкой",
			handler:  func(context.Context, any) (any, error) { panic(assert.AnError) },
			wantCode: codes.Internal,
			wantLog:  "panic in /test.v1.Service/Method: " + assert.AnError.Error(),
		},
		{
			name:     "успех проходит без изменений",
			handler:  func(context.Context, any) (any, error) { return "ok", nil },
			wantResp: "ok",
			wantCode: codes.OK,
		},
		{
			name:     "ошибка обработчика не меняется",
			handler:  func(context.Context, any) (any, error) { return nil, status.Error(codes.NotFound, "no") },
			wantCode: codes.NotFound,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			prev := log.Writer()
			log.SetOutput(&buf)
			t.Cleanup(func() { log.SetOutput(prev) })

			resp, err := recoveryInterceptor(context.Background(), nil, info, tt.handler)

			assert.Equal(t, tt.wantResp, resp)
			assert.Equal(t, tt.wantCode, status.Code(err))
			if tt.wantLog != "" {
				require.Error(t, err)
				assert.Equal(t, "internal error", status.Convert(err).Message())
				assert.Contains(t, buf.String(), tt.wantLog)
				assert.Contains(t, buf.String(), "goroutine", "в логе должен быть стек")
			} else {
				assert.Empty(t, buf.String())
			}
		})
	}
}
