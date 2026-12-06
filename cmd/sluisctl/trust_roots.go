package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/truvity/sluis/internal/trustroots"
)

// The private roots an installation publishes (`console.trust.roots`, served in
// the issuer's /.well-known/sluis-configuration to a signed-in sluisctl).
// `login` saves them, refreshed at every login, as a PEM file beside
// config.yaml, and config.yaml's trust: section says where it is and what it
// holds. The saved copy is the default CA bundle of every command that talks to
// OpenBAO (--ca-cert), and the default server roots of `pg`/`psql`, after
// everything the caller set: a flag, an environment variable, PGSSLROOTCERT or
// a service file always wins.
//
// No signature covers the bundle (deferred): it is as good as the TLS
// connection to the issuer and the sign-in that read it.

// trustRootsFile is the saved copy's name in the configuration directory.
const trustRootsFile = "trust-roots.pem"

// TrustConfig is config.yaml's trust: section, which `login` owns.
type TrustConfig struct {
	// Issuer is the issuer the roots were read from.
	Issuer string `yaml:"issuer,omitempty"`
	// File is the saved PEM bundle.
	File string `yaml:"file,omitempty"`
	// Roots is what the bundle holds, to check against what you were told.
	Roots []trustroots.Root `yaml:"roots,omitempty"`
}

// saveTrustRoots writes the bundle the issuer published and records it.
// changed is whether it differs from the copy saved before.
func saveTrustRoots(issuer string, bundle trustroots.Bundle) (_ TrustConfig, changed bool, err error) {
	// The issuer checked it at load; a bundle that does not parse here is not
	// one to hand OpenBAO and psql.
	parsed, err := trustroots.Parse([]byte(bundle.PEM))
	if err != nil {
		return TrustConfig{}, false, fmt.Errorf("the issuer's trust roots: %w", err)
	}
	// The default profile's copy is beside config.yaml; a named profile keeps
	// its own in its directory, so signing in under it never replaces, or
	// clears, the roots the default profile uses.
	dir, err := stateDir()
	if err != nil {
		return TrustConfig{}, false, err
	}
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return TrustConfig{}, false, fmt.Errorf("create %s: %w", dir, err)
	}
	path := filepath.Join(dir, trustRootsFile)
	tmp, err := os.CreateTemp(dir, ".trust-roots-*")
	if err != nil {
		return TrustConfig{}, false, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err = tmp.WriteString(parsed.PEM); err != nil {
		_ = tmp.Close()
		return TrustConfig{}, false, err
	}
	if err = tmp.Close(); err != nil {
		return TrustConfig{}, false, err
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return TrustConfig{}, false, err
	}
	saved, err := readScopedConfig()
	if err != nil {
		return TrustConfig{}, false, err
	}
	next := TrustConfig{Issuer: issuer, File: path, Roots: parsed.Roots}
	changed = !slices.Equal(saved.Trust.Roots, next.Roots) || saved.Trust.Issuer != issuer
	saved.Trust = next
	return next, changed, saveScopedConfig(saved)
}

// clearTrustRoots forgets a saved copy: the issuer signed in at last publishes
// none, and roots from another installation are not this one's.
func clearTrustRoots() error {
	saved, err := readScopedConfig()
	if err != nil {
		return err
	}
	if saved.Trust.File == "" && len(saved.Trust.Roots) == 0 {
		return nil
	}
	if saved.Trust.File != "" {
		if err = os.Remove(saved.Trust.File); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	saved.Trust = TrustConfig{}
	return saveScopedConfig(saved)
}

// savedTrustRoots is the saved bundle's path, or "" when there is none that
// can be read. Never an error: a missing copy is the default it always was.
func savedTrustRoots() string {
	saved, err := readConfigFile()
	if err != nil || saved.Trust.File == "" {
		return ""
	}
	if _, err = os.Stat(saved.Trust.File); err != nil {
		return ""
	}
	return saved.Trust.File
}

// savedTrustRootsFor is savedTrustRoots for the issuer a command is about to
// use. The roots are the installation they were read from publishes, so they
// are offered only for that issuer: with another in use, path is "" and
// elsewhere names the issuer they were saved for. With no issuer to compare
// (none could be chosen) there are no private roots: a connection is never
// made on the strength of roots saved for some other installation.
func savedTrustRootsFor(issuer string) (path, elsewhere string) {
	path = savedTrustRoots()
	if path == "" {
		return "", ""
	}
	saved, err := readConfigFile()
	if err != nil {
		return "", ""
	}
	want, have := trimIssuer(issuer), trimIssuer(saved.Trust.Issuer)
	switch {
	case want == "":
		return "", ""
	case have != want:
		return "", saved.Trust.Issuer
	}
	return path, ""
}

func trimIssuer(issuer string) string {
	return strings.TrimSuffix(strings.TrimSpace(issuer), "/")
}

// trustIssuerInUse is the issuer a command would talk to, from the same
// choice every command makes (--issuer, $SLUISCTL_ISSUER, the pin, the one live
// session, the last sign-in), or "" when none can be made yet.
func trustIssuerInUse(issuerFlag string) string {
	cfg, err := loadConfig(issuerFlag, "")
	if err != nil {
		return ""
	}
	return cfg.Issuer
}

// openbaoCACert is the CA bundle for the OpenBAO connection: --ca-cert, then
// $BAO_CACERT, then $VAULT_CACERT, then the trust roots saved at login, when
// they were saved for issuer (the one in use; see [trustIssuerInUse]). saved
// says it came from the last, which a child `bao` is given only when it
// verifies the server (see [bundleVerifies]). With none, the system's roots.
func openbaoCACert(flagValue, issuer string) (path string, saved bool) {
	if path = strings.TrimSpace(flagValue); path != "" {
		return path, false
	}
	if path = firstEnv(envOpenBAOCACert, envVaultCACert); path != "" {
		return path, false
	}
	path, elsewhere := savedTrustRootsFor(issuer)
	if elsewhere != "" {
		_, _ = fmt.Fprintf(os.Stderr, "sluisctl: not using the saved trust roots: they are for %s, not %s; "+
			"pass --ca-cert, or sign in at %s to save its roots\n", elsewhere, trimIssuer(issuer), trimIssuer(issuer))
		return "", false
	}
	if path != "" {
		return path, true
	}
	return "", false
}

// bundleVerifies says whether the server at address presents a certificate
// that chains to the bundle at path ALONE. sluisctl's own connections add a
// bundle to the system's roots; a child `bao` given BAO_CACERT trusts that file
// in their place, so the saved copy is handed to it only for a server it
// covers, and an OpenBAO under a public CA keeps working as before.
func bundleVerifies(ctx context.Context, address, path string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return false
	}
	pem, err := os.ReadFile(path) //nolint:gosec // the copy login saved
	if err != nil {
		return false
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return false
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	dialer := &tls.Dialer{NetDialer: &net.Dialer{}, Config: &tls.Config{RootCAs: pool, ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(u.Hostname(), port))
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// loginAfterTrustRoots saves the document's trust.roots, or forgets the saved
// copy when the document has none. Best-effort, like the rest of login's hooks:
// a failure is said on stderr and never fails the sign-in. A new or changed
// bundle is listed, fingerprint and subject, so a person can check it.
func loginAfterTrustRoots(issuer string, doc *issuerConfiguration) {
	if doc == nil || doc.Trust.Roots == nil || doc.Trust.Roots.PEM == "" {
		if err := clearTrustRoots(); err != nil {
			_, _ = fmt.Fprintf(backupStderr, "sluisctl: could not forget the saved trust roots: %v\n", err)
		}
		return
	}
	saved, changed, err := saveTrustRoots(issuer, *doc.Trust.Roots)
	if err != nil {
		_, _ = fmt.Fprintf(backupStderr, "sluisctl: could not save the installation's trust roots: %v\n", err)
		return
	}
	if !changed {
		return
	}
	_, _ = fmt.Fprintf(backupStderr, "sluisctl: saved %d trust root(s) to %s:\n", len(saved.Roots), saved.File)
	for _, r := range saved.Roots {
		_, _ = fmt.Fprintf(backupStderr, "  %s  %s\n", r.SHA256, r.Subject)
	}
}
