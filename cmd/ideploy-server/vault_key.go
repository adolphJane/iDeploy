package main

import (
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
)

func loadVaultWrapKey(path string) ([]byte, error) {
	read := func() ([]byte, error) {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() != 32 {
			return nil, errors.New("vault key file must contain 32 bytes and be readable only by its owner")
		}
		key := make([]byte, 32)
		if _, err = io.ReadFull(file, key); err != nil {
			clear(key)
			return nil, err
		}
		return key, nil
	}
	if key, err := read(); !errors.Is(err, os.ErrNotExist) {
		return key, err
	}

	key := make([]byte, 32)
	defer clear(key)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	directory := filepath.Dir(path)
	temp, err := os.CreateTemp(directory, ".vault-key-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(temp.Name())
	defer temp.Close()
	if _, err := temp.Write(key); err != nil {
		return nil, err
	}
	if err := temp.Sync(); err != nil {
		return nil, err
	}
	if err := temp.Close(); err != nil {
		return nil, err
	}
	// Never replace a key another server process has already made durable.
	if err := os.Link(temp.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	dir, err := os.Open(directory)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return nil, err
	}
	return read()
}
