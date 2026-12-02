package rosterapp_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/truvity/sluis/internal/rosterapp"
)

func selfSigned(t *testing.T, cn string, ca bool) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), BasicConstraintsValid: true, IsCA: ca}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// withTrustRoots is a service document whose console.trust.roots names a file
// holding body.
func withTrustRoots(t *testing.T, body []byte) (string, string) {
	t.Helper()
	dir := t.TempDir()
	roots := filepath.Join(dir, "roots.pem")
	if body != nil {
		if err := os.WriteFile(roots, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(dir, "sluis.yaml")
	doc := "apiVersion: sluis.truvity.github.io/sluis/v3\nissuerURL: https://access.example\n" +
		"listen: {address: ':0'}\nprobes: {address: ':0'}\nports: {adapter: memory}\n" +
		"console: {trust: {roots: " + roots + "}}\n"
	if err := os.WriteFile(file, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	return file, roots
}

func TestTheTrustRootsAreReadAtLoad(t *testing.T) {
	file, roots := withTrustRoots(t, selfSigned(t, "Example Root", true))
	cfg, err := rosterapp.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TrustRoots != roots {
		t.Errorf("TrustRoots = %q", cfg.TrustRoots)
	}
	app, err := rosterapp.New(context.Background(), cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	app.Close()
}

func TestABadTrustRootsBundleRefusesToLoad(t *testing.T) {
	for name, body := range map[string][]byte{
		"missing": nil,
		"empty":   {},
		"a leaf":  selfSigned(t, "service.example.com", false),
		"no PEM":  []byte("roots go here\n"),
	} {
		file, _ := withTrustRoots(t, body)
		_, err := rosterapp.Load(file)
		if err == nil || !strings.Contains(err.Error(), "console.trust.roots") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
