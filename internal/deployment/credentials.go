package deployment

import (
	"context"
	"errors"
	"strings"

	"ideploy/internal/credentialstore"
)

const environmentSecretService = "com.ideploy.deployment.environment"
const environmentSecretPrefix = "keychain:deployment-environment:"

var ErrEnvironmentSecretUnavailable = errors.New("部署环境秘密凭据不可用")

func EnvironmentSecretCredentialRef(variableID string) string {
	return environmentSecretPrefix + variableID
}

func environmentSecretAccount(ref string) (string, bool) {
	if !strings.HasPrefix(ref, environmentSecretPrefix) {
		return "", false
	}
	account := strings.TrimPrefix(ref, environmentSecretPrefix)
	return account, account != ""
}

func SaveEnvironmentSecret(ctx context.Context, ref, value string) error {
	account, ok := environmentSecretAccount(ref)
	if !ok || value == "" {
		return errors.New("部署环境秘密不能为空")
	}
	if strings.ContainsAny(value, "\r\n") {
		return errors.New("部署环境秘密暂不支持换行")
	}
	return credentialstore.Save(ctx, credentialstore.Location{Ref: ref, Service: environmentSecretService, Account: account}, value)
}

func LoadEnvironmentSecret(ctx context.Context, ref string) (string, error) {
	account, ok := environmentSecretAccount(ref)
	if !ok {
		return "", ErrEnvironmentSecretUnavailable
	}
	value, err := credentialstore.Load(ctx, credentialstore.Location{Ref: ref, Service: environmentSecretService, Account: account})
	if errors.Is(err, credentialstore.ErrUnavailable) {
		return "", ErrEnvironmentSecretUnavailable
	}
	return value, err
}

func DeleteEnvironmentSecret(ctx context.Context, ref string) error {
	account, ok := environmentSecretAccount(ref)
	if !ok {
		return nil
	}
	return credentialstore.Delete(ctx, credentialstore.Location{Ref: ref, Service: environmentSecretService, Account: account})
}
