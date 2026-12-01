package server

import (
	"context"
	"errors"
	"strings"

	"ideploy/internal/credentialstore"
)

const (
	sshPasswordService        = "com.ideploy.ssh.password"
	sshKeyPassphraseService   = "com.ideploy.ssh.key-passphrase"
	agentPairingService       = "com.ideploy.agent.pairing"
	sharedServerTokenService  = "com.ideploy.shared-server.token"
	sharedVaultKeyService     = "com.ideploy.shared-server.vault-key"
	sharedTunnelService       = "com.ideploy.shared-server.tunnel"
	sharedTunnelIssuerService = "com.ideploy.shared-server.tunnel-issuer"
)

var ErrCredentialUnavailable = errors.New("SSH 密码凭据不可用")

func PasswordCredentialRef(serverID string) string {
	return "keychain:ssh-password:" + serverID
}

func PrivateKeyPassphraseCredentialRef(serverID string) string {
	return "keychain:ssh-key-passphrase:" + serverID
}

func AgentPairingCredentialRef(serverID string) string { return "keychain:agent-pairing:" + serverID }
func SharedServerTokenCredentialRef(serverID string) string {
	return "keychain:shared-server-token:" + serverID
}
func SharedVaultKeyCredentialRef(serverID string) string {
	return "keychain:shared-vault-key:" + serverID
}
func SharedTunnelCredentialRef(serverID string) string {
	return "keychain:shared-server-tunnel:" + serverID
}
func SharedTunnelIssuerCredentialRef(serverID string) string {
	return "keychain:shared-server-tunnel-issuer:" + serverID
}

func credentialLocation(ref string) (service, account string, ok bool) {
	for _, value := range []struct {
		prefix  string
		service string
	}{
		{prefix: "keychain:ssh-password:", service: sshPasswordService},
		{prefix: "keychain:ssh-key-passphrase:", service: sshKeyPassphraseService},
		{prefix: "keychain:agent-pairing:", service: agentPairingService},
		{prefix: "keychain:shared-server-token:", service: sharedServerTokenService},
		{prefix: "keychain:shared-vault-key:", service: sharedVaultKeyService},
		{prefix: "keychain:shared-server-tunnel:", service: sharedTunnelService},
		{prefix: "keychain:shared-server-tunnel-issuer:", service: sharedTunnelIssuerService},
	} {
		if strings.HasPrefix(ref, value.prefix) {
			account = strings.TrimPrefix(ref, value.prefix)
			return value.service, account, account != ""
		}
	}
	return "", "", false
}

func SavePassword(ctx context.Context, ref, value string) error {
	service, account, ok := credentialLocation(ref)
	if !ok || value == "" {
		return errors.New("SSH 密码不能为空")
	}
	return credentialstore.Save(ctx, credentialstore.Location{Ref: ref, Service: service, Account: account}, value)
}

func LoadPassword(ctx context.Context, ref string) (string, error) {
	service, account, ok := credentialLocation(ref)
	if !ok {
		return "", ErrCredentialUnavailable
	}
	value, err := credentialstore.Load(ctx, credentialstore.Location{Ref: ref, Service: service, Account: account})
	if errors.Is(err, credentialstore.ErrUnavailable) {
		return "", ErrCredentialUnavailable
	}
	return value, err
}

func DeletePassword(ctx context.Context, ref string) error {
	service, account, ok := credentialLocation(ref)
	if ref != "" && !ok {
		return ErrCredentialUnavailable
	}
	if !ok {
		return nil
	}
	return credentialstore.Delete(ctx, credentialstore.Location{Ref: ref, Service: service, Account: account})
}
