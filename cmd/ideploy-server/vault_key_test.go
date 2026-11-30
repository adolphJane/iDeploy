package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestVaultWrapKeySurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vault-key")
	first, err := loadVaultWrapKey(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := loadVaultWrapKey(path)
	if err != nil || len(second) != 32 || !bytes.Equal(first, second) {
		t.Fatal("server generated a different key when reopened")
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadVaultWrapKey(path); err == nil {
		t.Fatal("server accepted a key file readable by other users")
	}
}
