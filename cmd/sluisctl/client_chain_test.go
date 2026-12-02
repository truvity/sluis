package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"
)

func chainCert(t *testing.T, cn string, ca bool, parent *x509.Certificate, parentKey *ecdsa.PrivateKey) (*x509.Certificate, *ecdsa.PrivateKey, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  ca,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	if parent == nil {
		parent, parentKey = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, parentKey)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return parsed, key, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// The certificate file carries the leaf and the intermediates, never the
// root, so libpq presents the path and a server needs only its roots.
func TestClientChainAddsIntermediatesNotTheRoot(t *testing.T) {
	root, rootKey, rootPEM := chainCert(t, "root", true, nil, nil)
	inter, interKey, interPEM := chainCert(t, "issuing", true, root, rootKey)
	_, _, leafPEM := chainCert(t, "person@example.com", false, inter, interKey)

	got := clientChain(leafPEM, interPEM+rootPEM+interPEM)
	if !strings.HasPrefix(got, strings.TrimSpace(leafPEM)) {
		t.Fatalf("the leaf is not first:\n%s", got)
	}
	if strings.Count(got, "BEGIN CERTIFICATE") != 2 {
		t.Errorf("want the leaf and the one intermediate, got %d certificates", strings.Count(got, "BEGIN CERTIFICATE"))
	}
	if strings.Contains(got, strings.TrimSpace(rootPEM)) {
		t.Error("the self-signed root was written into the client certificate file")
	}

	if only := clientChain(leafPEM, rootPEM); strings.Count(only, "BEGIN CERTIFICATE") != 1 {
		t.Error("a chain of only the root should leave the leaf alone")
	}
	if bad := clientChain(leafPEM, "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"); bad != strings.TrimSpace(leafPEM)+"\n" {
		t.Error("an unreadable chain should leave the leaf alone")
	}
}
