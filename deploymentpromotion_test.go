package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"ideploy/internal/deployment"
	"ideploy/internal/domain"
	"ideploy/internal/job"
	"ideploy/internal/platform/database"
	"ideploy/internal/platform/paths"
	"ideploy/internal/server"
)

func TestPromotionPersistsFormalTargetAndRecoversSubmission(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(ctx, filepath.Join(t.TempDir(), "promotion.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, statement := range []string{
		`INSERT INTO projects(id,name,created_at,updated_at) VALUES('project','API','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
		`INSERT INTO servers(id,name,host,port,ssh_user,created_at,updated_at) VALUES
		  ('dev','Development','dev.example',22,'tester','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'),
		  ('prod','Production','prod.example',22,'tester','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
		`INSERT INTO registry_connections(id,name,kind,endpoint,username,created_at,updated_at)
		  VALUES('registry','Fixture','oci','https://registry.example','test','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
		`INSERT INTO internal_ingresses(fqdn,server_id,gateway_port,status,updated_at)
		  VALUES('prod.example','prod',8766,'ready','2026-01-01T00:00:00Z')`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}

	deployments, jobs := deployment.NewStore(db), job.NewStore(db)
	domains := domain.NewStore(db)
	service := &SystemService{db: db, store: jobs, deployments: deployments, servers: server.NewStore(db), runner: job.NewRunner(jobs, nil), paths: paths.AppPaths{DataDir: t.TempDir()}}
	dev, err := deployments.Create(ctx, deployment.Input{
		ProjectID: "project", ServerID: "dev", Environment: "test", WorkloadKind: "container", WorkloadName: "test-api",
		ContainerPorts: []string{"18080:8080"},
	})
	if err != nil {
		t.Fatal(err)
	}
	prod, err := deployments.Create(ctx, deployment.Input{
		ProjectID: "project", ServerID: "prod", Environment: "production", WorkloadKind: "container", WorkloadName: "prod-api",
		ContainerPorts: []string{"28080:8080"},
	})
	if err != nil {
		t.Fatal(err)
	}
	source, err := deployments.CreateRelease(ctx, deployment.ReleaseInput{DeploymentID: dev.ID, RegistryID: "registry", Version: "1.2.0"})
	if err != nil {
		t.Fatal(err)
	}
	image := "registry.example/app@sha256:" + strings.Repeat("a", 64)
	if err := deployments.UpdateRelease(ctx, source.ID, deployment.ReleaseSucceeded, "", image, "commit", ""); err != nil {
		t.Fatal(err)
	}
	if err := domains.SaveReleasePathIntent(ctx, source.ID, domain.PublishPath{
		DeploymentID: dev.ID, FQDN: "dev.example", PathPrefix: "/api/", ContainerPort: 8080,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := domains.SavePathRouteDraft(ctx, domain.PathRoute{
		DeploymentID: prod.ID, FQDN: "prod.example", PathPrefix: "/api/", ContainerPort: 8080,
	}); err != nil {
		t.Fatal(err)
	}
	candidate, err := service.GetDeploymentPromotion("project")
	if err != nil || !candidate.Enabled || candidate.ProductionURL != "https://prod.example/api/" || candidate.ProductionRelease != "" {
		t.Fatalf("formal first publish: %+v, %v", candidate, err)
	}
	input := DeploymentPromotionInput{ProjectID: "project", SourceReleaseID: source.ID,
		Configuration: candidate.Configuration, RequestID: "promotion-request-01"}
	invalid := input
	invalid.Configuration, invalid.RequestID = "stale", "promotion-request-02"
	if _, err := service.PromoteDeployment(invalid); err == nil {
		t.Fatal("stale confirmation submitted")
	}
	first, err := service.PromoteDeployment(input)
	if err != nil || first.ID == "" || first.LockKey != "server:prod" {
		t.Fatalf("formal receipt: %+v, %v", first, err)
	}
	dup, err := service.PromoteDeployment(input)
	if err != nil || dup.ID != first.ID {
		t.Fatalf("duplicate receipt: %+v, %v", dup, err)
	}
	formal, err := deployments.ListReleases(ctx, prod.ID, 10)
	if err != nil || len(formal) != 1 || formal[0].PromotedFromID != source.ID || formal[0].JobID != first.ID {
		t.Fatalf("formal release provenance: %+v, %v", formal, err)
	}
	route, err := domains.GetReleasePathIntent(ctx, formal[0].ID)
	if err != nil || route.FQDN != "prod.example" || route.DeploymentID != prod.ID {
		t.Fatalf("formal route: %+v, %v", route, err)
	}
	if err := db.QueryRowContext(ctx, "UPDATE control_operations SET status='running',response_json='' WHERE id=? RETURNING id", input.RequestID).Scan(new(string)); err != nil {
		t.Fatal(err)
	}
	if err := recoverInterruptedControlOperations(ctx, db); err != nil {
		t.Fatal(err)
	}
	recovered, err := service.PromoteDeployment(input)
	if err != nil || recovered.ID != first.ID {
		t.Fatalf("recovered receipt: %+v, %v", recovered, err)
	}
	if err := jobs.RequestCancel(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	cancelled, err := deployments.GetRelease(ctx, formal[0].ID)
	if err != nil || cancelled.Status != deployment.ReleaseCanceled {
		t.Fatalf("queued promotion did not cancel: %+v, %v", cancelled, err)
	}
	retry, err := service.GetDeploymentPromotion("project")
	if err != nil || !retry.Enabled {
		t.Fatalf("pre-artifact cancellation could not be resubmitted: %+v, %v", retry, err)
	}
}

func TestPinComposeRuntimeUsesFormalConfigurationAndExactDevelopmentImages(t *testing.T) {
	api := "registry.example:5000/app/api@sha256:" + strings.Repeat("a", 64)
	worker := "registry.example:5000/app/worker@sha256:" + strings.Repeat("b", 64)
	images := map[string]string{"api": api, "worker": worker}
	config := `{"name":"formal","services":{"api":{"image":"registry.example:5000/app/api:new","environment":{"DB_HOST":"prod-db","LITERAL":"$value"},
	"ports":[{"target":8080,"published":"28080","protocol":"tcp"}],"volumes":[{"type":"volume","source":"prod","target":"/data"}]},
	"worker":{"image":"registry.example:5000/app/worker:placeholder"}},"volumes":{"prod":{"name":"formal-data"}}}`
	manifest, err := pinComposeRuntime(config, images, "api", 8080)
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{api, worker, "prod-db", "formal-data", "$$value", "28080"} {
		if !strings.Contains(manifest, required) {
			t.Fatalf("missing %q in formal manifest: %s", required, manifest)
		}
	}
	for _, incompatible := range []string{
		strings.Replace(config, "/app/worker", "/app/unrelated", 1),
		strings.Replace(config, `"worker":`, `"missing":`, 1),
		strings.Replace(config, `"target":8080`, `"target":9090`, 1),
	} {
		if _, err := pinComposeRuntime(incompatible, images, "api", 8080); err == nil {
			t.Fatalf("accepted incompatible runtime configuration: %s", incompatible)
		}
	}
	if _, err := composeRuntimeDocument([]byte("include: ../development.yml\nservices: {}\n")); err == nil {
		t.Fatal("runtime configuration could import files outside the formal template")
	}
}

func TestComposeRuntimeMismatchKeepsAlreadyPushedVersionReserved(t *testing.T) {
	ctx := context.Background()
	_, store, target := newComposeTestStore(t, t.TempDir())
	release, err := store.CreateRelease(ctx, deployment.ReleaseInput{DeploymentID: target.ID, Version: "1.2.0"})
	if err != nil {
		t.Fatal(err)
	}
	image := "compose:" + target.WorkloadName + ":" + release.Version
	artifact := `{"services":{"api":{"image":"registry.example/api@sha256:` + strings.Repeat("a", 64) + `"}}}`
	config := `{"services":{"api":{"image":"registry.example/unrelated:1.2.0"}}}`
	if _, err := snapshotPushedComposeRuntime(ctx, store, release.ID, target, image, "source", artifact, config, domain.PublishPath{}); err == nil {
		t.Fatal("runtime template with a different image repository was accepted")
	}
	if err := store.UpdateRelease(ctx, release.ID, deployment.ReleaseFailed, "runtime mismatch", "", "", ""); err != nil {
		t.Fatal(err)
	}
	failed, err := store.GetRelease(ctx, release.ID)
	if err != nil || failed.ImageRef != image || failed.Manifest != "" || validateRollbackArtifact(failed.ImageRef, failed.Manifest) == nil {
		t.Fatalf("pushed image was lost or treated as a deployable runtime: %+v, %v", failed, err)
	}
	if err := deployment.ValidateRetryVersion(release.Version, []deployment.Release{failed}); err == nil {
		t.Fatal("a retry could rebuild an already pushed version")
	}
}

func TestPromotionPreservesVersionAndExistingHistory(t *testing.T) {
	source := deployment.Release{ID: "source", Version: "1.10.0"}
	if _, _, err := validatePromotionHistory(source, []deployment.Release{{Version: "1.9.0", Status: deployment.ReleaseSucceeded}}); err != nil {
		t.Fatal(err)
	}
	for _, previous := range []deployment.Release{
		{Version: "v1.10.0", Status: deployment.ReleaseSucceeded},
		{Version: "1.11.0", Status: deployment.ReleaseFailed},
		{Version: "1.9.0", Status: deployment.ReleaseDeploying},
		{Version: "1.10.0", Action: "deploy", Status: deployment.ReleaseFailed, PromotedFromID: "different-source", ImageRef: "locked"},
	} {
		if _, _, err := validatePromotionHistory(source, []deployment.Release{previous}); err == nil {
			t.Fatalf("accepted conflicting history: %+v", previous)
		}
	}
	_, resume, err := validatePromotionHistory(source, []deployment.Release{{
		Version: "1.10.0", Action: "deploy", Status: deployment.ReleaseFailed, PromotedFromID: source.ID, ImageRef: "locked",
	}})
	if err != nil || !resume {
		t.Fatalf("reconfirming a failed promotion should reuse the same development artifact: %v", err)
	}
}

func TestPromotionFingerprintTracksFormalServerAndRuntimeChanges(t *testing.T) {
	candidate := promotionCandidate{production: deployment.Target{ID: "prod", Environment: "production"}}
	fingerprint := func(host, template string) string {
		t.Helper()
		hash, err := promotionFingerprint(candidate, "db.example", template, server.Connection{Host: host}, domain.InternalIngress{})
		if err != nil {
			t.Fatal(err)
		}
		return hash
	}
	first := fingerprint("one.example", "template1")
	if first == fingerprint("two.example", "template1") || first == fingerprint("one.example", "template2") {
		t.Fatal("promotion confirmation ignored changes to the destination")
	}
}
