package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"ideploy/internal/server"
)

func TestPairingInvitationContainsBootstrapDetails(t *testing.T) {
	publicKey, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostKey, err := ssh.NewPublicKey(publicKey)
	if err != nil {
		t.Fatal(err)
	}
	privateKey, err := server.NewSharedTunnelKey()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	invite := sharedPairingInvitation{
		ServerID: "fixture", Host: "test.example", Port: 2222, User: "sync",
		Code: strings.Repeat("ad", 24), Expiry: now.Add(time.Minute),
		Access: server.SharedTunnelAccess{PrivateKey: privateKey, HostKeys: []string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hostKey)))}},
	}
	text, err := encodeSharedPairing(invite)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeSharedPairing("  "+text+"\n", now)
	if err != nil {
		t.Fatal(err)
	}
	if got.connection().Host != "test.example" || got.endpoint() != "sync@test.example:2222" || got.Code != invite.Code ||
		got.Access.PrivateKey != invite.Access.PrivateKey || got.Access.HostKeys[0] != invite.Access.HostKeys[0] {
		t.Fatal("joining device lost transport or pairing information")
	}
	if _, err := decodeSharedPairing(text, invite.Expiry); err == nil {
		t.Fatal("expired pairing information was accepted")
	}
	if _, err := decodeSharedPairing(invite.Code, now); err == nil {
		t.Fatal("old pairing code was accepted")
	}
	invite.Access.PrivateKey = ""
	invite.Access.Password = " " + rand.Text() + " "
	passwordInfo, err := encodeSharedPairing(invite)
	if err != nil {
		t.Fatal(err)
	}
	passwordInvite, err := decodeSharedPairing(passwordInfo, now)
	if err != nil || passwordInvite.Access.Password != invite.Access.Password || passwordInvite.Access.PrivateKey != "" {
		t.Fatal("password-authenticated invitation changed the credential")
	}

	invite.Host = "test.example\nextra"
	text, err = encodeSharedPairing(invite)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeSharedPairing(text, now); err == nil {
		t.Fatal("invalid SSH endpoint was accepted")
	}
}
