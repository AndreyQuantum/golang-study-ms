package main

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/ledger/api/ledgerv1"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/grpcserver"
	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgerapp"
	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgerclient"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

// TestDialWaitsForLedgerStart: первый RPC не падает Unavailable, пока ledger ещё стартует (сервер поднимается позже клиента).
func TestDialWaitsForLedgerStart(t *testing.T) {
	// занимаем порт и сразу освобождаем: сервер поднимется на нём позже
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())

	conn, err := dial(addr)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	svc := ledgerclient.New(conn)

	srv := grpc.NewServer()
	ledgerv1.RegisterLedgerServiceServer(srv, grpcserver.New(ledgerapp.NewInMemory()))
	t.Cleanup(srv.Stop)
	go func() {
		time.Sleep(700 * time.Millisecond)
		lis, err := net.Listen("tcp", addr)
		if err != nil {
			return
		}
		_ = srv.Serve(lis)
	}()

	cfg, err := parseFlags([]string{"-timeout", "15s"}, io.Discard)
	require.NoError(t, err)
	ctx, cancel := withTimeout(context.Background(), cfg)
	defer cancel()
	_, err = svc.ListBudgets(ctx, cfg.userID)
	assert.NoError(t, err, "RPC дождался запуска сервера")
}

// TestDialTimeoutWhenLedgerNeverStarts: ожидание готовности ограничено -timeout, а не бесконечно.
func TestDialTimeoutWhenLedgerNeverStarts(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())

	conn, err := dial(addr)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	cfg, err := parseFlags([]string{"-timeout", "300ms"}, io.Discard)
	require.NoError(t, err)
	start := time.Now()
	err = call(context.Background(), ledgerclient.New(conn), cfg)
	assert.Error(t, err)
	assert.Less(t, time.Since(start), 5*time.Second)
}
