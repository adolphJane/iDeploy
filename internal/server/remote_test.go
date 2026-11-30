package server

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

func TestProbeFailureExplainsHostKeyVerification(t *testing.T) {
	result := probeFailure(Connection{Host: "example.com", Port: 2222, SSHUser: "deploy"}, errString("Host key verification failed."))
	if result.Status != StatusAuthRequired {
		t.Fatalf("expected auth-required status, got %s", result.Status)
	}
	if result.Detail == "" || !containsAll(result.Detail, "example.com:2222", "服务器页面", "主机指纹") {
		t.Fatalf("expected actionable host-key detail, got %q", result.Detail)
	}
}

func TestProbeFailureKeepsNetworkStatus(t *testing.T) {
	result := probeFailure(Connection{Host: "example.com", Port: 22, SSHUser: "deploy"}, errString("Connection timed out"))
	if result.Status != StatusUnreachable {
		t.Fatalf("expected unreachable status, got %s", result.Status)
	}
}

func TestShellQuoteProtectsPassword(t *testing.T) {
	if got := shellQuote("p'a\nss"); got != "'p'\\''a\nss'" {
		t.Fatalf("unexpected shell quote: %q", got)
	}
}

func TestConnectionDoesNotInvokeDocker(t *testing.T) {
	var arguments []string
	remote := &Remote{command: func(ctx context.Context, name string, args ...string) *exec.Cmd {
		arguments = append(arguments, args...)
		return exec.CommandContext(ctx, "sh", "-c", "printf 'IDEPLOY_OS=Darwin IDEPLOY_ARCH=arm64'")
	}}
	result := remote.TestConnection(context.Background(), Connection{Host: "example.com", Port: 22, SSHUser: "deploy"}, "")
	if result.Status != StatusHealthy {
		t.Fatalf("expected healthy SSH result, got %#v", result)
	}
	if strings.Contains(strings.Join(arguments, " "), "docker") {
		t.Fatalf("SSH connection test unexpectedly invoked Docker: %v", arguments)
	}
}

func TestConnectionReportsAutomaticFirstUseTrust(t *testing.T) {
	remote := &Remote{command: func(ctx context.Context, name string, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", "printf \"Warning: Permanently added host to known hosts.\\nIDEPLOY_OS=Linux IDEPLOY_ARCH=x86_64\"")
	}}
	result := remote.TestConnection(context.Background(), Connection{Host: "example.com", Port: 22, SSHUser: "deploy"}, "")
	if result.Status != StatusHealthy || !containsAll(result.Detail, "已自动信任首次连接主机指纹", "IDEPLOY_OS=Linux") || strings.Contains(result.Detail, "Warning:") {
		t.Fatalf("unexpected automatic-trust result: %#v", result)
	}
}

func TestEnvironmentProbeKeepsStrictHostKeyChecking(t *testing.T) {
	var arguments []string
	remote := &Remote{command: func(ctx context.Context, name string, args ...string) *exec.Cmd {
		arguments = append(arguments, args...)
		return exec.CommandContext(ctx, "sh", "-c", "printf ok")
	}}
	result := remote.Probe(context.Background(), Connection{Host: "example.com", Port: 22, SSHUser: "deploy"})
	if result.Status != StatusHealthy || !strings.Contains(strings.Join(arguments, " "), "StrictHostKeyChecking=yes") {
		t.Fatalf("environment probe did not keep strict host-key checking: result=%#v args=%v", result, arguments)
	}
}

func TestPasswordConnectionUsesOnlyPasswordAuthentication(t *testing.T) {
	var arguments []string
	remote := &Remote{command: func(ctx context.Context, name string, args ...string) *exec.Cmd {
		arguments = append(arguments, args...)
		return exec.CommandContext(ctx, "sh", "-c", "printf ok")
	}}
	result := remote.TestConnection(context.Background(), Connection{
		Host: "example.com", Port: 22, SSHUser: "deploy", AuthMethod: AuthMethodPassword,
	}, "secret")
	joined := strings.Join(arguments, " ")
	if result.Status != StatusHealthy || !containsAll(joined, "StrictHostKeyChecking=accept-new", "PreferredAuthentications=password,keyboard-interactive", "PubkeyAuthentication=no", "PasswordAuthentication=yes", "KbdInteractiveAuthentication=yes", "NumberOfPasswordPrompts=1") {
		t.Fatalf("password auth options missing: result=%#v args=%v", result, arguments)
	}
}

func TestConnectionFailureDetailExplainsBannerTimeout(t *testing.T) {
	detail := connectionFailureDetail(Connection{Host: "203.0.113.10", Port: 22}, errors.New("Connection timed out during banner exchange"))
	if !strings.Contains(detail, "TCP 已连接") || !strings.Contains(detail, "sshd") || !strings.Contains(detail, "203.0.113.10:22") {
		t.Fatalf("unexpected banner timeout detail: %s", detail)
	}
}

func TestPrivateKeyConnectionUsesSelectedIdentity(t *testing.T) {
	var arguments []string
	remote := &Remote{command: func(ctx context.Context, name string, args ...string) *exec.Cmd {
		arguments = append(arguments, args...)
		return exec.CommandContext(ctx, "sh", "-c", "printf ok")
	}}
	result := remote.TestConnection(context.Background(), Connection{
		Host: "example.com", Port: 2222, SSHUser: "deploy", AuthMethod: AuthMethodPrivateKey, PrivateKeyPath: "/tmp/id_ed25519",
	}, "")
	joined := strings.Join(arguments, " ")
	if result.Status != StatusHealthy || !containsAll(joined, "-i /tmp/id_ed25519", "IdentitiesOnly=yes", "PreferredAuthentications=publickey", "-p 2222") {
		t.Fatalf("private-key auth options missing: result=%#v args=%v", result, arguments)
	}
}

func TestDeployContainerBuildsControlledDockerCommand(t *testing.T) {
	var arguments []string
	remote := &Remote{command: func(ctx context.Context, name string, args ...string) *exec.Cmd {
		arguments = append(arguments, args...)
		return exec.CommandContext(ctx, "sh", "-c", "printf ok")
	}}
	_, err := remote.DeployContainer(context.Background(), Connection{Host: "example.com", Port: 22, SSHUser: "deploy"}, "api", "registry.example/team/api:v1", "unless-stopped", []string{"8080:80"}, map[string]string{
		"com.ideploy.pinned-image": "registry.example/team/api@sha256:abc",
		"com.ideploy.version":      "v1",
	}, nil)
	joined := strings.Join(arguments, " ")
	if err != nil || !containsAll(joined, "docker rename 'api'", "--publish '8080:80'", "--label 'com.ideploy.pinned-image=registry.example/team/api@sha256:abc'", "--label 'com.ideploy.version=v1'", "'registry.example/team/api:v1'", "IDEPLOY_PREVIOUS") {
		t.Fatalf("unexpected deployment command: err=%v args=%v", err, arguments)
	}
	if _, err := remote.DeployContainer(context.Background(), Connection{}, "api; touch /tmp/pwned", "image:v1", "always", nil, nil, nil); err == nil {
		t.Fatal("accepted unsafe container name")
	}
	if _, err := remote.DeployContainer(context.Background(), Connection{}, "api", "image:v1", "always", nil, map[string]string{"unsafe key": "value"}, nil); err == nil {
		t.Fatal("accepted unsafe container label")
	}
}

func TestDeployContainerPassesEnvironmentByStdin(t *testing.T) {
	var arguments []string
	remote := &Remote{command: func(ctx context.Context, name string, args ...string) *exec.Cmd {
		arguments = append(arguments, args...)
		return exec.CommandContext(ctx, "sh", "-c", "cat >/dev/null; printf ok")
	}}
	secret := "database-password-value"
	_, err := remote.DeployContainer(context.Background(), Connection{Host: "example.com", Port: 22, SSHUser: "deploy"}, "api", "registry.example/team/api:v1", "unless-stopped", nil, nil, map[string]string{
		"DB_MODE": "mysql", "DATABASE_PASSWORD": secret,
	})
	joined := strings.Join(arguments, " ")
	if err != nil || !containsAll(joined, "--env-file", "mktemp", "ideploy-env") {
		t.Fatalf("environment file command missing: err=%v args=%v", err, arguments)
	}
	if strings.Contains(joined, secret) || strings.Contains(joined, "DATABASE_PASSWORD") {
		t.Fatalf("environment leaked into SSH arguments: %s", joined)
	}
}

func TestDockerEnvironmentFileIsDeterministicAndValidated(t *testing.T) {
	contents, err := dockerEnvironmentFile(map[string]string{"Z_VALUE": "last", "A_VALUE": "first=with#symbols"})
	if err != nil || contents != "A_VALUE=first=with#symbols\nZ_VALUE=last\n" {
		t.Fatalf("unexpected environment file: %q err=%v", contents, err)
	}
	if _, err := dockerEnvironmentFile(map[string]string{"BAD-NAME": "value"}); err == nil {
		t.Fatal("accepted invalid environment variable name")
	}
	if _, err := dockerEnvironmentFile(map[string]string{"SECRET": "line1\nline2"}); err == nil {
		t.Fatal("accepted multiline environment variable value")
	}
}

func TestTagImageBuildsVerifiedLocalAliasCommand(t *testing.T) {
	var arguments []string
	remote := &Remote{command: func(ctx context.Context, name string, args ...string) *exec.Cmd {
		arguments = append(arguments, args...)
		return exec.CommandContext(ctx, "sh", "-c", "printf ok")
	}}
	source := "registry.example/team/api@sha256:0123456789abcdef"
	target := "registry.example/team/api:v1.2.3"
	if err := remote.TagImage(context.Background(), Connection{Host: "example.com", Port: 22, SSHUser: "deploy"}, source, target); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(arguments, " ")
	if !containsAll(joined, "docker image inspect", "docker image tag \"$source_id\"", "'registry.example/team/api:v1.2.3'", "local image tag verification failed") {
		t.Fatalf("unexpected tag command: %s", joined)
	}
}

func TestContainerLogsBuildsBoundedCommand(t *testing.T) {
	var arguments []string
	remote := &Remote{command: func(ctx context.Context, name string, args ...string) *exec.Cmd {
		arguments = append(arguments, args...)
		return exec.CommandContext(ctx, "sh", "-c", "printf 'line one'")
	}}
	logs, err := remote.ContainerLogs(context.Background(), Connection{Host: "example.com", Port: 22, SSHUser: "deploy"}, "api", 250)
	if err != nil || logs != "line one" || !containsAll(strings.Join(arguments, " "), "docker logs --timestamps --tail 250 'api'") {
		t.Fatalf("unexpected container logs result: logs=%q err=%v args=%v", logs, err, arguments)
	}
	if _, err := remote.ContainerLogs(context.Background(), Connection{}, "unsafe;name", 20); err == nil {
		t.Fatal("accepted unsafe container identifier")
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func containsAll(value string, parts ...string) bool {
	for _, part := range parts {
		if !contains(value, part) {
			return false
		}
	}
	return true
}

func contains(value, part string) bool {
	for i := 0; i+len(part) <= len(value); i++ {
		if value[i:i+len(part)] == part {
			return true
		}
	}
	return false
}

func TestDockerEnvironmentDistinguishesMissingEngineFromUnavailableDaemon(t *testing.T) {
	const ubuntu = "os=ubuntu\nrelease=24.04\narch=aarch64\nprivileged=1\n"
	missing := parseDockerEnvironment(ubuntu)
	if !missing.CanInstall || missing.Ready {
		t.Fatalf("missing: %+v", missing)
	}
	unavailable := parseDockerEnvironment(ubuntu + "installed=1\n")
	if unavailable.CanInstall || unavailable.Ready {
		t.Fatalf("unavailable: %+v", unavailable)
	}
	ready := parseDockerEnvironment(ubuntu + "installed=1\nready=1\ncompose=1\nversion=29.0\n")
	if ready.CanInstall || !ready.Ready || !ready.Compose {
		t.Fatalf("ready: %+v", ready)
	}
}
