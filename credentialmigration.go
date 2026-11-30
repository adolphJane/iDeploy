package main

import (
	"context"
	"time"

	"ideploy/internal/ai"
	"ideploy/internal/server"
)

func (s *SystemService) migrateLegacyCredentials(parent context.Context) {
	ctx := s.credentialContext(parent)
	rows, err := s.db.QueryContext(ctx, `
		SELECT ref FROM (
			SELECT credential_ref AS ref FROM servers
			UNION SELECT credential_ref FROM registry_connections
			UNION SELECT credential_ref FROM database_connections
			UNION SELECT credential_ref FROM dns_connections
			UNION SELECT credential_ref FROM project_sources
			UNION SELECT credential_ref FROM deployment_environment_variables
			UNION SELECT credential_ref FROM service_instances
			UNION SELECT credential_ref FROM service_accounts
		) WHERE ref <> ''
	`)
	if err != nil {
		return
	}
	var refs []string
	for rows.Next() {
		var ref string
		if rows.Scan(&ref) == nil {
			refs = append(refs, ref)
		}
	}
	rows.Close()

	if connections, err := s.servers.List(ctx); err == nil {
		for _, connection := range connections {
			refs = append(refs, server.AgentPairingCredentialRef(connection.ID),
				server.SharedServerTokenCredentialRef(connection.ID), server.SharedVaultKeyCredentialRef(connection.ID))
		}
	}
	if instances, err := s.databases.ListInstances(ctx); err == nil {
		for _, instance := range instances {
			refs = append(refs, managedDatabaseCredential(instance.ID), managedDatabaseAppCredential(instance.ID))
		}
	}
	for _, ref := range refs {
		if ctx.Err() != nil {
			return
		}
		readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, _ = loadPortableSecret(readCtx, ref)
		cancel()
	}
	readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, _ = ai.LoadAPIKey(readCtx)
}
