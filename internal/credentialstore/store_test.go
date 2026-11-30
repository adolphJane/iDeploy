package credentialstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"path/filepath"
	"testing"

	"ideploy/internal/platform/database"
)

func TestLegacyCredentialMovesOnlyAfterVerifiedWrite(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(ctx, filepath.Join(t.TempDir(), "credentials.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := New(db)
	ctx = WithStore(ctx, store)
	where := Location{Ref: "fixture-entry"}
	value := string(rand.Text())
	legacyPresent := true
	store.loadLegacy = func(context.Context, Location) (string, error) {
		if !legacyPresent {
			return "", ErrUnavailable
		}
		return value, nil
	}
	store.deleteLegacy = func(ctx context.Context, location Location) error {
		stored, _, err := store.read(ctx, location.Ref)
		if err != nil || stored != value {
			t.Fatal("attempted to delete legacy item before verifying the database value")
		}
		legacyPresent = false
		return nil
	}
	store.loadKey = func(context.Context, bool) ([]byte, error) { return nil, ErrUnavailable }
	if _, err := Load(ctx, where); err == nil || !legacyPresent {
		t.Fatal("unavailable key should leave the legacy credential intact")
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	store.loadKey = func(context.Context, bool) ([]byte, error) { return bytes.Clone(key), nil }
	if actual, err := Load(ctx, where); err != nil || actual != value || legacyPresent {
		t.Fatal("legacy credential did not migrate")
	}
	var ciphertext []byte
	var cleaned bool
	if err := db.QueryRow("SELECT envelope,legacy_removed FROM local_credentials WHERE ref=?", where.Ref).Scan(&ciphertext, &cleaned); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ciphertext, []byte(value)) || !cleaned {
		t.Fatal("expected ciphertext and a completed legacy cleanup")
	}
	reopened := New(db)
	reopened.loadKey = store.loadKey
	reopened.loadLegacy = func(context.Context, Location) (string, error) {
		t.Fatal("reopening an encrypted credential should not access its legacy item")
		return "", nil
	}
	reopened.deleteLegacy = func(context.Context, Location) error {
		t.Fatal("should not retry completed legacy cleanup")
		return nil
	}
	ctx = WithStore(ctx, reopened)
	if actual, err := Load(ctx, where); err != nil || actual != value {
		t.Fatal("reopened vault could not read credential")
	}
	other := Location{Ref: "different-entry"}
	if _, err := db.Exec("INSERT INTO local_credentials(ref,envelope) VALUES(?,?)", other.Ref, ciphertext); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(ctx, other); !errors.Is(err, ErrUnavailable) {
		t.Fatal("an envelope should fail authentication under a different reference")
	}
	if err := Delete(ctx, where); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := db.QueryRow("SELECT count(*) FROM local_credentials WHERE ref=?", where.Ref).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatal("encrypted credential was not removed")
	}
}

func TestCredentialSaveRequiresDatabase(t *testing.T) {
	if err := Save(context.Background(), Location{Ref: "fixture"}, rand.Text()); !errors.Is(err, ErrUnavailable) {
		t.Fatal("saving without a database should fail")
	}
}
