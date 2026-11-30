package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"ideploy/internal/baseservice"
	"ideploy/internal/platform/paths"
	"ideploy/internal/server"
	"ideploy/internal/sharedworkspace"
)

func TestDockerBaseServiceClientEndpoints(t *testing.T) {
	host := server.Connection{ID: "server", Host: "docker.example.test"}
	for _, test := range []struct {
		name, image, ports, kind string
		endpoints                []string
	}{
		{"Harbor mirror and dual-stack wildcard", "harbor.example.test:5000/proxy/library/redis:8.2@sha256:digest", "0.0.0.0:16379->6379/tcp, [::]:16379->6379/tcp", baseservice.Redis, []string{"docker.example.test:16379"}},
		{"Kafka published listeners", "apache/kafka:4.4.0", "10.12.0.2:19092->9092/tcp, 10.12.0.2:19093->9093/tcp", baseservice.Kafka, []string{"10.12.0.2:19092", "10.12.0.2:19093"}},
		{"Nacos HTTP endpoint in a range", "nacos/nacos-server:v3.3.0", "[fd00::8]:18847-18849->8847-8849/tcp, 0.0.0.0:19848->9848/tcp", baseservice.Nacos, []string{"[fd00::8]:18848"}},
		{"PostgreSQL through a registry mirror", "mirror.example.test/library/postgres:16-alpine", "0.0.0.0:15432->5432/tcp", baseservice.Postgres, []string{"docker.example.test:15432"}},
		{"ZooKeeper client port only", "confluentinc/cp-zookeeper:7.9.0", "0.0.0.0:12181->2181/tcp, 0.0.0.0:12888->2888/tcp, 3888/tcp, 8080/tcp", baseservice.ZooKeeper, []string{"docker.example.test:12181"}},
		{"only local listeners", "redis:latest", "127.0.0.1:6379->6379/tcp, [::1]:6379->6379/tcp", baseservice.Redis, nil},
		{"only exposed ports", "redis:latest", "0.0.0.0:6379->6379/udp, 6379/tcp", baseservice.Redis, nil},
		{"similarly named application", "example.test/team/kafka-exporter:1.0", "0.0.0.0:9092->9092/tcp", "", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			container := server.Container{ID: "container-id", Name: "container", State: "running", Image: test.image, Ports: test.ports}
			candidate, found := dockerBaseServiceCandidate(host, container)
			if found != (test.kind != "") || candidate.Kind != test.kind {
				t.Fatalf("unexpected service recognition: %v, kind %q", found, candidate.Kind)
			}
			var endpoints []string
			for _, node := range candidate.Endpoints {
				endpoints = append(endpoints, node.Address())
			}
			if !reflect.DeepEqual(endpoints, test.endpoints) {
				t.Fatalf("service endpoints = %v, want %v", endpoints, test.endpoints)
			}
		})
	}
}

func TestRegisterDockerBaseServiceReusesTheCatalogRecord(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	service := NewSystemService()
	if err := service.startWithPaths(ctx, false, paths.AppPaths{
		DataDir: root, CacheDir: filepath.Join(root, "cache"),
		LogDir: filepath.Join(root, "logs"), DatabasePath: filepath.Join(root, "ideploy.db"),
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.close() })
	const serverID = "server"
	if _, err := service.db.ExecContext(ctx, `INSERT INTO servers(id,name,host,port,ssh_user,created_at,updated_at) VALUES
		(?, 'Dev', 'docker.example.test', 22, 'fixture', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, serverID); err != nil {
		t.Fatal(err)
	}
	servers, _ := service.serverStore()
	host, err := servers.Get(ctx, serverID)
	if err != nil {
		t.Fatal(err)
	}
	deployments, _ := service.deploymentStore()
	containers := []server.Container{
		{ID: "original", Name: "redis", State: "running", Image: "redis:8.2", Ports: "0.0.0.0:16379->6379/tcp"},
		{ID: "stopped", Name: "redis-stopped", State: "exited", Image: "redis:8.2"},
		{ID: "manual", Name: "nacos", State: "running", Image: "nacos/nacos-server:v3.3.0", Ports: "0.0.0.0:8848->8848/tcp"},
	}
	manual, err := service.CreateBaseService(baseservice.Config{
		Name: "Existing Nacos", Kind: baseservice.Nacos, Environment: "test", Management: baseservice.Registered,
		Nodes: []baseservice.Node{{Host: "docker.example.test", Port: 8848}},
	})
	if err != nil {
		t.Fatal(err)
	}
	candidates, err := service.dockerBaseServiceCandidates(ctx, host, containers)
	if err != nil || len(candidates) != 1 || candidates[0].ID != "original" {
		t.Fatalf("available containers = %v, error = %v", candidates, err)
	}
	if err := deployments.SaveSnapshot(ctx, serverID, containers); err != nil {
		t.Fatal(err)
	}
	config := baseservice.Config{
		Name: "Shared Cache", Kind: baseservice.Redis, Environment: "production",
		Nodes: []baseservice.Node{{ServerID: serverID, Host: "redis.internal.test", Port: 26379}},
	}
	if _, err := service.db.ExecContext(ctx, `INSERT INTO shared_sync_state(id,server_id,device_id,mode,cursor)
		VALUES(1,?,'fixture-device','shared',0)`, serverID); err != nil {
		t.Fatal(err)
	}
	// No shared server credential is available in this workspace. A local
	// registration must succeed without a remote version check or upload.
	request, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	result, err := executeNativeCall(service, "RegisterDockerBaseService",
		[]json.RawMessage{json.RawMessage(`"server"`), json.RawMessage(`"original"`), request})
	if err != nil {
		t.Fatal(err)
	}
	registration := result.(DockerBaseServiceRegistration)
	instance := registration.Instance
	if !registration.SharedSyncPending {
		t.Fatal("local registration in a shared workspace must report pending synchronization")
	}
	if instance.Management != baseservice.Registered || instance.Status != "unknown" ||
		instance.Environment != config.Environment || instance.Nodes[0].Address() != config.Nodes[0].Address() ||
		instance.Nodes[0].ServerID != serverID {
		t.Fatalf("unexpected registered service: %+v", instance)
	}
	containers[0].ID = "replacement"
	if err := deployments.SaveSnapshot(ctx, serverID, containers); err != nil {
		t.Fatal(err)
	}
	duplicate, err := service.RegisterDockerBaseService(serverID, "replacement", config)
	if err != nil || duplicate.ID != instance.ID {
		t.Fatalf("replacement registration = %q, error = %v", duplicate.ID, err)
	}
	existing, err := service.RegisterDockerBaseService(serverID, "manual", baseservice.Config{})
	if err != nil || existing.ID != manual.ID {
		t.Fatalf("existing endpoint registration = %q, error = %v", existing.ID, err)
	}
	if _, err := service.RegisterDockerBaseService(serverID, "original", config); err == nil {
		t.Fatal("old container is no longer in the current inventory")
	}
	candidates, err = service.dockerBaseServiceCandidates(ctx, host, containers)
	if err != nil || len(candidates) != 0 {
		t.Fatalf("available after registration = %v, error = %v", candidates, err)
	}
	all, err := service.ListBaseServices()
	if err != nil || len(all) != 2 {
		t.Fatalf("catalog = %v, error = %v", all, err)
	}
	if _, err := service.db.ExecContext(ctx, `INSERT INTO managed_database_instances
		(id,name,environment,server_id,driver,engine_version,listen_ip,port,database_name,created_at)
		VALUES('owned','Managed PostgreSQL','test',?,'postgres','17','10.0.0.8',5432,'app','2026-01-01T00:00:00Z')`, serverID); err != nil {
		t.Fatal(err)
	}
	containers = append(containers,
		server.Container{ID: "postgres", Name: "postgres", State: "running", Image: "postgres:16", Ports: "0.0.0.0:15432->5432/tcp"},
		server.Container{ID: "zookeeper", Name: "zookeeper", State: "running", Image: "zookeeper:3.9", Ports: "0.0.0.0:12181->2181/tcp"},
		server.Container{ID: "owned", Name: server.ManagedDatabaseContainerName("owned"), State: "running",
			Image: "postgres:17", Ports: "5432/tcp"})
	if err := deployments.SaveSnapshot(ctx, serverID, containers); err != nil {
		t.Fatal(err)
	}
	candidates, err = service.dockerBaseServiceCandidates(ctx, host, containers)
	if err != nil || len(candidates) != 2 {
		t.Fatalf("PostgreSQL and ZooKeeper candidates = %v, error = %v", candidates, err)
	}
	var zooKeeperID string
	for _, candidate := range candidates {
		registered, err := service.RegisterDockerBaseService(serverID, candidate.ID, baseservice.Config{
			Kind: candidate.Kind, Name: candidate.Name, Version: candidate.Version, Environment: "test", Nodes: candidate.Endpoints,
		})
		if err != nil || registered.Kind != candidate.Kind || registered.Nodes[0].Port != candidate.Endpoints[0].Port || !registered.SharedSyncPending {
			t.Fatalf("new registration = %+v, error = %v", registered, err)
		}
		if candidate.Kind == baseservice.ZooKeeper {
			zooKeeperID = registered.ID
		}
	}
	candidates, err = service.dockerBaseServiceCandidates(ctx, host, containers)
	if err != nil || len(candidates) != 0 {
		t.Fatalf("available after registering PostgreSQL and ZooKeeper = %v, error = %v", candidates, err)
	}
	if _, err := service.db.ExecContext(ctx, "DELETE FROM shared_sync_state"); err != nil {
		t.Fatal(err)
	}
	anonymous, err := service.AddBaseServiceAccount(BaseServiceAccountInput{
		InstanceID: zooKeeperID, Username: baseservice.AnonymousAccount,
		Access: baseservice.Access{Anonymous: true},
	})
	if err != nil || !anonymous.Access.Anonymous || anonymous.CredentialRef != "" {
		t.Fatalf("anonymous ZooKeeper account = %+v, error = %v", anonymous, err)
	}
	view, err := service.GetBaseService(zooKeeperID)
	if err != nil {
		t.Fatal(err)
	}
	environment := serviceBindingValues(view.Instance, anonymous, "")
	if environment["CONNECT_STRING"] != "docker.example.test:12181" || environment["USERNAME"] != "" || environment["PASSWORD"] != "" {
		t.Fatalf("anonymous ZooKeeper variables = %v", environment)
	}
}

func TestExtendedCatalogKeepsLegacySharedServerCompatible(t *testing.T) {
	records := []sharedworkspace.Record{
		{Kind: "r.service_instances", ID: "pg", Data: json.RawMessage(`{"kind":"postgres"}`)},
		{Kind: "r.service_instances", ID: "zk", Data: json.RawMessage(`{"kind":"zookeeper"}`)},
		{Kind: "r.service_instances", ID: "redis", Data: json.RawMessage(`{"kind":"redis"}`)},
		{Kind: "r.service_nodes", ID: "pg-node", Data: json.RawMessage(`{"instance_id":"pg"}`)},
		{Kind: "r.service_accounts", ID: "zk-account", Data: json.RawMessage(`{"instance_id":"zk"}`)},
		{Kind: "r.service_bindings", ID: "zk-binding", Data: json.RawMessage(`{"instance_id":"zk"}`)},
		{Kind: "r.service_nodes", ID: "redis-node", Data: json.RawMessage(`{"instance_id":"redis"}`)},
	}
	omitted := extendedCatalogRecords(records, sharedworkspace.ServiceCatalogAPIVersion)
	want := map[string]bool{
		"r.service_instances:pg": true, "r.service_instances:zk": true,
		"r.service_nodes:pg-node": true, "r.service_accounts:zk-account": true, "r.service_bindings:zk-binding": true,
	}
	if !reflect.DeepEqual(omitted, want) {
		t.Fatalf("API v4 omitted %v, want %v", omitted, want)
	}
	if omitted := extendedCatalogRecords(records, sharedworkspace.ExtendedServiceCatalogAPIVersion); len(omitted) != 0 {
		t.Fatalf("API v5 omitted supported service records: %v", omitted)
	}
}
