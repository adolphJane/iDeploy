package server

import (
	"archive/tar"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"ideploy/internal/baseservice"
	"ideploy/internal/baseservice/protocol"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl/scram"
)

func TestBaseServiceTemplatesDocker(t *testing.T) {
	if os.Getenv("IDEPLOY_BASE_SERVICE_DOCKER_TEST") != "1" {
		t.Skip("enable IDEPLOY_BASE_SERVICE_DOCKER_TEST for local Docker fixtures")
	}
	for _, kind := range []string{baseservice.Redis, baseservice.Kafka, baseservice.Nacos} {
		t.Run(kind, func(t *testing.T) {
			template, _ := baseservice.FindTemplate(kind)
			image := dockerTestTemplateImage(template.Image)
			if err := exec.Command("docker", "image", "inspect", image).Run(); err != nil {
				t.Skipf("template image is not available locally: %s", image)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			id, err := baseservice.NewID()
			if err != nil {
				t.Fatal(err)
			}
			admin, ca, err := baseservice.NewAdmin(kind, "127.0.0.1")
			if err != nil {
				t.Fatal(err)
			}
			port := freeDockerTestPort(t)
			adminUsername := baseservice.AdminUsername
			if kind == baseservice.Nacos {
				adminUsername = "nacos"
				for port > 64535 {
					port = freeDockerTestPort(t)
				}
			}
			idBytes, _ := hex.DecodeString(id)
			instance := baseservice.Instance{ID: id, ClusterID: base64.RawURLEncoding.EncodeToString(idBytes),
				Config: baseservice.Config{Name: "Fixture", Kind: kind, Management: baseservice.Managed,
					Environment: "test", BindIP: "127.0.0.1", CAPEM: ca,
					Nodes: []baseservice.Node{{ServerID: "fixture", Host: "127.0.0.1", Port: port}}}}
			fixture := t.TempDir()
			account := makeDockerTestLogin(t, "writer")
			var db *baseservice.RuntimeDatabase
			if kind == baseservice.Nacos {
				db = dockerTestDatabase(t, ctx, id, admin.Password)
				instance.DatabaseID = "fixture"
			}
			archive, err := baseservice.RenderArchive(instance, image, admin, map[string]baseservice.Access{
				account.Username + ":" + baseservice.RedisPasswordHash(account.Password): account.Access,
			}, db)
			if err != nil {
				t.Fatal(err)
			}
			unpackDockerTestArchive(t, fixture, archive)
			name := baseservice.WorkloadName(id)
			volume := name + "-data"
			dockerTestRun(t, ctx, nil, "volume", "create", "--label", "com.ideploy.service-instance="+id, volume)
			t.Cleanup(func() {
				_ = exec.Command("docker", "rm", "-f", "-v", name).Run()
				_ = exec.Command("docker", "network", "rm", name+"_default").Run()
				_ = exec.Command("docker", "volume", "rm", volume).Run()
			})
			dockerTestRun(t, ctx, nil, "compose", "--project-name", name, "--project-directory", fixture,
				"--env-file", "/dev/null", "-f", filepath.Join(fixture, "compose.json"), "up", "-d", "--pull", "never")
			probe := protocol.Input{Action: "configure", Kind: kind, Nodes: instance.Nodes, CAPEM: ca,
				Login: protocol.Login{Username: adminUsername, Password: admin.Password}, Accounts: []protocol.Login{account}}
			var reader protocol.Login
			if kind == baseservice.Kafka {
				reader = makeDockerTestLogin(t, "reader")
				reader.Access.Write = false
				probe.Accounts = append(probe.Accounts, reader)
			}
			awaitDockerService(t, ctx, name, probe)
			probe.Action, probe.Accounts, probe.Login = "check", nil, account
			if err := protocol.Run(ctx, probe); err != nil {
				t.Fatal(err)
			}
			if kind == baseservice.Kafka {
				checkKafkaDockerRoundTrip(t, ctx, probe, account, reader)
			}
			dockerTestRun(t, ctx, nil, "restart", name)
			awaitDockerService(t, ctx, name, probe)
			probe.Login.Password = "fixture-incorrect-password"
			checkCtx, stop := context.WithTimeout(ctx, 10*time.Second)
			defer stop()
			if err := protocol.Run(checkCtx, probe); err == nil {
				t.Fatal("accepted an incorrect password")
			}
		})
	}
}

func TestNacosDatabaseInitializationDocker(t *testing.T) {
	if os.Getenv("IDEPLOY_BASE_SERVICE_DOCKER_TEST") != "1" {
		t.Skip("enable IDEPLOY_BASE_SERVICE_DOCKER_TEST for local Docker fixtures")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	id, err := baseservice.NewID()
	if err != nil {
		t.Fatal(err)
	}
	admin, err := baseservice.RandomSecret()
	if err != nil {
		t.Fatal(err)
	}
	dockerTestDatabase(t, ctx, id, admin)
}

func dockerTestDatabase(t *testing.T, ctx context.Context, id, admin string) *baseservice.RuntimeDatabase {
	t.Helper()
	const image = "postgres:16-alpine"
	if err := exec.Command("docker", "image", "inspect", image).Run(); err != nil {
		t.Skip("local PostgreSQL fixture image is unavailable")
	}
	password, err := baseservice.RandomSecret()
	if err != nil {
		t.Fatal(err)
	}
	port := freeDockerTestPort(t)
	name := baseservice.WorkloadName(id) + "-db"
	dockerTestRun(t, ctx, []string{"POSTGRES_PASSWORD=" + password}, "run", "-d", "--pull=never", "--name", name,
		"-p", "127.0.0.1:"+strconv.Itoa(port)+":5432", "-e", "POSTGRES_PASSWORD", image)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-fv", name).Run() })
	for {
		if err := exec.CommandContext(ctx, "docker", "exec", name, "pg_isready", "-q", "-h", "127.0.0.1").Run(); err == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("PostgreSQL fixture did not start")
		}
		time.Sleep(300 * time.Millisecond)
	}
	input := protocol.Input{Action: "initialize-database", Kind: baseservice.Nacos, Database: &protocol.Database{
		Host: "127.0.0.1", Port: port, Name: "postgres", Username: "postgres", Password: password,
		SSLMode: "disable", InstanceID: id, AdminPassword: admin,
	}}
	for range 2 {
		if err := protocol.Run(ctx, input); err != nil {
			t.Fatal(err)
		}
	}
	input.Database.InstanceID = strings.Repeat("f", 32)
	if err := protocol.Run(ctx, input); err == nil {
		t.Fatal("Nacos initialized another instance's existing database")
	}
	return &baseservice.RuntimeDatabase{Host: "host.docker.internal", Port: port, Name: "postgres", Username: "postgres", Password: password, SSLMode: "disable"}
}

func makeDockerTestLogin(t *testing.T, user string) protocol.Login {
	t.Helper()
	value, err := baseservice.RandomSecret()
	if err != nil {
		t.Fatal(err)
	}
	return protocol.Login{Username: user, Password: value,
		Access: baseservice.Access{Topic: "fixture.events", Group: "fixture-app", Namespace: "fixture", KeyPrefix: "fixture-", Read: true, Write: true}}
}

func awaitDockerService(t *testing.T, ctx context.Context, name string, input protocol.Input) {
	t.Helper()
	probeCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	for {
		err := protocol.Run(probeCtx, input)
		if err == nil {
			return
		}
		if probeCtx.Err() != nil {
			state, _ := exec.Command("docker", "inspect", "--format", "{{.State.Status}}/{{.State.ExitCode}}", name).Output()
			t.Fatalf("service did not become ready (%s): %v", strings.TrimSpace(string(state)), err)
		}
		time.Sleep(800 * time.Millisecond)
	}
}

func checkKafkaDockerRoundTrip(t *testing.T, ctx context.Context, input protocol.Input, account, reader protocol.Login) {
	t.Helper()
	// Read the generated certificate through the same trust configuration as a deployment.
	client, err := kafkaDockerClient(input.Nodes[0].Address(), input.CAPEM, account)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	run, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := client.ProduceSync(run, &kgo.Record{Topic: account.Access.Topic, Value: []byte("fixture-event")}).FirstErr(); err != nil {
		t.Fatal(err)
	}
	consumer, err := kafkaDockerClient(input.Nodes[0].Address(), input.CAPEM, reader)
	if err != nil {
		t.Fatal(err)
	}
	defer consumer.Close()
	consumer.AddConsumeTopics(account.Access.Topic)
	fetches := consumer.PollRecords(run, 1)
	if err := fetches.Err(); err != nil {
		t.Fatal(err)
	}
	if fetches.NumRecords() != 1 || string(fetches.Records()[0].Value) != "fixture-event" {
		t.Fatal("Kafka did not return the published event")
	}
	if err := consumer.ProduceSync(run, &kgo.Record{Topic: account.Access.Topic, Value: []byte("fixture-event")}).FirstErr(); err != kerr.TopicAuthorizationFailed {
		t.Fatalf("unexpected result writing with a read-only account: %v", err)
	}
}

func kafkaDockerClient(address, ca string, account protocol.Login) (*kgo.Client, error) {
	config, err := dockerTestTLS(ca)
	if err != nil {
		return nil, err
	}
	return kgo.NewClient(kgo.SeedBrokers(address), kgo.DialTLSConfig(config),
		kgo.SASL(scram.Auth{User: account.Username, Pass: account.Password}.AsSha512Mechanism()),
		kgo.ConsumerGroup(account.Access.Group), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
}

func freeDockerTestPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	return port
}

func dockerTestRun(t *testing.T, ctx context.Context, environment []string, args ...string) {
	t.Helper()
	command := exec.CommandContext(ctx, "docker", args...)
	command.Env = append(os.Environ(), environment...)
	if err := command.Run(); err != nil {
		t.Fatalf("Docker %s fixture action failed: %v", args[0], err)
	}
}

func unpackDockerTestArchive(t *testing.T, root, archive string) {
	t.Helper()
	reader := tar.NewReader(strings.NewReader(archive))
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Join(root, header.Name)
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, data, os.FileMode(header.Mode)); err != nil {
			t.Fatal(err)
		}
	}
}

func dockerTestTLS(ca string) (*tls.Config, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(ca)) {
		return nil, fmt.Errorf("invalid test CA")
	}
	return &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, nil
}

func dockerTestTemplateImage(image string) string {
	upstream, repository, _ := strings.Cut(image, "/")
	var mirror string
	switch upstream {
	case "docker.io":
		mirror = os.Getenv("IDEPLOY_TEST_DOCKER_HUB_PROXY")
	case "quay.io":
		mirror = os.Getenv("IDEPLOY_TEST_QUAY_PROXY")
	}
	if mirror != "" {
		return strings.TrimSuffix(mirror, "/") + "/" + repository
	}
	return image
}
