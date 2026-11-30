package registry

import (
	"context"
	"errors"
	"strings"

	"ideploy/internal/credentialstore"
)

const registryPasswordService = "com.ideploy.registry.password"

var ErrCredentialUnavailable = errors.New("镜像仓库密码凭据不可用")

func PasswordCredentialRef(registryID string) string {
	return "keychain:registry-password:" + registryID
}

func credentialAccount(ref string) (string, bool) {
	const prefix = "keychain:registry-password:"
	if !strings.HasPrefix(ref, prefix) {
		return "", false
	}
	account := strings.TrimPrefix(ref, prefix)
	return account, account != ""
}

func SavePassword(ctx context.Context, ref, value string) error {
	account, ok := credentialAccount(ref)
	if !ok || value == "" {
		return errors.New("镜像仓库密码不能为空")
	}
	return credentialstore.Save(ctx, credentialstore.Location{Ref: ref, Service: registryPasswordService, Account: account}, value)
}

func LoadPassword(ctx context.Context, ref string) (string, error) {
	account, ok := credentialAccount(ref)
	if !ok {
		return "", ErrCredentialUnavailable
	}
	value, err := credentialstore.Load(ctx, credentialstore.Location{Ref: ref, Service: registryPasswordService, Account: account})
	if errors.Is(err, credentialstore.ErrUnavailable) {
		return "", ErrCredentialUnavailable
	}
	return value, err
}

func DeletePassword(ctx context.Context, ref string) error {
	account, ok := credentialAccount(ref)
	if !ok {
		return nil
	}
	return credentialstore.Delete(ctx, credentialstore.Location{Ref: ref, Service: registryPasswordService, Account: account})
}
