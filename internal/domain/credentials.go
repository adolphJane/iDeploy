package domain

import (
	"context"
	"errors"
	"strings"

	"ideploy/internal/credentialstore"
)

const dnsSecretService = "com.ideploy.alidns.access-key-secret"
const dnsSecretPrefix = "keychain:alidns-access-key-secret:"
const cloudflareSecretService = "com.ideploy.dns.cloudflare-api-token"
const cloudflareSecretPrefix = "keychain:cloudflare-api-token:"

func DNSCredentialRef(id string) string { return dnsSecretPrefix + id }
func DNSCredentialRefForProvider(provider, id string) string {
	if provider == "cloudflare" {
		return cloudflareSecretPrefix + id
	}
	return DNSCredentialRef(id)
}

func credentialAccount(ref string) (string, string, bool) {
	service, prefix := dnsSecretService, dnsSecretPrefix
	if strings.HasPrefix(ref, cloudflareSecretPrefix) {
		service, prefix = cloudflareSecretService, cloudflareSecretPrefix
	} else if !strings.HasPrefix(ref, dnsSecretPrefix) {
		return "", "", false
	}
	account := strings.TrimPrefix(ref, prefix)
	return account, service, account != "" && !strings.ContainsAny(account, ":/\r\n")
}

func SaveDNSSecret(ctx context.Context, ref, value string) error {
	account, service, ok := credentialAccount(ref)
	if !ok || value == "" {
		return errors.New("DNS 连接凭据不能为空")
	}
	return credentialstore.Save(ctx, credentialstore.Location{Ref: ref, Service: service, Account: account}, value)
}

func LoadDNSSecret(ctx context.Context, ref string) (string, error) {
	account, service, ok := credentialAccount(ref)
	if !ok {
		return "", errors.New("DNS 连接凭据不可用")
	}
	value, err := credentialstore.Load(ctx, credentialstore.Location{Ref: ref, Service: service, Account: account})
	if errors.Is(err, credentialstore.ErrUnavailable) {
		return "", errors.New("DNS 连接凭据不可用")
	}
	return value, err
}

func DeleteDNSSecret(ctx context.Context, ref string) error {
	account, service, ok := credentialAccount(ref)
	if !ok {
		return nil
	}
	return credentialstore.Delete(ctx, credentialstore.Location{Ref: ref, Service: service, Account: account})
}
