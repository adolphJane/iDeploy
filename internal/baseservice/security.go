package baseservice

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"net"
	"time"
)

const AdminUsername = "ideploy_admin"

type AdminCredentials struct {
	Password string `json:"password"`
	Cert     string `json:"cert,omitempty"`
	Key      string `json:"key,omitempty"`
	Token    string `json:"token,omitempty"`
	Identity string `json:"identity,omitempty"`
}

func RandomSecret() (string, error) {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}

func NewAdmin(kind, hostname string) (AdminCredentials, string, error) {
	password, err := RandomSecret()
	if err != nil {
		return AdminCredentials{}, "", err
	}
	admin := AdminCredentials{Password: password}
	switch kind {
	case Kafka:
		ca, cert, key, err := newKafkaCertificate(hostname)
		admin.Cert, admin.Key = cert, key
		return admin, ca, err
	case Nacos:
		raw := make([]byte, 48)
		if _, err := rand.Read(raw); err != nil {
			return AdminCredentials{}, "", err
		}
		admin.Token = base64.StdEncoding.EncodeToString(raw)
		admin.Identity, err = RandomSecret()
		return admin, "", err
	}
	return admin, "", nil
}

func newKafkaCertificate(host string) (ca, certificate, privateKey string, err error) {
	issuerKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", "", err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", "", err
	}
	now := time.Now().UTC()
	newCert := func() (*x509.Certificate, error) {
		serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
		return &x509.Certificate{SerialNumber: serial, NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(5, 0, 0)}, err
	}
	issuer, err := newCert()
	if err != nil {
		return "", "", "", err
	}
	issuer.Subject = pkix.Name{CommonName: "iDeploy Kafka " + host}
	issuer.IsCA = true
	issuer.BasicConstraintsValid = true
	issuer.KeyUsage = x509.KeyUsageCertSign
	issuerDER, err := x509.CreateCertificate(rand.Reader, issuer, issuer, &issuerKey.PublicKey, issuerKey)
	if err != nil {
		return "", "", "", err
	}
	leaf, err := newCert()
	if err != nil {
		return "", "", "", err
	}
	leaf.Subject = pkix.Name{CommonName: host}
	leaf.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	leaf.KeyUsage = x509.KeyUsageDigitalSignature
	if ip := net.ParseIP(host); ip != nil {
		leaf.IPAddresses = []net.IP{ip}
	} else {
		leaf.DNSNames = []string{host}
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, issuer, &leafKey.PublicKey, issuerKey)
	if err != nil {
		return "", "", "", err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		return "", "", "", err
	}
	encode := func(label string, data []byte) string {
		return string(pem.EncodeToMemory(&pem.Block{Type: label, Bytes: data}))
	}
	return encode("CERTIFICATE", issuerDER), encode("CERTIFICATE", leafDER), encode("PRIVATE KEY", keyDER), nil
}
