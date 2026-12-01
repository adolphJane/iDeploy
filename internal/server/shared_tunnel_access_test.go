package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestPairingSSHRelayPinsServerAndAuthenticates(t *testing.T) {
	access := SharedTunnelAccess{}
	var err error
	access.PrivateKey, err = NewSharedTunnelKey()
	if err != nil {
		t.Fatal(err)
	}
	signer, err := access.signer()
	if err != nil {
		t.Fatal(err)
	}
	host := relayTestHostKey(t)
	access.HostKeys = []string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(host.PublicKey())))}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	config := &ssh.ServerConfig{
		PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if conn.User() != "fixture" || !bytes.Equal(key.Marshal(), signer.PublicKey().Marshal()) {
				return nil, fmt.Errorf("unexpected authentication")
			}
			return nil, nil
		},
	}
	config.AddHostKey(host)
	done := make(chan error, 2)
	go func() {
		for range 2 {
			socket, err := listener.Accept()
			if err != nil {
				done <- err
				return
			}
			go func() {
				defer socket.Close()
				done <- servePairingRelayFixture(socket, config)
			}()
		}
	}()
	endpoint := Connection{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, SSHUser: "fixture"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://shared.local/v1/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := SharedHTTPClient(endpoint, &access).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || string(body) != "ok" {
		t.Fatalf("relay did not return the service response: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mismatch := relayTestHostKey(t)
	access.HostKeys = []string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(mismatch.PublicKey())))}
	if _, err := access.dial(ctx, endpoint); err == nil || !strings.Contains(err.Error(), "SSH 主机公钥与配对信息不一致") {
		t.Fatalf("wrong SSH host key result: %v", err)
	}
	if err := <-done; err == nil {
		t.Fatal("server completed a handshake despite the mismatched pin")
	}
}

func relayTestHostKey(t *testing.T) ssh.Signer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func servePairingRelayFixture(socket net.Conn, config *ssh.ServerConfig) error {
	conn, channels, requests, err := ssh.NewServerConn(socket, config)
	if err != nil {
		return err
	}
	defer conn.Close()
	go ssh.DiscardRequests(requests)
	channel := <-channels
	if channel == nil || channel.ChannelType() != "session" {
		return fmt.Errorf("expected fixed relay session channel")
	}
	stream, events, err := channel.Accept()
	if err != nil {
		return err
	}
	defer stream.Close()
	exec := <-events
	if exec == nil || exec.Type != "exec" {
		return fmt.Errorf("expected relay exec request")
	}
	var payload struct{ Command string }
	if ssh.Unmarshal(exec.Payload, &payload) != nil || payload.Command != "ideploy-shared-tunnel" {
		return fmt.Errorf("expected fixed relay command")
	}
	if err := exec.Reply(true, nil); err != nil {
		return err
	}
	request, err := http.ReadRequest(bufio.NewReader(stream))
	if err != nil || request.URL.Path != "/v1/workspace" {
		return fmt.Errorf("did not receive the shared service request: %v", err)
	}
	_, err = io.WriteString(stream, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
	return err
}

func TestPairingSSHUsesPasswordOnAHostWithoutPublicKeyAuthentication(t *testing.T) {
	for _, authMethod := range []string{"password", "keyboard-interactive"} {
		t.Run(authMethod, func(t *testing.T) {
			secret := rand.Text()
			access := SharedTunnelAccess{Password: secret}
			host := relayTestHostKey(t)
			access.HostKeys = []string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(host.PublicKey())))}
			config := &ssh.ServerConfig{}
			if authMethod == "password" {
				config.PasswordCallback = func(conn ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
					if conn.User() != "fixture" || string(password) != secret {
						return nil, fmt.Errorf("unexpected authentication")
					}
					return nil, nil
				}
			} else {
				config.KeyboardInteractiveCallback = func(conn ssh.ConnMetadata, challenge ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
					answers, err := challenge(conn.User(), "", []string{"Password:"}, []bool{false})
					if err != nil || len(answers) != 1 || answers[0] != secret {
						return nil, fmt.Errorf("unexpected authentication")
					}
					return nil, nil
				}
			}
			config.AddHostKey(host)
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			done := make(chan error, 1)
			go func() {
				socket, err := listener.Accept()
				if err != nil {
					done <- err
					return
				}
				defer socket.Close()
				done <- servePasswordPairingFixture(socket, config)
			}()
			endpoint := Connection{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, SSHUser: "fixture"}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://shared.local/v2/pairings", strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			response, err := SharedHTTPClient(endpoint, &access).Do(request)
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			if response.StatusCode != http.StatusCreated {
				t.Fatalf("unexpected pairing status: %d", response.StatusCode)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func servePasswordPairingFixture(socket net.Conn, config *ssh.ServerConfig) error {
	conn, channels, requests, err := ssh.NewServerConn(socket, config)
	if err != nil {
		return err
	}
	defer conn.Close()
	go ssh.DiscardRequests(requests)
	channel := <-channels
	if channel == nil || channel.ChannelType() != "direct-tcpip" {
		return fmt.Errorf("expected a forwarded connection")
	}
	var payload struct {
		Destination string
		Port        uint32
		Origin      string
		OriginPort  uint32
	}
	if ssh.Unmarshal(channel.ExtraData(), &payload) != nil || payload.Destination != "127.0.0.1" || payload.Port != 8765 {
		return fmt.Errorf("forward destination did not match the local shared service")
	}
	stream, events, err := channel.Accept()
	if err != nil {
		return err
	}
	defer stream.Close()
	go ssh.DiscardRequests(events)
	request, err := http.ReadRequest(bufio.NewReader(stream))
	if err != nil {
		return err
	}
	defer request.Body.Close()
	if request.Method != http.MethodPost || request.URL.Path != "/v2/pairings" {
		return fmt.Errorf("missing pairing request")
	}
	if _, err := io.Copy(io.Discard, request.Body); err != nil {
		return err
	}
	_, err = io.WriteString(stream, "HTTP/1.1 201 Created\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
	return err
}
