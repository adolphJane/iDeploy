package credentialstore

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"errors"
	"sync"
)

var ErrUnavailable = errors.New("已保存的凭据不可用")

const envelopeVersion byte = 1

type Store struct {
	db           *sql.DB
	mu           sync.Mutex
	aead         cipher.AEAD
	loadKey      func(context.Context, bool) ([]byte, error)
	loadLegacy   func(context.Context, Location) (string, error)
	deleteLegacy func(context.Context, Location) error
}

type contextKey struct{}

func New(db *sql.DB) *Store {
	return &Store{db: db, loadKey: localKey, loadLegacy: loadLegacy, deleteLegacy: deleteLegacy}
}

func WithStore(ctx context.Context, store *Store) context.Context {
	if store == nil {
		return ctx
	}
	return context.WithValue(ctx, contextKey{}, store)
}

type Location struct {
	Ref     string
	Service string
	Account string
}

func Save(ctx context.Context, where Location, value string) error {
	store, ok := ctx.Value(contextKey{}).(*Store)
	if !ok || where.Ref == "" || value == "" {
		return ErrUnavailable
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.save(ctx, where, value)
}

// PrepareWrites encrypts credentials before the caller starts a database
// transaction, so associated records and their credentials can commit together.
func PrepareWrites(ctx context.Context, values map[string]string) (func(*sql.Tx) error, error) {
	store, ok := ctx.Value(contextKey{}).(*Store)
	if !ok {
		return nil, ErrUnavailable
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if err := store.ensureCipher(ctx, true); err != nil {
		return nil, err
	}
	envelopes := make(map[string][]byte, len(values))
	for ref, value := range values {
		if ref == "" || value == "" {
			return nil, ErrUnavailable
		}
		envelopes[ref] = store.aead.Seal([]byte{envelopeVersion}, nil, []byte(value), []byte(ref))
	}
	return func(tx *sql.Tx) error {
		for ref, envelope := range envelopes {
			if _, err := tx.ExecContext(ctx, `INSERT INTO local_credentials(ref,envelope) VALUES(?,?)
				ON CONFLICT(ref) DO UPDATE SET envelope=excluded.envelope`, ref, envelope); err != nil {
				return err
			}
		}
		return nil
	}, nil
}

func Load(ctx context.Context, where Location) (string, error) {
	store, ok := ctx.Value(contextKey{}).(*Store)
	if !ok || where.Ref == "" {
		return "", ErrUnavailable
	}
	return store.load(ctx, where)
}

func Delete(ctx context.Context, where Location) error {
	if where.Ref == "" {
		return nil
	}
	if store, ok := ctx.Value(contextKey{}).(*Store); ok {
		store.mu.Lock()
		defer store.mu.Unlock()
		var removed bool
		err := store.db.QueryRowContext(ctx, "SELECT legacy_removed FROM local_credentials WHERE ref=?", where.Ref).Scan(&removed)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if !removed {
			if err := store.deleteLegacy(ctx, where); err != nil {
				return err
			}
		}
		_, err = store.db.ExecContext(ctx, "DELETE FROM local_credentials WHERE ref=?", where.Ref)
		return err
	}
	return ErrUnavailable
}

func (s *Store) load(ctx context.Context, where Location) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, removed, err := s.read(ctx, where.Ref)
	if errors.Is(err, sql.ErrNoRows) {
		value, err := s.loadLegacy(ctx, where)
		if err != nil {
			return "", err
		}
		if err := s.save(ctx, where, value); err != nil {
			return "", err
		}
		return value, nil
	}
	if err != nil {
		return "", err
	}
	if !removed {
		s.removeLegacy(ctx, where)
	}
	return value, nil
}

func (s *Store) read(ctx context.Context, ref string) (string, bool, error) {
	var envelope []byte
	var removed bool
	err := s.db.QueryRowContext(ctx, "SELECT envelope,legacy_removed FROM local_credentials WHERE ref=?", ref).Scan(&envelope, &removed)
	if err != nil {
		return "", false, err
	}
	if len(envelope) < 1 || envelope[0] != envelopeVersion {
		return "", false, ErrUnavailable
	}
	if err := s.ensureCipher(ctx, false); err != nil {
		return "", false, err
	}
	value, err := s.aead.Open(nil, nil, envelope[1:], []byte(ref))
	if err != nil || len(value) == 0 {
		return "", false, ErrUnavailable
	}
	return string(value), removed, nil
}

func (s *Store) save(ctx context.Context, where Location, value string) error {
	if err := s.ensureCipher(ctx, true); err != nil {
		return err
	}
	previous, removed, err := s.read(ctx, where.Ref)
	if err != nil && !errors.Is(err, sql.ErrNoRows) && !errors.Is(err, ErrUnavailable) {
		return err
	}
	if previous != value {
		envelope := s.aead.Seal([]byte{envelopeVersion}, nil, []byte(value), []byte(where.Ref))
		if _, err := s.db.ExecContext(ctx, `INSERT INTO local_credentials(ref,envelope) VALUES(?,?)
			ON CONFLICT(ref) DO UPDATE SET envelope=excluded.envelope`, where.Ref, envelope); err != nil {
			return err
		}
		stored, _, err := s.read(ctx, where.Ref)
		if err != nil || stored != value {
			return errors.New("保存的凭据无法验证")
		}
	}
	if !removed {
		s.removeLegacy(ctx, where)
	}
	return nil
}

func (s *Store) removeLegacy(ctx context.Context, where Location) {
	if s.deleteLegacy(ctx, where) == nil {
		_, _ = s.db.ExecContext(ctx, "UPDATE local_credentials SET legacy_removed=1 WHERE ref=?", where.Ref)
	}
}

func (s *Store) ensureCipher(ctx context.Context, allowCreate bool) error {
	if s.aead != nil {
		return nil
	}
	if allowCreate {
		var exists bool
		if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM local_credentials)").Scan(&exists); err != nil {
			return err
		}
		allowCreate = !exists
	}
	key, err := s.loadKey(ctx, allowCreate)
	if err != nil {
		return err
	}
	defer clear(key)
	if len(key) != 32 {
		return ErrUnavailable
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	s.aead, err = cipher.NewGCMWithRandomNonce(block)
	return err
}
