package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/truvity/sluis/internal/trustroots"
)

// trustIssuer is the issuer the saved roots in these tests were read from.
const trustIssuer = "https://issuer.example.com"

// trustTestCA is a self-signed CA certificate as PEM, with its fingerprint.
func trustTestCA(t *testing.T, cn string) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), hex.EncodeToString(sum[:])
}

// withTrustRoots has the fake issuer publish bundle as its trust.roots.
func withTrustRoots(t *testing.T, iss *fakeBackupIssuer, doc string, bundle string) {
	t.Helper()
	parsed, err := trustroots.Parse([]byte(bundle))
	if err != nil {
		parsed = trustroots.Bundle{PEM: bundle}
	}
	var m map[string]any
	if err = json.Unmarshal([]byte(doc), &m); err != nil {
		t.Fatal(err)
	}
	m["trust"] = map[string]any{"roots": parsed}
	body, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	iss.mu.Lock()
	iss.config = string(body)
	iss.mu.Unlock()
}

func loginHook(t *testing.T, iss *fakeBackupIssuer) {
	t.Helper()
	loginAfterConfiguration(t.Context(), Config{Issuer: iss.server.URL, ClientID: "sluisctl"})
}

func TestLoginSavesTheTrustRootsBesideTheBackupAndRefreshesThem(t *testing.T) {
	routeEnv(t, &fakeLambda{})
	iss := newFakeBackupIssuer(t)
	root, fingerprint := trustTestCA(t, "Example Root G1")
	withTrustRoots(t, iss, iss.config, root)
	buf := captureRouteStderr(t)

	loginHook(t, iss)
	saved, err := readConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	if saved.Backup.Endpoint != routeBackupARN {
		t.Errorf("the backup was not saved beside it: %+v", saved.Backup)
	}
	tr := saved.Trust
	if tr.Issuer != iss.server.URL || len(tr.Roots) != 1 || tr.Roots[0].SHA256 != fingerprint || tr.Roots[0].Subject != "CN=Example Root G1" {
		t.Fatalf("trust = %+v", tr)
	}
	dir, _ := configDir()
	if tr.File != filepath.Join(dir, trustRootsFile) {
		t.Errorf("file = %q", tr.File)
	}
	if got, _ := os.ReadFile(tr.File); string(got) != root {
		t.Errorf("the saved copy = %q", got)
	}
	if !strings.Contains(buf.String(), fingerprint) {
		t.Errorf("a new bundle is not listed: %q", buf.String())
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if !strings.Contains(string(raw), "trust:") || !strings.Contains(string(raw), "sha256: "+fingerprint) {
		t.Errorf("config.yaml:\n%s", raw)
	}

	// The same bundle again says nothing; a new one replaces it.
	buf.Reset()
	loginHook(t, iss)
	if buf.Len() != 0 {
		t.Errorf("an unchanged bundle is listed: %q", buf.String())
	}
	next, nextFingerprint := trustTestCA(t, "Example Root G2")
	withTrustRoots(t, iss, iss.config, root+next)
	loginHook(t, iss)
	saved, _ = readConfigFile()
	if len(saved.Trust.Roots) != 2 || saved.Trust.Roots[1].SHA256 != nextFingerprint {
		t.Errorf("the refresh: %+v", saved.Trust)
	}
	if got, _ := os.ReadFile(saved.Trust.File); string(got) != root+next {
		t.Errorf("the refreshed copy = %q", got)
	}
}

func TestATrustOnlyDocumentLeavesTheBackupAlone(t *testing.T) {
	routeEnv(t, &fakeLambda{})
	iss := newFakeBackupIssuer(t)
	path, _ := configPath()
	writeTestFile(t, path, "clientId: sluisctl\nbackup:\n  endpoint: by-hand\n", 0o600)
	root, _ := trustTestCA(t, "Example Root")
	withTrustRoots(t, iss, `{"issuer":"`+iss.server.URL+`"}`, root)
	_ = captureRouteStderr(t)
	loginHook(t, iss)
	saved, _ := readConfigFile()
	if saved.Backup.Endpoint != "by-hand" || len(saved.Trust.Roots) != 1 {
		t.Errorf("saved = %+v", saved)
	}
}

func TestLoginForgetsTrustRootsTheIssuerNoLongerPublishes(t *testing.T) {
	for name, publish := range map[string]func(*fakeBackupIssuer){
		"a document without trust": func(iss *fakeBackupIssuer) {
			iss.mu.Lock()
			iss.config = `{"issuer":"` + iss.server.URL + `","instance":"example"}`
			iss.mu.Unlock()
		},
		"no document": func(iss *fakeBackupIssuer) { iss.mu.Lock(); iss.configStatus = http.StatusNotFound; iss.mu.Unlock() },
	} {
		t.Run(name, func(t *testing.T) {
			routeEnv(t, &fakeLambda{})
			iss := newFakeBackupIssuer(t)
			root, _ := trustTestCA(t, "Example Root")
			withTrustRoots(t, iss, iss.config, root)
			_ = captureRouteStderr(t)
			loginHook(t, iss)
			file := savedTrustRoots()
			if file == "" {
				t.Fatal("nothing saved")
			}
			publish(iss)
			loginHook(t, iss)
			if saved, _ := readConfigFile(); len(saved.Trust.Roots) != 0 || saved.Trust.File != "" {
				t.Errorf("trust = %+v", saved.Trust)
			}
			if _, err := os.Stat(file); !os.IsNotExist(err) {
				t.Errorf("the copy is still there: %v", err)
			}
		})
	}
}

func TestAnIssuerThatFailsKeepsTheSavedRootsAndABadBundleIsNotSaved(t *testing.T) {
	routeEnv(t, &fakeLambda{})
	iss := newFakeBackupIssuer(t)
	root, _ := trustTestCA(t, "Example Root")
	withTrustRoots(t, iss, iss.config, root)
	buf := captureRouteStderr(t)
	loginHook(t, iss)

	iss.mu.Lock()
	iss.configStatus = http.StatusInternalServerError
	iss.mu.Unlock()
	loginHook(t, iss)
	if savedTrustRoots() == "" {
		t.Error("a failing issuer dropped the saved roots")
	}

	iss.mu.Lock()
	iss.configStatus = 0
	iss.mu.Unlock()
	withTrustRoots(t, iss, iss.config, "not a bundle")
	buf.Reset()
	loginHook(t, iss)
	if !strings.Contains(buf.String(), "could not save the installation's trust roots") {
		t.Errorf("stderr = %q", buf.String())
	}
	if got, _ := os.ReadFile(savedTrustRoots()); string(got) != root {
		t.Errorf("a bad bundle replaced the copy: %q", got)
	}
}

// --ca-cert, $BAO_CACERT, $VAULT_CACERT, then the saved copy, then nothing (the
// system's roots).
func TestTheOpenBAOCABundleFallsBackToTheSavedTrustRoots(t *testing.T) {
	routeEnv(t, &fakeLambda{})
	t.Setenv(envOpenBAOCACert, "")
	t.Setenv(envVaultCACert, "")
	if path, saved := openbaoCACert("", trustIssuer); path != "" || saved {
		t.Fatalf("nothing saved: %q %v", path, saved)
	}
	root, _ := trustTestCA(t, "Example Root")
	if _, _, err := saveTrustRoots(trustIssuer, trustroots.Bundle{PEM: root}); err != nil {
		t.Fatal(err)
	}
	copyPath := savedTrustRoots()
	if path, saved := openbaoCACert("", trustIssuer); path != copyPath || !saved {
		t.Errorf("saved copy: %q %v", path, saved)
	}
	t.Setenv(envVaultCACert, "/vault.pem")
	if path, saved := openbaoCACert("", trustIssuer); path != "/vault.pem" || saved {
		t.Errorf("$VAULT_CACERT: %q %v", path, saved)
	}
	t.Setenv(envOpenBAOCACert, "/bao.pem")
	if path, _ := openbaoCACert("", trustIssuer); path != "/bao.pem" {
		t.Errorf("$BAO_CACERT: %q", path)
	}
	if path, _ := openbaoCACert(" /flag.pem ", trustIssuer); path != "/flag.pem" {
		t.Errorf("--ca-cert: %q", path)
	}

	// Every command that reads the OpenBAO CA file takes it.
	t.Setenv(envOpenBAOCACert, "")
	t.Setenv(envVaultCACert, "")
	t.Setenv(envPgServerRoots, "")
	bao, _, err := parseBaoFlags([]string{"--issuer", trustIssuer, "--address", "https://openbao.example.com", "status"})
	if err != nil || bao.caCert != copyPath || !bao.caSaved || bao.roots == nil {
		t.Errorf("bao: %+v %v", bao, err)
	}
	pg, _, err := parsePgFlags("pg", []string{"--issuer", trustIssuer, "--address", "https://openbao.example.com", "--", "pg_dump"})
	if err != nil || pg.caCert != copyPath || !pg.caSaved {
		t.Errorf("pg: %+v %v", pg, err)
	}
	// psql's server roots: --server-roots, $SLUISCTL_PG_ROOTS, then the CA file,
	// which is the saved copy here, and only then the client chain.
	if pg.serverRoots != copyPath {
		t.Errorf("pg server roots: %q", pg.serverRoots)
	}
	t.Setenv(envPgServerRoots, copyPath+".mine")
	writeTestFile(t, copyPath+".mine", root, 0o600)
	pgArgs := []string{"--issuer", trustIssuer, "--address", "https://openbao.example.com", "--", "pg_dump"}
	if pg, _, err = parsePgFlags("pg", pgArgs); err != nil || pg.serverRoots != copyPath+".mine" {
		t.Errorf("$SLUISCTL_PG_ROOTS: %q %v", pg.serverRoots, err)
	}
	opts, err := resolveSSHKnownHostsOptions("", "https://openbao.example.com", "", trustIssuer)
	if err != nil || opts.roots == nil {
		t.Errorf("ssh known-hosts: %+v %v", opts, err)
	}
}

// bao trusts BAO_CACERT in place of the system's roots, so the saved copy is
// handed on only for a server it covers; a bundle the caller named always is.
func TestTheChildBaoIsGivenTheSavedRootsOnlyWhenTheyVerifyTheServer(t *testing.T) {
	saved := baoBundleVerifies
	t.Cleanup(func() { baoBundleVerifies = saved })
	verifies := false
	baoBundleVerifies = func(context.Context, string, string) bool { return verifies }

	request := baoRequest{address: "https://openbao.example.com", caCert: "/saved.pem", caSaved: true}
	if v := envValue(baoChildEnv(request, cachedBaoToken{Token: "t"}), "BAO_CACERT"); v == "/saved.pem" {
		t.Error("a bundle that does not verify the server was handed on")
	}
	verifies = true
	if v := envValue(baoChildEnv(request, cachedBaoToken{Token: "t"}), "BAO_CACERT"); v != "/saved.pem" {
		t.Errorf("BAO_CACERT = %q", v)
	}
	verifies = false
	request.caSaved = false
	if v := envValue(baoChildEnv(request, cachedBaoToken{Token: "t"}), "BAO_CACERT"); v != "/saved.pem" {
		t.Errorf("a named bundle: BAO_CACERT = %q", v)
	}
}

func TestBundleVerifiesIsTheServersChainToTheBundleAlone(t *testing.T) {
	server := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	dir := t.TempDir()
	own := filepath.Join(dir, "own.pem")
	writeTestFile(t, own, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})), 0o600)
	other := filepath.Join(dir, "other.pem")
	root, _ := trustTestCA(t, "Example Root")
	writeTestFile(t, other, root, 0o600)

	if !bundleVerifies(t.Context(), server.URL, own) {
		t.Error("the server's own root does not verify it")
	}
	if bundleVerifies(t.Context(), server.URL, other) {
		t.Error("another root verifies it")
	}
	if bundleVerifies(t.Context(), "http://"+strings.TrimPrefix(server.URL, "https://"), own) {
		t.Error("a plain http address verifies")
	}
}
