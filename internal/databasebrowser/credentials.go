package databasebrowser

import (
	"context"
	"errors"
	"strings"

	"ideploy/internal/credentialstore"
)

const passwordService = "com.ideploy.database.password"

var ErrCredentialUnavailable = errors.New("数据库密码凭据不可用")

func PasswordCredentialRef(connectionID string) string {
	return "keychain:database-password:" + connectionID
}

func credentialAccount(ref string) (string, bool) {
	account := strings.TrimPrefix(ref, "keychain:database-password:")
	return account, account != "" && account != ref
}

func SavePassword(ctx context.Context, ref, value string) error {
	account, ok := credentialAccount(ref)
	if !ok || value == "" {
		return errors.New("数据库密码不能为空")
	}
	return credentialstore.Save(ctx, credentialstore.Location{Ref: ref, Service: passwordService, Account: account}, value)
}

func LoadPassword(ctx context.Context, ref string) (string, error) {
	account, ok := credentialAccount(ref)
	if !ok {
		return "", ErrCredentialUnavailable
	}
	value, err := credentialstore.Load(ctx, credentialstore.Location{Ref: ref, Service: passwordService, Account: account})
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
	return credentialstore.Delete(ctx, credentialstore.Location{Ref: ref, Service: passwordService, Account: account})
}
