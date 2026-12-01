package database_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"ideploy/internal/platform/database"
	"ideploy/migrations"
)

func TestOpenAppliesMigrationsIdempotently(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "ideploy.db")
	ctx := context.Background()

	first, err := database.Open(ctx, databasePath)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	var migrations int
	if err := first.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations").Scan(&migrations); err != nil {
		t.Fatalf("count migrations: %v", err)
	}
	if migrations != 35 {
		t.Fatalf("expected 35 applied migrations, got %d", migrations)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first database: %v", err)
	}

	second, err := database.Open(ctx, databasePath)
	if err != nil {
		t.Fatalf("reopen database: %v", err)
	}
	defer second.Close()

	if err := second.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations").Scan(&migrations); err != nil {
		t.Fatalf("count migrations after reopen: %v", err)
	}
	if migrations != 35 {
		t.Fatalf("migration was not idempotent: got %d rows", migrations)
	}
}

func TestUpgradePreservesLocalCredentialEnvelopes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		dropColumn bool
		removed    int
	}{
		{name: "early version 34", dropColumn: true},
		{name: "version 34 with cleanup flag", removed: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "credentials.db")
			legacy := openLegacyDatabase(t, ctx, path, 34)
			if _, err := legacy.ExecContext(ctx, `INSERT INTO local_credentials(ref,envelope,legacy_removed)
				VALUES('fixture', zeroblob(29), ?)`, tc.removed); err != nil {
				t.Fatal(err)
			}
			if tc.dropColumn {
				if _, err := legacy.ExecContext(ctx, "ALTER TABLE local_credentials DROP COLUMN legacy_removed"); err != nil {
					t.Fatal(err)
				}
			}
			if err := legacy.Close(); err != nil {
				t.Fatal(err)
			}
			upgraded, err := database.Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			defer upgraded.Close()
			var preserved bool
			var removed int
			err = upgraded.QueryRowContext(ctx, `SELECT envelope=zeroblob(29), legacy_removed
				FROM local_credentials WHERE ref='fixture'`).Scan(&preserved, &removed)
			if err != nil || !preserved || removed != tc.removed {
				t.Fatalf("after upgrade: envelope preserved=%t cleanup flag=%d error=%v", preserved, removed, err)
			}
		})
	}
}

func TestSharedJobSummaryIncludesOnlyNewJobsWithoutPayload(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	insert := `INSERT INTO jobs(id,type,payload,status,created_at,updated_at) VALUES(?, 'deployment.release', ?, 'queued','2026-01-01','2026-01-01')`
	if _, err := db.ExecContext(ctx, insert, "old", `{"local":"opaque"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO shared_sync_state(id,server_id,mode) VALUES(1,'server','shared')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, insert, "new", `{"local":"opaque"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE jobs SET status='running',progress=42 WHERE id='new'`); err != nil {
		t.Fatal(err)
	}
	var id, status string
	var progress, count int
	if err := db.QueryRowContext(ctx, `SELECT id,status,progress FROM shared_job_summaries`).Scan(&id, &status, &progress); err != nil {
		t.Fatal(err)
	}
	if id != "new" || status != "running" || progress != 42 {
		t.Fatalf("unexpected summary: %q %q %d", id, status, progress)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM shared_job_summaries WHERE id='old'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("old job leaked: %d %v", count, err)
	}
}

func openLegacyDatabase(t *testing.T, ctx context.Context, path string, lastVersion int) *sql.DB {
	t.Helper()
	legacy, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.ExecContext(ctx, "CREATE TABLE schema_migrations(version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	entries, err := migrations.Files.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		prefix, _, _ := strings.Cut(entry.Name(), "_")
		version, err := strconv.Atoi(prefix)
		if err != nil {
			t.Fatal(err)
		}
		if version > lastVersion {
			continue
		}
		contents, err := migrations.Files.ReadFile(entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := legacy.ExecContext(ctx, string(contents)); err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
		if _, err := legacy.ExecContext(ctx, "INSERT INTO schema_migrations VALUES(?, ?, '2026-10-21T00:00:00Z')", version, entry.Name()); err != nil {
			t.Fatal(err)
		}
	}
	return legacy
}

func TestUpgradeServiceCatalogPreservesExistingBindings(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "services-32.db")
	legacy := openLegacyDatabase(t, ctx, path, 32)
	_, err := legacy.ExecContext(ctx, `
		INSERT INTO projects(id,name,description,created_at,updated_at) VALUES('p','App','','now','now');
		INSERT INTO servers(id,name,host,port,ssh_user,created_at,updated_at) VALUES('s','Server','server.test',22,'tester','now','now');
		INSERT INTO deployment_targets(id,project_id,server_id,desired_state,environment,created_at,updated_at)
			VALUES('d','p','s','running','test','now','now');
		INSERT INTO service_instances(id,name,kind,environment,management,created_at)
			VALUES('redis','Cache','redis','test','registered','now');
		INSERT INTO service_nodes(id,instance_id,server_id,host,port,position) VALUES('node','redis','s','server.test',6379,0);
		INSERT INTO service_accounts(id,instance_id,username) VALUES('account','redis','fixture');
		INSERT INTO service_bindings(id,deployment_id,instance_id,account_id,prefix) VALUES('binding','d','redis','account','REDIS');
		INSERT INTO service_observations(instance_id,status,detail,checked_at) VALUES('redis','ready','fixture','now');
	`)
	if err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := database.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	var status string
	err = upgraded.QueryRowContext(ctx, `SELECT o.status FROM service_bindings b
		JOIN service_accounts a ON a.id=b.account_id
		JOIN service_nodes n ON n.instance_id=b.instance_id
		JOIN service_observations o ON o.instance_id=b.instance_id
		WHERE b.id='binding' AND a.id='account' AND n.id='node'`).Scan(&status)
	if err != nil || status != "ready" {
		t.Fatalf("existing binding after migration: status %q, error %v", status, err)
	}
	if _, err := upgraded.ExecContext(ctx, "UPDATE deployment_targets SET environment='production' WHERE id='d'"); err == nil {
		t.Fatal("environment guard stopped protecting the existing binding")
	}
}

func TestUpgradePreservesExistingAliDNSConnection(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.db")
	legacy := openLegacyDatabase(t, ctx, path, 14)
	_, err := legacy.ExecContext(ctx, "INSERT INTO dns_connections(id,name,access_key_id,credential_ref,created_at,updated_at) VALUES('old','Ali','AK-ID','keychain:alidns-access-key-secret:old','x','x')")
	if err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := database.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	var provider, ref string
	if err := upgraded.QueryRowContext(ctx, "SELECT provider,credential_ref FROM dns_connections WHERE id='old'").Scan(&provider, &ref); err != nil {
		t.Fatal(err)
	}
	if provider != "aliyun" || ref != "keychain:alidns-access-key-secret:old" {
		t.Fatalf("legacy connection changed: provider=%q ref=%q", provider, ref)
	}
}

func TestUpgradePreservesDeploymentReleaseRoutesAndDatabaseConnection(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy-deployments.db")
	legacy := openLegacyDatabase(t, ctx, path, 28)
	if _, err := legacy.ExecContext(ctx, `
		INSERT INTO projects(id,name,created_at,updated_at) VALUES('p','App','x','x');
		INSERT INTO servers(id,name,host,ssh_user,created_at,updated_at) VALUES('host','Host','host.invalid','deploy','x','x');
		INSERT INTO deployment_targets(id,project_id,server_id,created_at,updated_at,workload_kind,workload_name)
			VALUES('d','p','host','x','x','container','app');
		INSERT INTO deployment_releases(id,deployment_id,version,status,created_at) VALUES('r','d','1.0.0','succeeded','x');
		INSERT INTO deployment_publish_paths(deployment_id,fqdn,path_prefix,container_port,updated_at)
			VALUES('d','app.invalid','app',8080,'x');
		INSERT INTO database_connections(id,name,driver,host,port,database_name,username,credential_ref,created_at,updated_at)
			VALUES('db','People','postgres','db.invalid',5432,'people','reader','keychain:database-password:db','x','x')
	`); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := database.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	var environment, databaseEnvironment, imageTag, pathPrefix, keychainRef string
	err = upgraded.QueryRowContext(ctx, `
		SELECT d.environment,b.environment,r.image_tag,p.path_prefix,b.credential_ref
		FROM deployment_targets d
		JOIN deployment_releases r ON r.deployment_id=d.id
		JOIN deployment_publish_paths p ON p.deployment_id=d.id
		JOIN database_connections b ON b.id='db'
		WHERE d.id='d' AND r.id='r'
	`).Scan(&environment, &databaseEnvironment, &imageTag, &pathPrefix, &keychainRef)
	if err != nil || environment != "default" || databaseEnvironment != "default" || imageTag != "" ||
		pathPrefix != "app" || keychainRef != "keychain:database-password:db" {
		t.Fatalf("legacy associations changed: %q %q %q %q %q (%v)", environment, databaseEnvironment, imageTag, pathPrefix, keychainRef, err)
	}
}
