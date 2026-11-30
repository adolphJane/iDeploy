package sharedserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ideploy/internal/sharedworkspace"
)

type VaultOptions struct {
	WrapKey              []byte
	DeferLegacyMigration bool
}

const vaultConfigurationPurpose = "ideploy-shared-vault-configuration-v1"

type protectedVaultConfiguration struct {
	Envelope *sharedworkspace.Envelope `json:"envelope"`
}

func (s *Server) sealVaultConfig(config sharedworkspace.VaultConfig) (string, error) {
	if len(s.vaultWrapKey) != 32 {
		return "", errors.New("shared vault protection key is unavailable")
	}
	data, err := json.Marshal(config)
	if err != nil {
		return "", err
	}
	envelope, err := sharedworkspace.EncryptSecret(s.vaultWrapKey, vaultConfigurationPurpose, string(data))
	if err != nil {
		return "", err
	}
	stored, err := json.Marshal(protectedVaultConfiguration{Envelope: &envelope})
	return string(stored), err
}

func (s *Server) decodeVaultConfig(raw string) (sharedworkspace.VaultConfig, bool, error) {
	var stored protectedVaultConfiguration
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		return sharedworkspace.VaultConfig{}, false, errors.New("shared vault configuration is invalid")
	}
	protected := stored.Envelope != nil
	if protected {
		if len(s.vaultWrapKey) != 32 {
			return sharedworkspace.VaultConfig{}, true, errors.New("shared vault protection key is unavailable")
		}
		value, err := sharedworkspace.DecryptSecret(s.vaultWrapKey, vaultConfigurationPurpose, *stored.Envelope)
		if err != nil {
			return sharedworkspace.VaultConfig{}, true, errors.New("cannot decrypt shared vault; check the server vault key file")
		}
		raw = value
	}
	var config sharedworkspace.VaultConfig
	if err := json.Unmarshal([]byte(raw), &config); err != nil {
		return config, protected, errors.New("shared vault configuration is invalid")
	}
	key, err := sharedworkspace.VaultKey(config)
	clear(key)
	return config, protected, err
}

func (s *Server) vaultConfig(ctx context.Context) (sharedworkspace.VaultConfig, error) {
	var raw string
	if err := s.db.QueryRowContext(ctx, `SELECT configuration FROM shared_vault WHERE id=1`).Scan(&raw); err != nil {
		return sharedworkspace.VaultConfig{}, err
	}
	config, _, err := s.decodeVaultConfig(raw)
	return config, err
}

// Keep the workspace key unchanged so existing devices can still decrypt every
// saved credential after the server upgrades.
func (s *Server) prepareVault(ctx context.Context, migrate bool) error {
	for {
		var raw string
		err := s.db.QueryRowContext(ctx, `SELECT configuration FROM shared_vault WHERE id=1`).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		config, protected, err := s.decodeVaultConfig(raw)
		if err != nil || protected || !migrate {
			return err
		}
		sealed, err := s.sealVaultConfig(config)
		if err != nil {
			return err
		}
		result, err := s.db.ExecContext(ctx, s.query(`UPDATE shared_vault SET configuration=$1 WHERE id=1 AND configuration=$2`), sealed, raw)
		if err != nil {
			return err
		}
		updated, err := result.RowsAffected()
		if err != nil || updated == 1 {
			return err
		}
	}
}

func (s *Server) releaseVaultKey(ctx context.Context) ([]byte, error) {
	config, err := s.vaultConfig(ctx)
	if err != nil {
		return nil, err
	}
	return sharedworkspace.VaultKey(config)
}

func validatedSecretEnvelope(key []byte, id string, data json.RawMessage) (json.RawMessage, error) {
	var envelope sharedworkspace.Envelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, err
	}
	if _, err := sharedworkspace.DecryptSecret(key, id, envelope); err != nil {
		return nil, err
	}
	return json.Marshal(envelope)
}
