package main

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"ideploy/internal/deployment"
	"ideploy/internal/platform/database"
	"ideploy/internal/project"
	"ideploy/internal/server"
)

func TestNativeDeploymentListShowsLatestSuccessForEachEnvironment(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(ctx, filepath.Join(t.TempDir(), "versions.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	service := &SystemService{deployments: deployment.NewStore(db), projects: project.NewStore(db), servers: server.NewStore(db)}
	projectValue, err := service.projects.Create(ctx, project.Input{
		Name: "Version fixture", SourceKind: project.SourceLocal, LocalPath: t.TempDir(),
	}, project.Inspection{})
	if err != nil {
		t.Fatal(err)
	}
	targets := make(map[string]string)
	for _, environment := range []string{"test", "production", "default"} {
		host, err := service.servers.Create(ctx, server.NewConnection{
			Name: environment, Host: environment + ".example", SSHUser: "deploy",
		})
		if err != nil {
			t.Fatal(err)
		}
		target, err := service.deployments.Create(ctx, deployment.Input{
			ProjectID: projectValue.ID, ServerID: host.ID, Environment: environment,
			WorkloadKind: "compose", WorkloadName: "api-" + environment,
		})
		if err != nil {
			t.Fatal(err)
		}
		targets[environment] = target.ID
	}
	seedRelease := func(id, environment, action, version, status, createdAt, envelope string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `INSERT INTO deployment_releases
			(id, deployment_id, action, version, status, created_at, manifest_envelope)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, id, targets[environment], action, version, status, createdAt, envelope); err != nil {
			t.Fatal(err)
		}
	}
	seedRelease("dev-success", "test", "deploy", "2.10.0", "succeeded", "2026-11-01T00:00:00Z", "unavailable-envelope-fixture")
	for index := 1; index <= 55; index++ {
		seedRelease(fmt.Sprintf("dev-failed-%d", index), "test", "deploy", fmt.Sprintf("2.11.%d", index),
			"failed", fmt.Sprintf("2026-11-02T00:00:%02dZ", index), "")
	}
	seedRelease("prod-queued", "production", "deploy", "2.9.0", "queued", "2026-11-01T00:00:00Z", "")
	seedRelease("legacy-success", "default", "deploy", "1.0.4", "succeeded", "2026-11-01T00:00:00Z", "")

	assertVersions := func(production string) {
		t.Helper()
		value, err := executeNativeCall(service, "ListDeployments", nil)
		if err != nil {
			t.Fatal(err)
		}
		views := value.([]DeploymentView)
		if len(views) != 3 {
			t.Fatalf("expected three configured environments, got %d", len(views))
		}
		want := map[string]string{"test": "2.10.0", "production": production, "default": "1.0.4"}
		for _, view := range views {
			if view.LatestSuccessfulVersion != want[view.Environment] {
				t.Errorf("%s latest successful version: got %q, want %q", view.Environment, view.LatestSuccessfulVersion, want[view.Environment])
			}
		}
	}
	assertVersions("")
	seedRelease("prod-success", "production", "deploy", "2.9.1", "succeeded", "2026-11-02T00:00:00Z", "")
	assertVersions("2.9.1")
	seedRelease("prod-newer", "production", "deploy", "2.10.0", "succeeded", "2026-11-02T00:00:00.000000001Z", "")
	assertVersions("2.10.0")
	seedRelease("prod-rollback", "production", "rollback", "2.9.1", "succeeded", "2026-11-02T00:00:00.000000001Z", "")
	assertVersions("2.9.1")
}
