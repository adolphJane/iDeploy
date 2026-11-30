package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ideploy/internal/databasebrowser"
	"ideploy/internal/deployment"
	"ideploy/internal/server"
)

// The opt-in test uses dedicated loopback registry, containers, and network.
func TestPromotionDockerArtifacts(t *testing.T) {
	if os.Getenv("IDEPLOY_PROMOTION_DOCKER_TEST") != "1" {
		t.Skip("set IDEPLOY_PROMOTION_DOCKER_TEST=1 to test with a local Docker daemon")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	work := t.TempDir()
	suffix := fmt.Sprintf("ideploy-promotion-%d", time.Now().UnixNano())
	dockerPath, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	dind := suffix + "-daemon"
	command := func(inner bool, args ...string) []string {
		if inner {
			return append([]string{"exec", "-i", dind, "docker"}, args...)
		}
		return args
	}
	runDocker := func(inner bool, args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(ctx, dockerPath, command(inner, args...)...).CombinedOutput()
		if err != nil {
			detail := string(out)
			if len(detail) > 3000 {
				detail = detail[len(detail)-3000:]
			}
			t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, detail)
		}
		return strings.TrimSpace(string(out))
	}
	run := func(args ...string) string {
		t.Helper()
		return runDocker(true, args...)
	}
	cleanupOuter := func(args ...string) {
		t.Cleanup(func() {
			deadline, stop := context.WithTimeout(context.Background(), 20*time.Second)
			defer stop()
			if out, err := exec.CommandContext(deadline, dockerPath, args...).CombinedOutput(); err != nil {
				t.Logf("docker cleanup %s: %v %s", strings.Join(args, " "), err, out)
			}
		})
	}
	write := func(file, contents string) string {
		t.Helper()
		name := filepath.Join(work, file)
		if err := os.WriteFile(name, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		return name
	}
	runDocker(false, "network", "create", suffix)
	cleanupOuter("network", "rm", suffix)
	runDocker(false, "run", "--pull=never", "-d", "--name", suffix+"-registry", "--network", suffix,
		"--network-alias", "fixture-registry", "registry:2")
	cleanupOuter("rm", "-fv", suffix+"-registry")
	runDocker(false, "run", "--pull=never", "-d", "--privileged", "--name", dind, "--network", suffix,
		"-e", "DOCKER_TLS_CERTDIR=", "docker:27-dind", "--host=unix:///var/run/docker.sock", "--insecure-registry=fixture-registry:5000")
	cleanupOuter("rm", "-fv", dind)
	for attempt := 0; ; attempt++ {
		if exec.CommandContext(ctx, dockerPath, command(true, "info")...).Run() == nil {
			break
		}
		if attempt == 60 || ctx.Err() != nil {
			t.Fatalf("fixture Docker daemon did not start: %s", runDocker(false, "logs", dind))
		}
		time.Sleep(250 * time.Millisecond)
	}
	save := exec.CommandContext(ctx, dockerPath, "save", "nginx:alpine", "postgres:16-alpine")
	archive, err := save.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	load := exec.CommandContext(ctx, dockerPath, command(true, "load")...)
	load.Stdin = archive
	if err := save.Start(); err != nil {
		t.Fatal(err)
	}
	output, loadErr := load.CombinedOutput()
	_ = archive.Close()
	if saveErr := save.Wait(); loadErr != nil || saveErr != nil {
		t.Fatalf("load cached image fixtures: %v, %v, %s", saveErr, loadErr, output)
	}

	repository := "fixture-registry:5000/" + suffix
	apiTag, dbTag := repository+"/api:1.2.0", repository+"/worker:1.2.0"
	build := exec.CommandContext(ctx, dockerPath, command(true, "build", "-t", apiTag, "-")...)
	build.Stdin = strings.NewReader("FROM nginx:alpine\nRUN mkdir -p /usr/share/nginx/html/api && echo verified > /usr/share/nginx/html/api/index.html\n")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fixture image: %v, %s", err, out)
	}
	run("tag", "postgres:16-alpine", dbTag)

	images := map[string]string{}
	for service, tag := range map[string]string{"api": apiTag, "worker": dbTag} {
		pinned, err := pinnedPushReference(composeImageRepository(tag), run("push", tag))
		if err != nil {
			t.Fatal(err)
		}
		run("pull", pinned)
		images[service] = pinned
	}

	run("network", "create", suffix)
	for _, env := range []string{"development", "production"} {
		name := suffix + "-" + env + "-db"
		run("run", "--pull=never", "-d", "--name", name, "--network", suffix,
			"-e", "POSTGRES_USER=fixture", "-e", "POSTGRES_DB="+env,
			"-e", "POSTGRES_HOST_AUTH_METHOD=trust", "postgres:16-alpine")
		for attempt := 0; ; attempt++ {
			if exec.CommandContext(ctx, dockerPath, command(true, "exec", name, "pg_isready", "-h", "127.0.0.1", "-U", "fixture", "-d", env)...).Run() == nil {
				break
			}
			if attempt == 30 || ctx.Err() != nil {
				t.Fatal("fixture database did not start")
			}
			time.Sleep(250 * time.Millisecond)
		}
	}

	service, store, dev := newComposeTestStore(t, work)
	service.deployments = store
	service.databases = databasebrowser.NewStore(service.db)
	var formalTarget deployment.Target
	var formalSnapshot string
	for _, entry := range []struct {
		name, env, serverID string
	}{
		{"development", "test", dev.ServerID},
		{"production", "production", "formal-server"},
	} {
		if entry.env == "production" {
			if _, err := service.db.ExecContext(ctx, `INSERT INTO servers(id,name,host,ssh_user,created_at,updated_at)
				VALUES('formal-server','Formal','formal.example','tester','2026-01-01','2026-01-01')`); err != nil {
				t.Fatal(err)
			}
		}
		db, err := service.databases.Create(ctx, databasebrowser.NewConnection{
			Name: entry.name, Environment: entry.env, Driver: databasebrowser.DriverPostgres,
			Host: suffix + "-" + entry.name + "-db", DatabaseName: entry.name, Username: "browser",
		})
		if err != nil {
			t.Fatal(err)
		}
		projectName := suffix + "-" + entry.name
		template := entry.name + ".compose.yml"
		config := deployment.Input{ProjectID: dev.ProjectID, ServerID: entry.serverID, Environment: entry.env, WorkloadKind: "compose",
			WorkloadName: projectName, DatabaseConnectionID: &db.ID, ComposeRuntimePath: &template}
		var target deployment.Target
		if entry.env == "test" {
			if err := store.Configure(ctx, dev.ID, config); err != nil {
				t.Fatal(err)
			}
			target, err = store.Get(ctx, dev.ID)
		} else {
			target, err = store.Create(ctx, config)
		}
		if err != nil {
			t.Fatal(err)
		}
		write(template, fmt.Sprintf(`services:
  api:
    image: %s:unused
    ports: ["127.0.0.1::80"]
    volumes: ["data:/test-data"]
  worker:
    image: %s:unused
    entrypoint: ["sleep", "600"]
    environment:
      PGHOST: ${IDEPLOY_DATABASE_HOST:?missing host}
      PGPORT: ${IDEPLOY_DATABASE_PORT:?missing port}
      PGDATABASE: ${IDEPLOY_DATABASE_NAME:?missing database}
      PGUSER: fixture
networks:
  default:
    external: true
    name: %s
volumes:
  data: {}
`, composeImageRepository(apiTag), composeImageRepository(dbTag), suffix))
		snapshot, err := service.renderComposeRuntime(ctx, target, work, "1.2.0", "/api/", images, "", 0, "")
		if err != nil {
			t.Fatal(err)
		}
		up := exec.CommandContext(ctx, dockerPath, command(true, "compose", "-p", projectName, "-f", "-", "up", "-d", "--wait")...)
		up.Stdin = strings.NewReader(snapshot)
		if out, err := up.CombinedOutput(); err != nil {
			t.Fatalf("deploy %s Compose snapshot: %v, %s", entry.env, err, out)
		}
		containerID := func(service string) string {
			return run("ps", "-q", "--filter", "label=com.docker.compose.project="+projectName,
				"--filter", "label=com.docker.compose.service="+service)
		}
		worker := containerID("worker")
		if name := run("exec", worker, "psql", "-Atc", "select current_database()"); name != entry.name {
			t.Fatalf("worker reached %q, want %q", name, entry.name)
		}
		api := containerID("api")
		if image := run("inspect", "--format", "{{.Config.Image}}", api); image != images["api"] {
			t.Fatalf("service used %q instead of %q", image, images["api"])
		}
		if volume := run("inspect", "--format", "{{(index .Mounts 0).Name}}", api); volume != projectName+"_data" {
			t.Fatalf("service used unexpected volume %q", volume)
		}
		address := run("port", api, "80/tcp")
		body := runDocker(false, "exec", dind, "wget", "-qO-", "http://"+address+"/api/")
		if body != "verified" {
			t.Fatalf("published endpoint: %q", body)
		}
		if entry.env == "production" {
			formalTarget, formalSnapshot = target, snapshot
			run("run", "--name", suffix+"-single", "--network", suffix, "-d", "--entrypoint", "sleep",
				"-e", "PGHOST="+suffix+"-production-db", "-e", "PGUSER=fixture", "-e", "PGDATABASE=production",
				images["worker"], "600")
			if name := run("exec", suffix+"-single", "psql", "-Atc", "select current_database()"); name != "production" {
				t.Fatalf("single container reached %q", name)
			}
		}
	}

	ackMarker := filepath.Join(work, "compose-up-ack-dropped")
	cancelMarker := filepath.Join(work, "compose-up-cancel")
	ssh := write("ssh", fmt.Sprintf(`#!/bin/sh
for command do :; done
case "$command" in
  *"IMAGE_TAG='1.3.0'"*"up -d"*)
    %q exec -i %q /bin/sh -c "$command" || exit $?
    touch %q
    exit 42 ;;
  *"IMAGE_TAG='1.4.0'"*"up -d"*)
    %q exec -i %q /bin/sh -c "$command" || exit $?
    touch %q
    exec sleep 20 ;;
esac
exec %q exec -i %q /bin/sh -c "$command"
`, dockerPath, dind, ackMarker, dockerPath, dind, cancelMarker, dockerPath, dind))
	if err := os.Chmod(ssh, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", work+string(os.PathListSeparator)+os.Getenv("PATH"))
	setComposeTestKeychain(t, work)
	remote := server.NewRemote()
	host := server.Connection{ID: formalTarget.ServerID, Host: "fixture.example", Port: 22, SSHUser: "fixture"}
	target := deployment.Target{WorkloadKind: "container", WorkloadName: suffix + "-single"}
	if _, err := verifyPromotionRuntime(ctx, remote, host, target,
		deployment.Release{ID: "fixture", ImageRef: images["worker"]}, true); err != nil {
		t.Fatalf("running digest verification: %v", err)
	}

	previous, err := store.CreateRelease(ctx, deployment.ReleaseInput{DeploymentID: formalTarget.ID, Version: "1.2.0"})
	if err != nil {
		t.Fatal(err)
	}
	oldImage := "compose:" + formalTarget.WorkloadName + ":1.2.0"
	if err := store.UpdateRelease(ctx, previous.ID, deployment.ReleaseSucceeded, "", oldImage, "", formalSnapshot); err != nil {
		t.Fatal(err)
	}
	failed, err := store.CreateRelease(ctx, deployment.ReleaseInput{
		DeploymentID: formalTarget.ID, Version: "1.3.0", PromotedFromID: "development-release",
	})
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(formalSnapshot, `"PGDATABASE":"production"`, `"PGDATABASE":"unavailable"`, 1)
	if formalSnapshot == changed {
		t.Fatal("test did not change the formal worker environment")
	}
	failedImage := "compose:" + formalTarget.WorkloadName + ":1.3.0"
	err = service.deployAndCheckCompose(ctx, store, failed, formalTarget, host, "docker-test-formal-job",
		discardJobReporter{}, remote, failedImage, "", changed, "fixture")
	if _, statErr := os.Stat(ackMarker); statErr != nil || err == nil || !strings.Contains(err.Error(), "已恢复上一版 Compose 配置") {
		t.Fatalf("expected restoration after losing a successful docker compose up response: %v, %v", err, statErr)
	}
	verifyRestored := func() {
		t.Helper()
		worker := run("ps", "-q", "--filter", "label=com.docker.compose.project="+formalTarget.WorkloadName,
			"--filter", "label=com.docker.compose.service=worker")
		if name := run("exec", worker, "psql", "-Atc", "select current_database()"); name != "production" {
			t.Fatalf("restored worker reached %q", name)
		}
	}
	verifyRestored()

	canceled, err := store.CreateRelease(ctx, deployment.ReleaseInput{
		DeploymentID: formalTarget.ID, Version: "1.4.0", PromotedFromID: "development-release",
	})
	if err != nil {
		t.Fatal(err)
	}
	cancelCtx, cancelDeploy := context.WithCancel(ctx)
	defer cancelDeploy()
	cancelledAfterUpdate := make(chan bool, 1)
	go func() {
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-cancelCtx.Done():
				cancelledAfterUpdate <- false
				return
			case <-ticker.C:
				if _, err := os.Stat(cancelMarker); err == nil {
					cancelDeploy()
					cancelledAfterUpdate <- true
					return
				}
			}
		}
	}()
	err = service.deployAndCheckCompose(cancelCtx, store, canceled, formalTarget, host, "docker-test-cancel-job",
		discardJobReporter{}, remote, "compose:"+formalTarget.WorkloadName+":1.4.0", "", changed, "fixture")
	cancelDeploy()
	if !<-cancelledAfterUpdate || err == nil || !strings.Contains(err.Error(), "已恢复上一版 Compose 配置") {
		t.Fatalf("expected restoration after cancellation during docker compose up: %v", err)
	}
	verifyRestored()

	rollback, err := store.CreateRelease(ctx, deployment.ReleaseInput{
		DeploymentID: formalTarget.ID, Action: "rollback", RollbackToID: previous.ID, Version: previous.Version,
		Manifest: formalSnapshot, ImageRef: oldImage,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.deployAndCheckCompose(ctx, store, rollback, formalTarget, host, "docker-test-rollback-job",
		discardJobReporter{}, remote, oldImage, "", formalSnapshot, "fixture"); err != nil {
		t.Fatalf("formal rollback: %v", err)
	}
	verifyRestored()
}
