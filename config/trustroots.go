package config

import "github.com/truvity/sluis/internal/trustroots"

type (
	// TrustRoots is a parsed bundle of private roots (`console.trust.roots`):
	// the certificates as PEM and each one's SHA-256 and subject.
	TrustRoots = trustroots.Bundle
	// TrustRoot is one certificate of a [TrustRoots].
	TrustRoot = trustroots.Root
)

// ParseTrustRoots holds a PEM bundle to what the issuer accepts in
// `console.trust.roots` at load: every block a CERTIFICATE that parses as an
// X.509 CA certificate, and at least one.
func ParseTrustRoots(pem []byte) (TrustRoots, error) { return trustroots.Parse(pem) }
