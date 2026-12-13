package app

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	reflectionpb "google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/test/bufconn"

	"github.com/AndreyQuantum/golang-study-ms/auth/api/authv1"
	"github.com/AndreyQuantum/golang-study-ms/auth/internal/repository/memory"
	"github.com/AndreyQuantum/golang-study-ms/auth/internal/service"
	"github.com/AndreyQuantum/golang-study-ms/auth/token"
)

func memoryService(t *testing.T) service.Service {
	t.Helper()
	iss, err := token.NewIssuer([]byte(goodSecret), time.Hour)
	require.NoError(t, err)
	return service.New(memory.New(), iss, service.WithBcryptCost(bcrypt.MinCost))
}

// serve запускает srv.Serve на bufconn и возвращает соединение клиента, cancel и канал с результатом Serve.
func serve(t *testing.T, srv *GRPCServer, timeout time.Duration) (*grpc.ClientConn, context.CancelFunc, <-chan error) {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, lis, timeout) }()

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn, cancel, done
}

func TestGRPCServerServices(t *testing.T) {
	conn, _, _ := serve(t, NewGRPCServer(memoryService(t)), time.Second)
	ctx := context.Background()

	t.Run("health serving", func(t *testing.T) {
		for _, name := range []string{"", "auth.v1.AuthService"} {
			resp, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{Service: name})
			require.NoError(t, err, name)
			assert.Equal(t, healthpb.HealthCheckResponse_SERVING, resp.GetStatus(), name)
		}
	})

	t.Run("reflection lists auth service", func(t *testing.T) {
		stream, err := reflectionpb.NewServerReflectionClient(conn).ServerReflectionInfo(ctx)
		require.NoError(t, err)
		require.NoError(t, stream.Send(&reflectionpb.ServerReflectionRequest{
			MessageRequest: &reflectionpb.ServerReflectionRequest_ListServices{ListServices: "*"},
		}))
		resp, err := stream.Recv()
		require.NoError(t, err)
		var names []string
		for _, s := range resp.GetListServicesResponse().GetService() {
			names = append(names, s.GetName())
		}
		assert.Contains(t, names, "auth.v1.AuthService")
		assert.Contains(t, names, "grpc.health.v1.Health")
		require.NoError(t, stream.CloseSend())
	})

	t.Run("auth service registered", func(t *testing.T) {
		resp, err := authv1.NewAuthServiceClient(conn).Register(ctx, &authv1.RegisterRequest{Email: "a@b.c", Password: "secret123"})
		require.NoError(t, err)
		assert.Equal(t, "a@b.c", resp.GetEmail())
	})
}

func TestServeStopsGracefullyOnCancel(t *testing.T) {
	conn, cancel, done := serve(t, NewGRPCServer(memoryService(t)), 5*time.Second)
	_, err := healthpb.NewHealthClient(conn).Check(context.Background(), &healthpb.HealthCheckRequest{})
	require.NoError(t, err)

	cancel()
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("Serve не вернулся после отмены контекста")
	}
}

func TestServeForcesStopAfterTimeout(t *testing.T) {
	conn, cancel, done := serve(t, NewGRPCServer(memoryService(t)), 200*time.Millisecond)

	// Watch - бесконечный стрим: GracefulStop ждал бы его вечно, поэтому через таймаут нужен Stop
	stream, err := healthpb.NewHealthClient(conn).Watch(context.Background(), &healthpb.HealthCheckRequest{})
	require.NoError(t, err)
	first, err := stream.Recv()
	require.NoError(t, err)
	assert.Equal(t, healthpb.HealthCheckResponse_SERVING, first.GetStatus())

	start := time.Now()
	cancel()
	select {
	case err := <-done:
		assert.NoError(t, err)
		assert.Less(t, time.Since(start), 2*time.Second)
	case <-time.After(3 * time.Second):
		t.Fatal("Serve не вернулся: принудительный Stop после таймаута не сработал")
	}

	// перед остановкой health переключается в NOT_SERVING, затем стрим обрывается
	for {
		msg, err := stream.Recv()
		if err != nil {
			break
		}
		assert.Equal(t, healthpb.HealthCheckResponse_NOT_SERVING, msg.GetStatus())
	}
}

func TestServeReturnsListenerError(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	require.NoError(t, lis.Close())

	err = NewGRPCServer(memoryService(t)).Serve(context.Background(), lis, time.Second)
	assert.Error(t, err)
}
