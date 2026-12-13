package grpcserver

import (
	"bytes"
	"context"
	"log"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/AndreyQuantum/golang-study-ms/ledger/api/ledgerv1"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/service"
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

// panicService паникует в ListBudgets; остальные методы не нужны (nil-интерфейс).
type panicService struct{ service.Service }

func (panicService) ListBudgets(context.Context, int64) ([]domain.Budget, error) { panic("boom") }

// recoveryInterceptor подключён в serverOptions: паника сервиса на настоящем сервере даёт codes.Internal.
func TestGRPCServerRecoversServicePanic(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })

	lis := bufconn.Listen(1 << 20)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = NewGRPCServer(panicService{}).Serve(ctx, lis, time.Second) }()
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	_, err = ledgerv1.NewLedgerServiceClient(conn).ListBudgets(ctx, &ledgerv1.ListBudgetsRequest{UserId: 1})

	assert.Equal(t, codes.Internal, status.Code(err))
	assert.Contains(t, buf.String(), "boom")
}
