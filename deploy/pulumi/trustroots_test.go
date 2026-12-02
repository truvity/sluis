package sluispulumi_test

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

	"go.yaml.in/yaml/v3"

	sluisconfig "github.com/truvity/sluis/config"
	arp "github.com/truvity/sluis/deploy/pulumi"
)

// rootPEM is a self-signed certificate, a CA or not, as PEM.
func rootPEM(t *testing.T, cn string, ca bool) string {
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
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// trustRootsOf is `console.trust.roots` of a rendered service document.
func trustRootsOf(t *testing.T, doc string) any {
	t.Helper()
	var m map[string]any
	if err := yaml.Unmarshal([]byte(doc), &m); err != nil {
		t.Fatal(err)
	}
	console, _ := m["console"].(map[string]any)
	trust, _ := console["trust"].(map[string]any)
	return trust["roots"]
}

// The bundle is a file in the one configuration layer, and the document the
// function loads names it, whether it comes from Config or an Installation.
func TestTrustRootsAreInTheLayerAndTheServeDocumentNamesThem(t *testing.T) {
	bundle := rootPEM(t, "Example Root G1", true) + rootPEM(t, "Example Root G2", true)
	for name, e := range map[string]estate{
		"config": {mutate: func(a *arp.LambdaArgs) { a.TrustRoots = "# the roots\n" + bundle }},
		"installation": withInstallation(exampleInstallation(t), func(a *arp.LambdaArgs) {
			a.TrustRoots = "# the roots\n" + bundle
		}),
	} {
		t.Run(name, func(t *testing.T) {
			rec, _ := mustLambda(t, e)
			files := layerFiles(t, rec)
			if files["sluis/trust-roots.pem"] != bundle {
				t.Errorf("the layer's bundle is not the certificates given:\n%s", files["sluis/trust-roots.pem"])
			}
			if n := len(files); n != 3 {
				t.Errorf("the layer holds %d files, want the two documents and the bundle: %v", n, keysOf(files))
			}
			if got := trustRootsOf(t, files["sluis/sluis.yaml"]); got != "/opt/sluis/trust-roots.pem" || arp.TrustRootsPath != "/opt/sluis/trust-roots.pem" {
				t.Errorf("console.trust.roots = %v", got)
			}
		})
	}

	// Without a bundle there is no file and no key.
	rec, _ := mustLambda(t, estate{})
	files := layerFiles(t, rec)
	if _, ok := files["sluis/trust-roots.pem"]; ok || trustRootsOf(t, files["sluis/sluis.yaml"]) != nil {
		t.Errorf("a stack without trust roots changed: %v", keysOf(files))
	}
}

// What the issuer would refuse at start is refused before anything is published.
func TestABadTrustRootsBundleFailsTheDeploy(t *testing.T) {
	for name, bundle := range map[string]string{
		"not a PEM": "roots go here",
		"a leaf":    rootPEM(t, "service.example.com", false),
		"a key":     rootPEM(t, "Example Root", true) + "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n",
	} {
		_, _, err := buildLambda(t, estate{mutate: func(a *arp.LambdaArgs) { a.TrustRoots = bundle }})
		if err == nil || !strings.Contains(err.Error(), "LambdaArgs.TrustRoots") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The file must be in the layer, and only the library puts it there.
func TestADocumentThatNamesItsOwnTrustRootsIsRefused(t *testing.T) {
	in := exampleInstallation(t)
	in.Console = &sluisconfig.Console{Trust: &sluisconfig.ConsoleTrust{Roots: "/etc/roots.pem"}}
	bundle := rootPEM(t, "Example Root", true)
	for name, e := range map[string]estate{
		"without TrustRoots": withInstallation(in, nil),
		"another path":       withInstallation(in, func(a *arp.LambdaArgs) { a.TrustRoots = bundle }),
	} {
		if _, _, err := buildLambda(t, e); err == nil || !strings.Contains(err.Error(), "console.trust.roots") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
