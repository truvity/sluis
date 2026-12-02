// Package trustroots reads an installation's bundle of private roots: the PEM
// file of CA certificates that a laptop should trust for the installation's
// own services (OpenBAO, PostgreSQL), which the issuer hands a signed-in
// `sluisctl` in its /.well-known/sluis-configuration (`console.trust.roots`).
//
// A bundle is certificates only, and every one is a CA: a bundle that holds a
// leaf, a key, or anything that is not a certificate is refused, so a mistake
// in the file stops the installation from loading rather than reaching every
// laptop.
package trustroots

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
)

// Root is one certificate of a bundle, as a person checks it against what
// they were told out of band.
type Root struct {
	// SHA256 is the SHA-256 of the certificate's DER, in lowercase hex.
	SHA256 string `json:"sha256"`
	// Subject is the certificate's subject, in RFC 2253 form.
	Subject string `json:"subject"`
}

// Bundle is a parsed bundle: the certificates as PEM, and each one's
// fingerprint and subject, in the file's order.
type Bundle struct {
	// PEM is the certificates re-encoded, one CERTIFICATE block each: text
	// around the blocks in the file is not carried.
	PEM   string `json:"pem"`
	Roots []Root `json:"certificates"`
}

// Parse reads a PEM bundle. Every block must be a CERTIFICATE that parses as
// an X.509 CA certificate (basic constraints with CA set), and there must be
// at least one.
func Parse(data []byte) (Bundle, error) {
	var (
		out  Bundle
		text bytes.Buffer
		rest = data
	)
	for n := 1; ; n++ {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			return Bundle{}, fmt.Errorf("block %d is a %q, not a CERTIFICATE: the bundle holds CA certificates only", n, block.Type)
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return Bundle{}, fmt.Errorf("block %d is not an X.509 certificate: %w", n, err)
		}
		if !cert.BasicConstraintsValid || !cert.IsCA {
			return Bundle{}, fmt.Errorf("block %d (%s) is not a CA certificate", n, cert.Subject)
		}
		sum := sha256.Sum256(cert.Raw)
		out.Roots = append(out.Roots, Root{SHA256: hex.EncodeToString(sum[:]), Subject: cert.Subject.String()})
		_ = pem.Encode(&text, &pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
	}
	if len(bytes.TrimSpace(rest)) > 0 && len(out.Roots) > 0 {
		return Bundle{}, errors.New("text after the last certificate is not a PEM block")
	}
	if len(out.Roots) == 0 {
		return Bundle{}, errors.New("it holds no PEM certificate")
	}
	out.PEM = text.String()
	return out, nil
}

// Load reads and parses the bundle at path. An unreadable, empty or non-CA
// bundle is an error that names the file.
func Load(path string) (Bundle, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the file the installation names
	if err != nil {
		return Bundle{}, fmt.Errorf("the trust roots %s: %w", path, err)
	}
	b, err := Parse(data)
	if err != nil {
		return Bundle{}, fmt.Errorf("the trust roots %s: %w", path, err)
	}
	return b, nil
}

// File is a bundle read again whenever its content changes, as a mounted
// ConfigMap's does without a restart. A change that does not parse keeps the
// last good bundle and is logged: the installation loaded with a good one,
// and a laptop is better served by it than by none.
type File struct {
	path string
	log  *slog.Logger

	mu      sync.Mutex
	raw     []byte
	current Bundle
	// refused is the content last refused, and unreadable whether the last
	// read failed, so one bad edit is logged once.
	refused    []byte
	unreadable bool
}

// Open reads the bundle at path, which must be good now (see [Load]).
func Open(path string, log *slog.Logger) (*File, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the file the installation names
	if err != nil {
		return nil, fmt.Errorf("the trust roots %s: %w", path, err)
	}
	b, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("the trust roots %s: %w", path, err)
	}
	if log == nil {
		log = slog.Default()
	}
	return &File{path: path, log: log, raw: data, current: b}, nil
}

// Path is the file read.
func (f *File) Path() string { return f.path }

// Current is the bundle as the file holds it now, or the last good one.
func (f *File) Current(ctx context.Context) Bundle {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, err := os.ReadFile(f.path)
	switch {
	case err != nil:
		if !f.unreadable {
			f.log.WarnContext(ctx, "the trust roots cannot be read again; serving the last good bundle",
				slog.String("path", f.path), slog.String("error", err.Error()))
			f.unreadable = true
		}
		return f.current
	case bytes.Equal(data, f.raw):
		f.unreadable = false
		return f.current
	case f.refused != nil && bytes.Equal(data, f.refused):
		return f.current
	}
	f.unreadable = false
	b, err := Parse(data)
	if err != nil {
		f.log.WarnContext(ctx, "the trust roots changed and are refused; serving the last good bundle",
			slog.String("path", f.path), slog.String("error", err.Error()))
		f.refused = data
		return f.current
	}
	f.raw, f.current, f.refused = data, b, nil
	f.log.InfoContext(ctx, "the trust roots changed", slog.String("path", f.path), slog.Int("certificates", len(b.Roots)))
	return f.current
}
