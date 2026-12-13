package main

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

// startHealth поднимает gRPC-сервер только с health-сервисом: "" - SERVING, "down" - NOT_SERVING.
func startHealth(t *testing.T) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer()
	hs := health.NewServer()
	hs.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	hs.SetServingStatus("down", healthpb.HealthCheckResponse_NOT_SERVING)
	healthpb.RegisterHealthServer(srv, hs)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

func closedAddr(t *testing.T) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := lis.Addr().String()
	require.NoError(t, lis.Close())
	return addr
}

func TestCheck(t *testing.T) {
	addr := startHealth(t)
	tests := []struct {
		name    string
		addr    string
		service string
		wantErr string
	}{
		{"serving", addr, "", ""},
		{"not serving", addr, "down", "NOT_SERVING"},
		{"unknown service", addr, "nope", "NotFound"},
		{"no server", closedAddr(t), "", "health check"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			err := check(ctx, tt.addr, tt.service)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestRun(t *testing.T) {
	addr := startHealth(t)
	tests := []struct {
		name     string
		args     []string
		wantCode int
		wantOut  string
	}{
		{"healthy", []string{"-addr", addr}, 0, ""},
		{"not serving", []string{"-addr", addr, "-service", "down"}, 1, "NOT_SERVING"},
		{"unreachable", []string{"-addr", closedAddr(t), "-timeout", "300ms"}, 1, "unhealthy"},
		{"bad flag", []string{"-nope"}, 2, "flag provided but not defined"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stderr bytes.Buffer
			assert.Equal(t, tt.wantCode, run(tt.args, &stderr))
			assert.Contains(t, stderr.String(), tt.wantOut)
		})
	}
}
