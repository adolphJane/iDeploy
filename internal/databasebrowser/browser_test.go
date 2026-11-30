package databasebrowser

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

func TestListTablesReportsHandshakeTimeout(t *testing.T) {
	// This listener accepts TCP handshakes but never sends a database greeting.
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	endpoint := listener.Addr().(*net.TCPAddr)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	const password = "test-password"
	_, err = ListTables(ctx, Connection{
		Driver: DriverMySQL, Host: endpoint.IP.String(), Port: endpoint.Port,
		Username: "reader", SSLMode: "disable",
	}, password, "example")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected a wrapped deadline error, got %v", err)
	}
	message := err.Error()
	if !strings.Contains(message, endpoint.String()) || !strings.Contains(message, "测试连接") || strings.Contains(message, password) {
		t.Fatalf("expected actionable connection error without credentials, got %q", message)
	}
}
