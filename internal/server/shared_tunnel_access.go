package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// SharedTunnelAccess uses either a restricted relay key or the saved SSH
// password with port forwarding. Store the credential in the encrypted store.
type SharedTunnelAccess struct {
	PrivateKey string   `json:"key,omitempty"`
	Password   string   `json:"password,omitempty"`
	HostKeys   []string `json:"hostKeys"`
}

const sharedTunnelRelay = `exec 3<>/dev/tcp/127.0.0.1/8765 || exit 1; exec 4<&0; cat <&3 & reader=$!; cat <&4 >&3 & writer=$!; trap 'kill "$reader" "$writer" 2>/dev/null || true' EXIT; wait -n "$reader" "$writer"`

var sharedTunnelHost = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
var sharedTunnelUser = regexp.MustCompile(`^[A-Za-z0-9_.][A-Za-z0-9_.-]*\$?$`)

func ValidateSharedTunnelEndpoint(connection Connection) error {
	if connection.Port < 1 || connection.Port > 65535 || len(connection.Host) > 253 ||
		(net.ParseIP(connection.Host) == nil && !sharedTunnelHost.MatchString(connection.Host)) ||
		len(connection.SSHUser) > 64 || !sharedTunnelUser.MatchString(connection.SSHUser) {
		return errors.New("配对信息中的 SSH 地址、端口或用户名无效")
	}
	return nil
}

func NewSharedTunnelKey() (string, error) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	block, err := ssh.MarshalPrivateKey(key, "iDeploy shared workspace")
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(block)), nil
}

func (access SharedTunnelAccess) Validate() error {
	_, err := access.authMethods()
	if err != nil {
		return err
	}
	_, err = access.hostKeyAlgorithms()
	return err
}

func (access SharedTunnelAccess) authMethods() ([]ssh.AuthMethod, error) {
	if access.Password != "" {
		if access.PrivateKey != "" {
			return nil, errors.New("配对信息中的 SSH 凭据无效")
		}
		answered := false
		return []ssh.AuthMethod{ssh.Password(access.Password), ssh.KeyboardInteractive(
			func(_, _ string, prompts []string, echo []bool) ([]string, error) {
				if len(prompts) == 0 && len(echo) == 0 {
					return nil, nil
				}
				if answered || len(prompts) != 1 || len(echo) != 1 || echo[0] {
					return nil, errors.New("SSH 要求额外的交互验证，请检查服务器认证设置")
				}
				answered = true
				return []string{access.Password}, nil
			},
		)}, nil
	}
	signer, err := access.signer()
	if err != nil {
		return nil, err
	}
	return []ssh.AuthMethod{ssh.PublicKeys(signer)}, nil
}

func (access SharedTunnelAccess) hostKeyAlgorithms() ([]string, error) {
	if len(access.HostKeys) == 0 || len(access.HostKeys) > 12 {
		return nil, errors.New("配对信息缺少有效的 SSH 主机公钥")
	}
	algorithms := make([]string, 0, len(access.HostKeys))
	for _, value := range access.HostKeys {
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(value))
		if err != nil || value != strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))) {
			return nil, errors.New("配对信息中的 SSH 主机公钥无效")
		}
		if key.Type() == ssh.KeyAlgoRSA {
			algorithms = append(algorithms, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256)
		} else {
			algorithms = append(algorithms, key.Type())
		}
	}
	return algorithms, nil
}

func (access SharedTunnelAccess) signer() (ssh.Signer, error) {
	if len(access.PrivateKey) > 2048 {
		return nil, errors.New("配对信息中的 SSH 凭据无效")
	}
	signer, err := ssh.ParsePrivateKey([]byte(access.PrivateKey))
	if err != nil || signer.PublicKey().Type() != ssh.KeyAlgoED25519 {
		return nil, errors.New("配对信息中的 SSH 凭据无效")
	}
	return signer, nil
}

func TrustedSharedTunnelHostKeys(ctx context.Context, connection Connection) ([]string, error) {
	path, err := knownHostsPath()
	if err != nil {
		return nil, err
	}
	lines, err := lookupKnownHost(ctx, hostLabel(connection), path)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(lines))
	seen := map[string]bool{}
	revoked := map[string]bool{}
	for _, entry := range lines {
		marker, _, key, _, _, err := ssh.ParseKnownHosts([]byte(entry))
		if err != nil {
			continue
		}
		value := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
		if marker == "revoked" {
			revoked[value] = true
		}
		if marker == "" && !seen[value] {
			keys = append(keys, value)
			seen[value] = true
		}
	}
	keys = slices.DeleteFunc(keys, func(key string) bool { return revoked[key] })
	if len(keys) == 0 {
		return nil, errors.New("找不到已信任的 SSH 主机公钥，请在本机确认共享服务器的 SSH 主机指纹")
	}
	return keys, nil
}

// AuthorizeSharedTunnel adds a key with a forced loopback relay and all SSH
// forwarding, PTY, agent forwarding and user startup scripts disabled.
func (r *Remote) AuthorizeSharedTunnel(ctx context.Context, connection Connection, access SharedTunnelAccess) error {
	signer, err := access.signer()
	if err != nil {
		return err
	}
	command := "exec bash -c " + shellQuote(sharedTunnelRelay)
	line := "restrict,command=" + strconv.Quote(command) + " " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) + " ideploy-shared-workspace"
	script := `set -eu
bash -c 'wait -n; test "$?" = 127' || { echo 'iDeploy SSH relay requires Bash with wait -n' >&2; exit 1; }
umask 077
mkdir -p "$HOME/.ssh"
keys="$HOME/.ssh/authorized_keys"
line=` + shellQuote(line) + `
test -f "$keys" || touch "$keys"
if ! grep -Fxq -- "$line" "$keys"; then
    printf '\n%s\n' "$line" >> "$keys"
fi`
	if _, err := r.runTimeout(ctx, connection, script, 15*time.Second); err != nil {
		return fmt.Errorf("无法授权共享工作区的 SSH 通道: %w", err)
	}
	return nil
}

type sharedRelayConn struct {
	net.Conn
	client *ssh.Client
	input  io.Writer
	output io.Reader
}

func (c *sharedRelayConn) Read(p []byte) (int, error)  { return c.output.Read(p) }
func (c *sharedRelayConn) Write(p []byte) (int, error) { return c.input.Write(p) }
func (c *sharedRelayConn) Close() error                { return c.client.Close() }

func (access SharedTunnelAccess) dial(ctx context.Context, connection Connection) (net.Conn, error) {
	if err := ValidateSharedTunnelEndpoint(connection); err != nil {
		return nil, err
	}
	auth, err := access.authMethods()
	if err != nil {
		return nil, err
	}
	algorithms, err := access.hostKeyAlgorithms()
	if err != nil {
		return nil, err
	}
	config := &ssh.ClientConfig{
		HostKeyAlgorithms: algorithms,
		User:              connection.SSHUser, Auth: auth,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			value := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
			for _, expected := range access.HostKeys {
				if value == expected {
					return nil
				}
			}
			return errors.New("SSH 主机公钥与配对信息不一致")
		},
	}
	address := net.JoinHostPort(connection.Host, strconv.Itoa(connection.Port))
	deadline, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	socket, err := (&net.Dialer{}).DialContext(deadline, "tcp", address)
	if err != nil {
		return nil, err
	}
	until, _ := deadline.Deadline()
	_ = socket.SetDeadline(until)
	sshConn, channels, requests, err := ssh.NewClientConn(socket, address, config)
	if err != nil {
		_ = socket.Close()
		return nil, err
	}
	client := ssh.NewClient(sshConn, channels, requests)
	if access.Password != "" {
		channel, err := client.Dial("tcp", "127.0.0.1:8765")
		if err != nil {
			_ = client.Close()
			return nil, err
		}
		_ = socket.SetDeadline(time.Time{})
		return &sharedRelayConn{Conn: socket, client: client, input: channel, output: channel}, nil
	}
	session, err := client.NewSession()
	if err != nil {
		_ = client.Close()
		return nil, err
	}
	input, err := session.StdinPipe()
	if err != nil {
		_ = client.Close()
		return nil, err
	}
	output, err := session.StdoutPipe()
	if err != nil {
		_ = client.Close()
		return nil, err
	}
	if err := session.Start("ideploy-shared-tunnel"); err != nil {
		_ = client.Close()
		return nil, err
	}
	_ = socket.SetDeadline(time.Time{})
	return &sharedRelayConn{Conn: socket, client: client, input: input, output: output}, nil
}
