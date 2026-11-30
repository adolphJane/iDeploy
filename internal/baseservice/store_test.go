package baseservice_test

import (
	"context"
	"path/filepath"
	"testing"

	"ideploy/internal/baseservice"
	"ideploy/internal/platform/database"
)

func TestEnvironmentScopedBindingsAndReferenceProtection(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(ctx, filepath.Join(t.TempDir(), "services.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, query := range []string{
		"INSERT INTO projects(id,name,description,created_at,updated_at) VALUES('p','App','','now','now')",
		"INSERT INTO servers(id,name,host,port,ssh_user,created_at,updated_at) VALUES('t','Dev','test.local',22,'test','now','now'),('p','Prod','prod.local',22,'test','now','now')",
		"INSERT INTO deployment_targets(id,project_id,server_id,desired_state,environment,created_at,updated_at) VALUES('d','p','t','running','test','now','now'),('prod','p','p','running','production','now','now')",
	} {
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	store := baseservice.NewStore(db)
	instance := baseservice.Instance{
		ID: "11111111111111111111111111111111",
		Config: baseservice.Config{Name: "Kafka", Kind: baseservice.Kafka, Management: baseservice.Registered,
			Environment: "test", Nodes: []baseservice.Node{{ServerID: "t", Host: "test.local", Port: 9093}}},
	}
	if err := store.Create(ctx, instance); err != nil {
		t.Fatal(err)
	}
	listed, err := store.List(ctx)
	if err != nil || len(listed) != 1 || listed[0].AccountCount != 0 {
		t.Fatalf("services before adding account = %#v, error = %v", listed, err)
	}
	account := baseservice.Account{ID: "account", InstanceID: instance.ID, Username: "orders",
		Access: baseservice.Access{Topic: "orders", Write: true}}
	if err := store.CreateAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	listed, err = store.List(ctx)
	if err != nil || len(listed) != 1 || listed[0].AccountCount != 1 {
		t.Fatalf("services after adding account = %#v, error = %v", listed, err)
	}
	binding, err := (baseservice.Binding{InstanceID: instance.ID, AccountID: account.ID}).Validate(instance.Kind)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetBinding(ctx, "prod", binding); err == nil {
		t.Fatal("production accepted a test service")
	}
	if err := store.SetBinding(ctx, "d", binding); err != nil {
		t.Fatal(err)
	}
	refs, err := store.References(ctx, instance.ID)
	if err != nil || len(refs) != 1 || refs[0].ID != "d" {
		t.Fatalf("references = %#v, error = %v", refs, err)
	}
	if err := store.Delete(ctx, instance.ID); err == nil {
		t.Fatal("deleted a bound service")
	}
	bindings, err := store.Bindings(ctx, "d")
	if err != nil || len(bindings) != 1 {
		t.Fatalf("bindings = %#v, error = %v", bindings, err)
	}
	if err := store.DeleteBinding(ctx, "d", bindings[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, instance.ID); err != nil {
		t.Fatal(err)
	}
}

func TestKafkaMultiNodeRegistration(t *testing.T) {
	config := baseservice.Config{Name: "Kafka", Kind: baseservice.Kafka, Environment: "production", Management: baseservice.Registered,
		Nodes: []baseservice.Node{{Host: "Kafka-1.example."}, {Host: "kafka-2.example", Port: 9093}}}
	got, err := config.Validate()
	if err != nil || got.Nodes[0].Address() != "kafka-1.example:9093" {
		t.Fatalf("validation = %v, %v", got, err)
	}
	config.Management = baseservice.Managed
	config.BindIP = "10.1.2.3"
	config.Nodes[0].ServerID = "server-1"
	if _, err := config.Validate(); err == nil {
		t.Fatal("managed template accepted multiple nodes")
	}
}
