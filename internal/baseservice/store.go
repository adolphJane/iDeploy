package baseservice

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var ErrNotFound = errors.New("基础服务不存在")

type Store struct{ db *sql.DB }

func NewStore(db *sql.DB) *Store { return &Store{db: db} }

const instanceQuery = `SELECT s.id,s.name,s.kind,s.environment,s.management,s.version,s.bind_ip,s.data_directory,
	COALESCE(s.database_id,''),s.cluster_id,s.ca_pem,s.credential_ref,s.created_at,
	COALESCE(o.status,CASE WHEN s.management='managed' THEN 'draft' ELSE 'unknown' END),
	COALESCE(o.detail,''),COALESCE(o.checked_at,''),
	(SELECT COUNT(*) FROM service_accounts a WHERE a.instance_id=s.id)
	FROM service_instances s LEFT JOIN service_observations o ON o.instance_id=s.id`

type scanner interface{ Scan(...any) error }

func scanInstance(row scanner) (Instance, error) {
	var value Instance
	err := row.Scan(&value.ID, &value.Name, &value.Kind, &value.Environment, &value.Management, &value.Version,
		&value.BindIP, &value.DataDirectory, &value.DatabaseID, &value.ClusterID, &value.CAPEM, &value.CredentialRef,
		&value.CreatedAt, &value.Status, &value.Detail, &value.CheckedAt, &value.AccountCount)
	if errors.Is(err, sql.ErrNoRows) {
		return Instance{}, ErrNotFound
	}
	return value, err
}

func (s *Store) List(ctx context.Context) ([]Instance, error) {
	rows, err := s.db.QueryContext(ctx, instanceQuery+" ORDER BY s.name COLLATE NOCASE,s.created_at")
	if err != nil {
		return nil, err
	}
	list := []Instance{}
	for rows.Next() {
		instance, err := scanInstance(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		list = append(list, instance)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].Nodes, err = s.nodes(ctx, list[i].ID)
		if err != nil {
			return nil, err
		}
	}
	return list, nil
}

func (s *Store) Get(ctx context.Context, id string) (Instance, error) {
	instance, err := scanInstance(s.db.QueryRowContext(ctx, instanceQuery+" WHERE s.id=?", id))
	if err != nil {
		return Instance{}, err
	}
	instance.Nodes, err = s.nodes(ctx, id)
	return instance, err
}

func (s *Store) nodes(ctx context.Context, id string) ([]Node, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,COALESCE(server_id,''),host,port FROM service_nodes WHERE instance_id=? ORDER BY position`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	nodes := []Node{}
	for rows.Next() {
		var node Node
		if err := rows.Scan(&node.ID, &node.ServerID, &node.Host, &node.Port); err != nil {
			return nil, err
		}
		nodes = append(nodes, node)
	}
	return nodes, rows.Err()
}

func (s *Store) Create(ctx context.Context, instance Instance) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO service_instances
		(id,name,kind,environment,management,version,bind_ip,data_directory,database_id,cluster_id,ca_pem,credential_ref,created_at)
		VALUES (?,?,?,?,?,?,?,?,NULLIF(?,''),?,?,?,?)`, instance.ID, instance.Name, instance.Kind, instance.Environment,
		instance.Management, instance.Version, instance.BindIP, instance.DataDirectory, instance.DatabaseID, instance.ClusterID, instance.CAPEM,
		instance.CredentialRef, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	if err := writeNodes(ctx, tx, instance.ID, instance.Nodes); err != nil {
		return err
	}
	return tx.Commit()
}

func writeNodes(ctx context.Context, tx *sql.Tx, id string, nodes []Node) error {
	for i, node := range nodes {
		nodeID, err := NewID()
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO service_nodes(id,instance_id,server_id,host,port,position) VALUES (?,?,NULLIF(?,''),?,?,?)`,
			nodeID, id, node.ServerID, node.Host, node.Port, i)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Update(ctx context.Context, id string, config Config) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if config.Management == Managed {
		if _, err := tx.ExecContext(ctx, "UPDATE service_instances SET name=? WHERE id=?", config.Name, id); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, "UPDATE service_instances SET name=?,version=?,ca_pem=? WHERE id=?", config.Name, config.Version, config.CAPEM, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM service_nodes WHERE instance_id=?", id); err != nil {
			return err
		}
		if err := writeNodes(ctx, tx, id, config.Nodes); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM service_observations WHERE instance_id=?", id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Observe(ctx context.Context, id, status, detail string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO service_observations(instance_id,status,detail,checked_at)
		VALUES(?,?,?,?) ON CONFLICT(instance_id) DO UPDATE SET status=excluded.status,detail=excluded.detail,checked_at=excluded.checked_at`,
		id, status, detail, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

func (s *Store) RecoverObservations(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "UPDATE service_observations SET status='unknown',detail='任务中断，请检测实例后重试' WHERE status='deploying'")
	return err
}

const accountQuery = "SELECT id,instance_id,username,access_json,credential_ref FROM service_accounts"

func scanAccount(row scanner) (Account, error) {
	var account Account
	var access string
	err := row.Scan(&account.ID, &account.InstanceID, &account.Username, &access, &account.CredentialRef)
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, errors.New("基础服务应用账号不存在")
	}
	if err != nil {
		return Account{}, err
	}
	return account, json.Unmarshal([]byte(access), &account.Access)
}

func (s *Store) Accounts(ctx context.Context, instanceID string) ([]Account, error) {
	rows, err := s.db.QueryContext(ctx, accountQuery+" WHERE instance_id=? ORDER BY username", instanceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Account{}
	for rows.Next() {
		item, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) Account(ctx context.Context, id string) (Account, error) {
	return scanAccount(s.db.QueryRowContext(ctx, accountQuery+" WHERE id=?", id))
}

func (s *Store) CreateAccount(ctx context.Context, account Account) error {
	access, err := json.Marshal(account.Access)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO service_accounts(id,instance_id,username,access_json,credential_ref) VALUES(?,?,?,?,?)`,
		account.ID, account.InstanceID, account.Username, string(access), account.CredentialRef)
	return err
}

func (s *Store) Bindings(ctx context.Context, deploymentID string) ([]Binding, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,deployment_id,instance_id,account_id,prefix,mapping_json
		FROM service_bindings WHERE deployment_id=? ORDER BY prefix`, deploymentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Binding{}
	for rows.Next() {
		var binding Binding
		var mapping string
		if err := rows.Scan(&binding.ID, &binding.DeploymentID, &binding.InstanceID, &binding.AccountID, &binding.Prefix, &mapping); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(mapping), &binding.Mapping); err != nil {
			return nil, err
		}
		result = append(result, binding)
	}
	return result, rows.Err()
}

func (s *Store) SetBinding(ctx context.Context, deploymentID string, binding Binding) error {
	id := binding.ID
	if id == "" {
		var err error
		id, err = NewID()
		if err != nil {
			return err
		}
	}
	mapping, err := json.Marshal(binding.Mapping)
	if err != nil {
		return err
	}
	return s.changeBinding(ctx, deploymentID, func(tx *sql.Tx) error {
		if binding.ID != "" {
			result, err := tx.ExecContext(ctx, `UPDATE service_bindings SET instance_id=?,account_id=?,prefix=?,mapping_json=? WHERE id=? AND deployment_id=?`,
				binding.InstanceID, binding.AccountID, binding.Prefix, string(mapping), id, deploymentID)
			return requireBinding(result, err)
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO service_bindings(id,deployment_id,instance_id,account_id,prefix,mapping_json) VALUES (?,?,?,?,?,?)`,
			id, deploymentID, binding.InstanceID, binding.AccountID, binding.Prefix, string(mapping))
		return err
	})
}

func (s *Store) DeleteBinding(ctx context.Context, deploymentID, id string) error {
	return s.changeBinding(ctx, deploymentID, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, "DELETE FROM service_bindings WHERE id=? AND deployment_id=?", id, deploymentID)
		return requireBinding(result, err)
	})
}

func requireBinding(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return errors.New("部署服务绑定不存在")
	}
	return err
}

func (s *Store) changeBinding(ctx context.Context, deploymentID string, change func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	update, err := tx.ExecContext(ctx, `UPDATE deployment_targets SET environment_revision=environment_revision+1, updated_at=?
		WHERE id=? AND NOT EXISTS (SELECT 1 FROM jobs WHERE lock_key='server:' || deployment_targets.server_id
			AND status IN ('queued','running','canceling'))`, time.Now().UTC().Format(time.RFC3339Nano), deploymentID)
	if err != nil {
		return err
	}
	if count, err := update.RowsAffected(); err != nil {
		return err
	} else if count == 0 {
		return errors.New("部署目标不存在或服务器有未完成任务")
	}
	if err := change(tx); err != nil {
		if strings.Contains(err.Error(), "service binding must belong") {
			return errors.New("服务和账号必须属于部署目标所用环境")
		}
		return err
	}
	return tx.Commit()
}

func (s *Store) References(ctx context.Context, id string) ([]Reference, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT d.id,p.name,d.environment FROM deployment_targets d
		JOIN projects p ON p.id=d.project_id
		LEFT JOIN service_bindings b ON b.deployment_id=d.id
		LEFT JOIN database_connections c ON c.id=d.database_connection_id
		WHERE b.instance_id=? OR c.managed_instance_id=? ORDER BY p.name`, id, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := []Reference{}
	for rows.Next() {
		var reference Reference
		if err := rows.Scan(&reference.ID, &reference.Name, &reference.Environment); err != nil {
			return nil, err
		}
		values = append(values, reference)
	}
	return values, rows.Err()
}

func (s *Store) Delete(ctx context.Context, id string) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM service_instances WHERE id=?
		AND NOT EXISTS(SELECT 1 FROM service_bindings WHERE instance_id=service_instances.id)
		AND NOT EXISTS(SELECT 1 FROM jobs WHERE type='service.instance'
			AND json_extract(payload,'$.instanceId')=service_instances.id AND status IN ('queued','running','canceling'))`, id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return errors.New("实例仍有应用绑定或未完成的任务")
	}
	return err
}

func (s *Store) SaveReleaseConfiguration(ctx context.Context, releaseID, bindings, envelope string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO release_service_configurations(release_id,binding_json,environment_envelope)
		VALUES(?,?,?) ON CONFLICT(release_id) DO UPDATE SET binding_json=excluded.binding_json,environment_envelope=excluded.environment_envelope`,
		releaseID, bindings, envelope)
	return err
}

func (s *Store) ReleaseConfiguration(ctx context.Context, releaseID string) (bindings, envelope string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT binding_json,environment_envelope FROM release_service_configurations WHERE release_id=?`, releaseID).Scan(&bindings, &envelope)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("读取发布的服务绑定: %w", err)
	}
	return bindings, envelope, nil
}
