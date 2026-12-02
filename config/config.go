package config

import (
	internal "github.com/truvity/sluis/internal/config"
	"github.com/truvity/sluis/internal/config/duration"
	"github.com/truvity/sluis/policy"
)

// The documents. These are the binary's own types.
type (
	// Sluis is the one service document (v3): the issuer, the console, the
	// directory hub and, under `controllers`, the controllers the process runs.
	Sluis = internal.Sluis
	// PolicyDocument is the policy document (v2): the access model's tables and
	// whom the exchange trusts, what an operator may make, what each controller
	// may change and what is copied out.
	PolicyDocument = internal.PolicyDocument
	// Document is what [Load] reads.
	Document = internal.Document
	// Duration is a time span as a document spells it: "30s", "2m", "168h".
	Duration = duration.Duration
	// Policy is the access model's tables, which a policy document holds.
	Policy = policy.Policy
)

// The sections of the service document an installation carries through
// unchanged, under the same key.
type (
	// Log is `log`.
	Log = internal.Log
	// Lifetimes is `lifetimes`: how long what the issuer hands out lives.
	Lifetimes = internal.Lifetimes
	// AgentLifetimes is `lifetimes.agent`: the agent session class's own.
	AgentLifetimes = internal.AgentLifetimes
	// HSTS is `hsts`: the Strict-Transport-Security header the issuer and the
	// console send on a response that arrived over https.
	HSTS = internal.HSTS
	// Freshness is `freshness`: how the directory's snapshot is kept current.
	Freshness = internal.Freshness
	// Secrets is `secrets`: how the secrets a document names are delivered.
	Secrets = internal.Secrets
	// Recovery is `recovery`: the sign-in that needs no directory.
	Recovery = internal.Recovery
	// Conformance is `conformance`: the test account of the conformance harness.
	Conformance = internal.Conformance
	// Login is `login`: how a person signs in to the console.
	Login = internal.Login
	// Console is `console`: where the console is published.
	Console = internal.Console
	// ConsoleTrust is `console.trust`: the private roots the issuer hands a
	// signed-in sluisctl.
	ConsoleTrust = internal.ConsoleTrust
	// OAuthClient is `oauthClient`: the client registered with the directory backend.
	OAuthClient = internal.OAuthClient
	// SigningKey is `signingKey`: where the issuer's keys are and how they rotate.
	SigningKey = internal.SigningKey
	// Valkey is `valkey`: the shared store for logins in progress.
	Valkey = internal.Valkey
	// Directory is `directory`: the corporate directories declared.
	Directory = internal.Directory
	// Audit is `audit`: the audit installation the service records to.
	Audit = internal.Audit
	// AdapterChoice names the adapter of one concern and its settings.
	AdapterChoice = internal.AdapterChoice
	// CloudflareSection is the service document's `cloudflare`: the accounts
	// and presets. [Cloudflare] adds the policy's grants to it.
	CloudflareSection = internal.Cloudflare
	// CloudflareAccount is one Cloudflare account and its minter credential's address.
	CloudflareAccount = internal.CloudflareAccount
	// CloudflarePreset is one thing sluis mints.
	CloudflarePreset = internal.CloudflarePreset
	// CloudflareGrant opens presets to a group or a CI job.
	CloudflareGrant = internal.CloudflareGrant
)

// Group is the group of the documents' kinds: an apiVersion is
// `<Group>/<document>/v<N>`.
const Group = internal.Group

// CloudflareStoredRefPrefix begins the address of the credential the Cloudflare
// module rotates for a preset with `store: external`:
// `external/cloudflare/<preset>`, which `ports.blob.s3.credentialsRef` may name.
const CloudflareStoredRefPrefix = internal.CloudflareStoredRefPrefix

// CloudflareStoredRef reports whether ref is a stored preset credential's
// address, and the preset it names.
func CloudflareStoredRef(ref string) (preset string, ok bool) {
	return internal.CloudflareStoredRef(ref)
}

// The values of a Cloudflare preset's `store`: `external` (the default) has the
// schedule rotate the preset into external/cloudflare/<preset>; `none` makes it
// on-demand only, with nothing stored.
const (
	CloudflareStoreExternal = internal.CloudflareStoreExternal
	CloudflareStoreNone     = internal.CloudflareStoreNone
)

// EnvConfig is the variable that names the service document when a process is
// given no --config.
const EnvConfig = internal.EnvConfig

// APIVersion is the apiVersion this build writes for one document: `sluis`
// (v3), `policy` (v2) or `installation` (v1).
func APIVersion(document string) string {
	if document == "installation" {
		return Group + "/installation/v1"
	}
	return internal.APIVersion(document)
}

// Load reads one document from a file, holds it to its schema and decodes it.
// A v2 document is validated as it stands; an older one the binary still reads
// is converted. For the policy document the semantic checks run too.
func Load[T Document](file string) (*T, error) { return internal.Load[T](file) }

// Validate checks a decoded document against its authored schema: name is
// `sluis`, `policy` or `installation`. The chart's tests call it on what the
// chart renders.
func Validate(name string, doc any) error { return internal.Validate(name, doc) }

// RenderPolicyLayers builds the one canonical policy document from a file or a
// directory of layers (a v1 policy file, an access document, or a policy
// document fragment), merged in name order and held to every check the service
// runs at start. It is what `sluisctl policy render` runs; an estate that
// writes an [Installation] has no layers to merge and calls [Render].
func RenderPolicyLayers(path string) (*PolicyDocument, error) { return internal.Render(path) }

// DeclaredSecret is one secret the service document and the policy declare:
// the installation must hold it, and a deploy-time check looks for it. Name is
// where layout v4 keeps it below `internal/config/`; for a Ref (a Cloudflare
// minter, the S3 credentials document) it is the internal address the
// document gives, the same on every layout.
type DeclaredSecret = internal.DeclaredSecret

// DeclaredSecrets is the set of secrets svc and pol declare, sorted and without
// repeats; pol may be nil. It reads nothing, and no value is in it. It is what
// a deploy-time check (`{"kind":"check"}`, `sluis check`) looks for.
func DeclaredSecrets(svc *Sluis, pol *PolicyDocument) []DeclaredSecret {
	if svc == nil {
		return internal.DeclaredSecrets(nil, pol)
	}
	return internal.DeclaredSecrets(&svc.Serve, pol)
}
