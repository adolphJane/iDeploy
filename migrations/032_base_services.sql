CREATE TABLE service_instances (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('redis','kafka','nacos')),
    environment TEXT NOT NULL CHECK (environment IN ('test','production')),
    management TEXT NOT NULL CHECK (management IN ('managed','registered')),
    version TEXT NOT NULL DEFAULT '',
    bind_ip TEXT NOT NULL DEFAULT '',
    data_directory TEXT NOT NULL DEFAULT '',
    database_id TEXT REFERENCES database_connections(id) ON DELETE RESTRICT,
    cluster_id TEXT NOT NULL DEFAULT '',
    ca_pem TEXT NOT NULL DEFAULT '',
    credential_ref TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);
CREATE TABLE service_nodes (
    id TEXT PRIMARY KEY,
    instance_id TEXT NOT NULL REFERENCES service_instances(id) ON DELETE CASCADE,
    server_id TEXT REFERENCES servers(id) ON DELETE RESTRICT,
    host TEXT NOT NULL,
    port INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
    position INTEGER NOT NULL
);
CREATE TABLE service_accounts (
    id TEXT PRIMARY KEY,
    instance_id TEXT NOT NULL REFERENCES service_instances(id) ON DELETE CASCADE,
    username TEXT NOT NULL,
    access_json TEXT NOT NULL DEFAULT '{}',
    credential_ref TEXT NOT NULL DEFAULT '',
    UNIQUE(instance_id, username)
);
CREATE TABLE service_bindings (
    id TEXT PRIMARY KEY,
    deployment_id TEXT NOT NULL REFERENCES deployment_targets(id) ON DELETE CASCADE,
    instance_id TEXT NOT NULL REFERENCES service_instances(id) ON DELETE RESTRICT,
    account_id TEXT NOT NULL REFERENCES service_accounts(id) ON DELETE RESTRICT,
    prefix TEXT NOT NULL,
    mapping_json TEXT NOT NULL DEFAULT '{}',
    UNIQUE(deployment_id, prefix)
);

CREATE TABLE service_observations (
    instance_id TEXT PRIMARY KEY REFERENCES service_instances(id) ON DELETE CASCADE,
    status TEXT NOT NULL CHECK (status IN ('deploying','ready','failed','unknown')),
    detail TEXT NOT NULL,
    checked_at TEXT NOT NULL
);

CREATE TABLE release_service_configurations (
    release_id TEXT PRIMARY KEY REFERENCES deployment_releases(id) ON DELETE CASCADE,
    binding_json TEXT NOT NULL,
    environment_envelope TEXT NOT NULL DEFAULT ''
);

ALTER TABLE database_connections ADD COLUMN source TEXT NOT NULL DEFAULT 'unspecified'
    CHECK (source IN ('unspecified','self_deployed','cloud'));
ALTER TABLE database_connections ADD COLUMN managed_instance_id TEXT REFERENCES managed_database_instances(id) ON DELETE SET NULL;

CREATE INDEX idx_service_nodes_server ON service_nodes(server_id);
CREATE INDEX idx_service_bindings_instance ON service_bindings(instance_id);

CREATE TRIGGER service_binding_environment_insert
BEFORE INSERT ON service_bindings
WHEN NOT EXISTS (
    SELECT 1 FROM service_instances s
    JOIN deployment_targets d ON d.id=NEW.deployment_id AND d.environment=s.environment
    JOIN service_accounts a ON a.id=NEW.account_id AND a.instance_id=s.id
    WHERE s.id=NEW.instance_id
)
BEGIN
    SELECT RAISE(ABORT, 'service binding must belong to the deployment environment');
END;

CREATE TRIGGER service_binding_environment_update
BEFORE UPDATE ON service_bindings
WHEN NOT EXISTS (
    SELECT 1 FROM service_instances s
    JOIN deployment_targets d ON d.id=NEW.deployment_id AND d.environment=s.environment
    JOIN service_accounts a ON a.id=NEW.account_id AND a.instance_id=s.id
    WHERE s.id=NEW.instance_id
)
BEGIN
    SELECT RAISE(ABORT, 'service binding must belong to the deployment environment');
END;

CREATE TRIGGER deployment_service_environment_update
BEFORE UPDATE OF environment ON deployment_targets
WHEN OLD.environment<>NEW.environment
    AND EXISTS (SELECT 1 FROM service_bindings b WHERE b.deployment_id=NEW.id)
BEGIN
    SELECT RAISE(ABORT, 'resolve service bindings before changing the deployment environment');
END;

CREATE TRIGGER service_instance_environment_update
BEFORE UPDATE OF environment ON service_instances
WHEN OLD.environment<>NEW.environment
    AND EXISTS (SELECT 1 FROM service_bindings b WHERE b.instance_id=NEW.id)
BEGIN
    SELECT RAISE(ABORT, 'resolve service bindings before changing the service environment');
END;
