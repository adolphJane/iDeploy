package main

import (
	"errors"
	"strings"
	"time"

	"ideploy/internal/ai"
	"ideploy/internal/databasebrowser"
	"ideploy/internal/deployment"
	"ideploy/internal/domain"
	"ideploy/internal/gitauth"
	"ideploy/internal/registry"
	"ideploy/internal/server"
)

const revealCredentialMethod = "RevealSavedCredential"

// RevealSavedCredential is only registered on the local native control socket.
// Resolve from configuration IDs so the caller cannot supply a vault reference.
func (s *SystemService) RevealSavedCredential(kind, id, field string) (string, error) {
	ctx, cancel := s.credentialTimeout(15 * time.Second)
	defer cancel()
	id = strings.TrimSpace(id)
	unavailable := errors.New("此配置没有可查看的凭据")

	switch kind {
	case "server":
		store, err := s.serverStore()
		if err != nil {
			return "", err
		}
		connection, err := store.Get(ctx, id)
		if err != nil {
			return "", err
		}
		if (field == "password" && connection.AuthMethod == server.AuthMethodPassword) ||
			(field == "passphrase" && connection.AuthMethod == server.AuthMethodPrivateKey) {
			return server.LoadPassword(ctx, connection.CredentialRef)
		}
	case "registry":
		store, err := s.registryStore()
		if err != nil {
			return "", err
		}
		connection, err := store.Get(ctx, id)
		if err != nil {
			return "", err
		}
		return registry.LoadPassword(ctx, connection.CredentialRef)
	case "database", "managed_database":
		store, err := s.databaseStore()
		if err != nil {
			return "", err
		}
		if kind == "database" {
			connection, err := store.Get(ctx, id)
			if err != nil {
				return "", err
			}
			return databasebrowser.LoadPassword(ctx, connection.CredentialRef)
		}
		instance, err := store.GetInstance(ctx, id)
		if err != nil {
			return "", err
		}
		switch field {
		case "admin":
			return databasebrowser.LoadPassword(ctx, managedDatabaseCredential(instance.ID))
		case "app":
			return databasebrowser.LoadPassword(ctx, managedDatabaseAppCredential(instance.ID))
		}
	case "dns":
		store, err := s.domainStore()
		if err != nil {
			return "", err
		}
		connection, err := store.GetDNSConnection(ctx, id)
		if err != nil {
			return "", err
		}
		return domain.LoadDNSSecret(ctx, connection.CredentialRef)
	case "project_git":
		store, err := s.projectStore()
		if err != nil {
			return "", err
		}
		project, err := store.Get(ctx, id)
		if err != nil {
			return "", err
		}
		credential, err := gitauth.Load(ctx, project.CredentialRef)
		return credential.Token, err
	case "environment":
		store, err := s.deploymentStore()
		if err != nil {
			return "", err
		}
		target, err := store.Get(ctx, id)
		if err != nil {
			return "", err
		}
		values, err := store.ListEnvironment(ctx, target.ID)
		if err != nil {
			return "", err
		}
		for _, value := range values {
			if value.Name == field && value.Kind == deployment.EnvironmentKindSecret {
				return deployment.LoadEnvironmentSecret(ctx, value.CredentialRef)
			}
		}
	case "service_admin", "service_account":
		store, err := s.baseServiceStore()
		if err != nil {
			return "", err
		}
		if kind == "service_admin" {
			instance, err := store.Get(ctx, id)
			if err != nil {
				return "", err
			}
			admin, err := loadBaseServiceAdmin(ctx, instance)
			return admin.Password, err
		}
		account, err := store.Account(ctx, field)
		if err != nil {
			return "", err
		}
		if account.InstanceID == id && !account.Access.Anonymous {
			return baseServiceAccountPassword(ctx, account)
		}
	case "deepseek":
		return ai.LoadAPIKey(ctx)
	}
	return "", unavailable
}
