package sharedserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ideploy/internal/baseservice"
)

type baseServiceResource struct {
	Environment       string `json:"environment"`
	InstanceID        string `json:"instance_id"`
	ManagedInstanceID string `json:"managed_instance_id"`
	DeploymentID      string `json:"deployment_id"`
	AccountID         string `json:"account_id"`
	DatabaseID        string `json:"database_id"`
	ServerID          string `json:"server_id"`
	ReleaseID         string `json:"release_id"`
	Source            string `json:"source"`
	Driver            string `json:"driver"`
	Kind              string `json:"kind"`
	Management        string `json:"management"`
	Host              string `json:"host"`
	Port              int    `json:"port"`
	Position          int    `json:"position"`
	Username          string `json:"username"`
	Access            string `json:"access_json"`
	Prefix            string `json:"prefix"`
	Mapping           string `json:"mapping_json"`
}

func validateBaseServiceResources(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT kind,id,data FROM shared_resources WHERE deleted=false AND kind IN
		('r.service_instances','r.service_nodes','r.service_accounts','r.service_bindings','r.managed_databases',
		'r.managed_database_backups','r.databases','r.deployments','r.servers','r.releases','r.service_release_configurations')`)
	if err != nil {
		return err
	}
	defer rows.Close()
	items := map[string]map[string]baseServiceResource{}
	for rows.Next() {
		var kind, id string
		var raw []byte
		if err := rows.Scan(&kind, &id, &raw); err != nil {
			return err
		}
		var value baseServiceResource
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		if items[kind] == nil {
			items[kind] = map[string]baseServiceResource{}
		}
		items[kind][id] = value
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, database := range items["r.managed_databases"] {
		if _, ok := items["r.servers"][database.ServerID]; !ok || !baseservice.NamedEnvironment(database.Environment) {
			return errors.New("managed database requires an existing server and named environment")
		}
	}
	for _, backup := range items["r.managed_database_backups"] {
		if _, ok := items["r.managed_databases"][backup.InstanceID]; !ok {
			return errors.New("managed database backup requires an existing instance")
		}
	}
	for _, connection := range items["r.databases"] {
		if connection.ManagedInstanceID == "" {
			continue
		}
		instance, ok := items["r.managed_databases"][connection.ManagedInstanceID]
		if !ok || connection.Source != "self_deployed" || instance.Environment != connection.Environment || instance.Driver != connection.Driver {
			return errors.New("database connection must match its managed instance")
		}
	}
	if err := validateBaseServiceNodes(items); err != nil {
		return err
	}
	for _, account := range items["r.service_accounts"] {
		instance, ok := items["r.service_instances"][account.InstanceID]
		var access baseservice.Access
		if !ok || json.Unmarshal([]byte(account.Access), &access) != nil ||
			baseservice.ValidateAccount(instance.Kind, instance.Management, account.Username, access) != nil {
			return errors.New("service account must reference a valid instance and access configuration")
		}
	}
	for _, value := range items["r.service_bindings"] {
		instance, instanceOK := items["r.service_instances"][value.InstanceID]
		account, accountOK := items["r.service_accounts"][value.AccountID]
		target, targetOK := items["r.deployments"][value.DeploymentID]
		if !instanceOK || !accountOK || !targetOK || account.InstanceID != value.InstanceID || instance.Environment != target.Environment {
			return errors.New("service binding must belong to the deployment environment")
		}
		binding := baseservice.Binding{Prefix: value.Prefix}
		if err := json.Unmarshal([]byte(value.Mapping), &binding.Mapping); err != nil {
			return errors.New("invalid service binding variable mapping")
		}
		if _, err := binding.Validate(instance.Kind); err != nil {
			return err
		}
	}
	for _, value := range items["r.service_release_configurations"] {
		if _, ok := items["r.releases"][value.ReleaseID]; !ok {
			return errors.New("service snapshot requires an existing application release")
		}
	}
	return nil
}

func validateBaseServiceNodes(items map[string]map[string]baseServiceResource) error {
	nodes := map[string][]baseServiceResource{}
	for _, node := range items["r.service_nodes"] {
		if _, ok := items["r.service_instances"][node.InstanceID]; !ok || !baseservice.ValidHost(node.Host) || node.Port < 1 || node.Port > 65535 {
			return errors.New("invalid service node")
		}
		if node.ServerID != "" {
			if _, ok := items["r.servers"][node.ServerID]; !ok {
				return errors.New("service node must reference an existing server")
			}
		}
		nodes[node.InstanceID] = append(nodes[node.InstanceID], node)
	}
	for id, instance := range items["r.service_instances"] {
		if !baseservice.SupportsManagement(instance.Kind, instance.Management) || !baseservice.NamedEnvironment(instance.Environment) {
			return errors.New("invalid service type or environment")
		}
		group := nodes[id]
		if len(group) == 0 || len(group) > 32 {
			return errors.New("invalid service node count")
		}
		if instance.Management == baseservice.Registered {
			if instance.Kind != baseservice.Kafka && len(group) != 1 || instance.DatabaseID != "" {
				return errors.New("invalid registered service")
			}
			continue
		}
		if instance.Management != baseservice.Managed || len(group) != 1 || group[0].ServerID == "" {
			return errors.New("managed services require one managed node")
		}
		if instance.Kind == baseservice.Nacos {
			database, ok := items["r.databases"][instance.DatabaseID]
			if !ok || database.Driver != "postgres" || database.Environment != instance.Environment {
				return errors.New("Nacos database must belong to the service environment")
			}
		}
	}
	return nil
}
