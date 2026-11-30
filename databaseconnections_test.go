package main

import (
	"context"
	"crypto/rand"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"ideploy/internal/databasebrowser"
	"ideploy/internal/platform/database"
)

func TestDatabaseConnectionSavesOnlyAfterSuccessfulTest(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(ctx, filepath.Join(t.TempDir(), "connections.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := databasebrowser.NewStore(db)
	service := &SystemService{databases: store}
	current, err := store.Create(ctx, databasebrowser.NewConnection{
		Name: "Existing", Driver: databasebrowser.DriverPostgres, Host: "old.example.test",
		Username: "reader", CredentialRef: databasebrowser.PasswordCredentialRef("fixture"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER reject_unverified_connection BEFORE INSERT ON database_connections
		BEGIN SELECT RAISE(ABORT, 'connection write attempted'); END;`); err != nil {
		t.Fatal(err)
	}

	// Accept the TCP probe, then close each connection to fail the database handshake.
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	endpoint := listener.Addr().(*net.TCPAddr)
	input := DatabaseConnectionInput{
		Name: "Edited", Driver: "postgres", Host: endpoint.IP.String(), Port: endpoint.Port,
		Username: "reader", Password: rand.Text(), SSLMode: "disable",
	}

	if _, err := service.CreateDatabaseConnection(input); err == nil || !strings.Contains(err.Error(), "连接测试失败") {
		t.Fatalf("create should reject the failed connection test: %v", err)
	}
	if _, err := service.UpdateDatabaseConnection(current.ID, input); err == nil || !strings.Contains(err.Error(), "连接测试失败") {
		t.Fatalf("update should reject the failed connection test: %v", err)
	}
	connections, err := store.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(connections) != 1 || connections[0] != current {
		t.Fatalf("failed save changed the existing connection: %+v", connections)
	}
}
