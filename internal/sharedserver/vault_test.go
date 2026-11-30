package sharedserver

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"ideploy/internal/sharedworkspace"

	_ "github.com/mattn/go-sqlite3"
)

func TestVaultUpgradeKeepsWorkspaceCredentialsReadable(t *testing.T) {
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "workspace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE shared_vault(id INTEGER PRIMARY KEY, configuration TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	config, workspaceKey, err := sharedworkspace.CreateVault()
	if err != nil {
		t.Fatal(err)
	}
	oldConfig, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO shared_vault(id,configuration) VALUES(1,?)", string(oldConfig)); err != nil {
		t.Fatal(err)
	}
	wrapKey := make([]byte, 32)
	if _, err := rand.Read(wrapKey); err != nil {
		t.Fatal(err)
	}
	token := rand.Text() + rand.Text()
	server := &Server{db: db, vaultWrapKey: wrapKey, tokenHash: sha256.Sum256([]byte(token))}
	ctx := context.Background()
	if err := server.prepareVault(ctx, false); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := db.QueryRow("SELECT configuration FROM shared_vault").Scan(&stored); err != nil || stored != string(oldConfig) {
		t.Fatal("upgrade staging should keep the old format readable for rollback")
	}
	if err := server.prepareVault(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT configuration FROM shared_vault").Scan(&stored); err != nil || strings.Contains(stored, config.Key) {
		t.Fatal("workspace key must be wrapped in the database")
	}
	key, err := server.releaseVaultKey(ctx)
	if err != nil || !bytes.Equal(key, workspaceKey) {
		t.Fatal("migration changed the key used for existing encrypted credentials")
	}
	if err := (&Server{db: db, vaultWrapKey: make([]byte, 32)}).prepareVault(ctx, true); err == nil {
		t.Fatal("service must fail closed with a different wrapping key")
	}
	request := httptest.NewRequest(http.MethodGet, "/v2/vault", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	var returned sharedworkspace.VaultConfig
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" ||
		json.Unmarshal(response.Body.Bytes(), &returned) != nil || returned != config {
		t.Fatal("paired clients should still receive the original vault configuration")
	}
}

func TestSecretEnvelopeAuthenticatesCredentialReference(t *testing.T) {
	_, key, err := sharedworkspace.CreateVault()
	if err != nil {
		t.Fatal(err)
	}
	value := rand.Text()
	sealed, err := sharedworkspace.EncryptSecret(key, "valid-entry", value)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]string{"nonce": sealed.Nonce, "ciphertext": sealed.Ciphertext, "password": value})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := validatedSecretEnvelope(key, "another-entry", raw); err == nil {
		t.Fatal("the service accepted an envelope for a different reference")
	}
	canonical, err := validatedSecretEnvelope(key, "valid-entry", raw)
	if err != nil || bytes.Contains(canonical, []byte(value)) {
		t.Fatal("only the authenticated envelope may be persisted")
	}
}
