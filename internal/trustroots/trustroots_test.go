package trustroots_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/truvity/sluis/internal/trustroots"
)

// certificate is a self-signed certificate for cn, a CA or not, as PEM, with its DER.
func certificate(t *testing.T, cn string, ca bool) (string, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: cn, Organization: []string{"Example"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		BasicConstraintsValid: true,
		IsCA:                  ca,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), der
}

func TestABundleOfCAsGivesEachRootsFingerprintAndSubject(t *testing.T) {
	t.Parallel()
	one, oneDER := certificate(t, "Example Root G1", true)
	two, twoDER := certificate(t, "Example Root G2", true)
	b, err := trustroots.Parse([]byte("# the roots\n" + one + "\n" + two))
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Roots) != 2 {
		t.Fatalf("roots: %+v", b.Roots)
	}
	for i, der := range [][]byte{oneDER, twoDER} {
		sum := sha256.Sum256(der)
		if b.Roots[i].SHA256 != hex.EncodeToString(sum[:]) {
			t.Errorf("root %d: fingerprint %s", i, b.Roots[i].SHA256)
		}
	}
	if b.Roots[0].Subject != "CN=Example Root G1,O=Example" {
		t.Errorf("subject: %q", b.Roots[0].Subject)
	}
	if b.PEM != one+two || strings.Contains(b.PEM, "# the roots") {
		t.Errorf("the PEM is not the certificates alone: %q", b.PEM)
	}
}

func TestABundleThatIsNotCACertificatesIsRefused(t *testing.T) {
	t.Parallel()
	ca, _ := certificate(t, "Example Root", true)
	leaf, _ := certificate(t, "service.example.com", false)
	for name, body := range map[string]string{
		"empty":          "",
		"no PEM":         "not a certificate\n",
		"a leaf":         ca + leaf,
		"a key":          ca + "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n",
		"garbage DER":    "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n",
		"trailing text":  ca + "and then some\n",
		"a broken block": ca + "-----BEGIN CERTIFICATE-----\nAAAA\n",
	} {
		if _, err := trustroots.Parse([]byte(body)); err == nil {
			t.Errorf("%s is accepted", name)
		}
	}
}

func TestLoadNamesTheFileItRefuses(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "roots.pem")
	if _, err := trustroots.Load(path); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("a missing file: %v", err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := trustroots.Load(path); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("an empty file: %v", err)
	}
	if _, err := trustroots.Open(path, nil); err == nil {
		t.Error("Open accepts an empty file")
	}
}

// A mounted ConfigMap changes under the process: a good change is served at
// once, a bad one keeps the last good bundle.
func TestAFileIsReadAgainWhenItChanges(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "roots.pem")
	one, _ := certificate(t, "Example Root G1", true)
	two, _ := certificate(t, "Example Root G2", true)
	write := func(body string) {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(one)
	f, err := trustroots.Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Current(t.Context()); len(got.Roots) != 1 {
		t.Fatalf("first read: %+v", got.Roots)
	}
	write(one + two)
	if got := f.Current(t.Context()); len(got.Roots) != 2 {
		t.Fatalf("after a good change: %+v", got.Roots)
	}
	write("not a bundle")
	if got := f.Current(t.Context()); len(got.Roots) != 2 {
		t.Fatalf("a bad change is served: %+v", got.Roots)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := f.Current(t.Context()); len(got.Roots) != 2 {
		t.Fatalf("a removed file is served: %+v", got.Roots)
	}
	write(two)
	if got := f.Current(t.Context()); len(got.Roots) != 1 || got.PEM != two {
		t.Fatalf("after it came back: %+v", got.Roots)
	}
}
