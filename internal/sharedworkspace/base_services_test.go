package sharedworkspace_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"ideploy/internal/baseservice"
	"ideploy/internal/platform/database"
	"ideploy/internal/sharedworkspace"
)

func TestServiceInstanceAndBindingMaterializeWithoutCredentialRefs(t *testing.T) {
	ctx := context.Background()
	source, err := database.Open(ctx, filepath.Join(t.TempDir(), "source.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	for _, statement := range []string{
		"INSERT INTO projects(id,name,description,created_at,updated_at) VALUES('p','App','','now','now')",
		"INSERT INTO servers(id,name,host,port,ssh_user,created_at,updated_at) VALUES('t','Dev','test.local',22,'test','now','now')",
		"INSERT INTO deployment_targets(id,project_id,server_id,desired_state,environment,created_at,updated_at) VALUES('d','p','t','running','test','now','now')",
	} {
		if _, err := source.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	store := baseservice.NewStore(source)
	instance := baseservice.Instance{ID: strings.Repeat("a", 32),
		Config: baseservice.Config{Name: "Kafka", Kind: baseservice.Kafka, Management: baseservice.Registered,
			Environment: "test", Nodes: []baseservice.Node{{ServerID: "t", Host: "test.local", Port: 9093}}}}
	if err := store.Create(ctx, instance); err != nil {
		t.Fatal(err)
	}
	account := baseservice.Account{ID: strings.Repeat("b", 32), InstanceID: instance.ID, Username: "writer",
		Access: baseservice.Access{Topic: "orders", Write: true}, CredentialRef: "keychain:deployment-environment:fixture"}
	if err := store.CreateAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	if err := store.SetBinding(ctx, "d", baseservice.Binding{InstanceID: instance.ID, AccountID: account.ID, Prefix: "KAFKA"}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := sharedworkspace.Export(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	changes := make([]sharedworkspace.Change, 0, len(snapshot.Records))
	for _, item := range snapshot.Records {
		if strings.Contains(string(item.Data), account.CredentialRef) {
			t.Fatal("credential reference appeared in metadata")
		}
		changes = append(changes, sharedworkspace.Change{Kind: item.Kind, ID: item.ID, Data: item.Data, Revision: 1})
	}
	if len(snapshot.Secrets) != 1 || snapshot.Secrets[0].Ref != account.CredentialRef {
		t.Fatal("service account did not use the portable secret channel")
	}
	target, err := database.Open(ctx, filepath.Join(t.TempDir(), "target.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	if err := sharedworkspace.ApplyChanges(ctx, target, changes, int64(len(changes))); err != nil {
		t.Fatal(err)
	}
	copied, err := baseservice.NewStore(target).Bindings(ctx, "d")
	if err != nil || len(copied) != 1 || copied[0].AccountID != account.ID {
		t.Fatalf("copied service bindings = %#v, error = %v", copied, err)
	}
}
