# 0065 — The issuer hands the CLI the bundle of private roots, and the CLI trusts it by default

**Status:** Accepted
**Date:** 2026-12-02

Proposal: [issue #2028](https://github.com/truvity/sluis/issues/2028).

## Context

The CLI connects a person's machine to servers whose certificates chain to private roots: OpenBao, and the database servers it opens a client-certificate connection to. Today it trusts, for a database server, the CA chain returned with the client certificate. A server whose certificate chains to another private root then fails `verify-full`, although the client certificate is accepted ([#2028](https://github.com/truvity/sluis/issues/2028)). A machine needs every private root that a server of the installation may chain to, including the next generation's roots ahead of their rollout, and it needs them from a source it already trusts.

The CLI already signs in at the issuer over the issuer's public TLS, and reads the issuer's discovery document for the CLI as a signed-in client. The installation knows its roots; the deployment commits them.

The owner decided on 2026-12-02.

## Decision

- **An installation setting names the bundle.** The setting is the path of a PEM file of the private roots that a person's machine should trust. On Kubernetes the chart may mount the file from a ConfigMap.
- **The issuer serves it as `trust.roots`.** The discovery document for the CLI carries the PEM bundle, and for each root the SHA-256 fingerprint of its DER certificate and its subject ([REQ-PKI-060](/requirements/pki/#REQ-PKI-060)). It is served on the same terms as the document: only to a signed-in CLI ([REQ-PKI-061](/requirements/pki/#REQ-PKI-061)). An installation with no setting serves no `trust.roots`.
- **The CLI saves it at every login** and replaces the bundle it saved before ([REQ-PKI-062](/requirements/pki/#REQ-PKI-062)).
- **The saved bundle is the default trust** for the OpenBao connection and for a database server's certificate ([REQ-PKI-063](/requirements/pki/#REQ-PKI-063)). An explicit flag, environment variable or libpq setting (`PGSSLROOTCERT`, a service file's `sslrootcert`) always wins ([REQ-PKI-064](/requirements/pki/#REQ-PKI-064)).
- **Integrity is the authenticated document over the issuer's public TLS.** The bundle carries no signature of its own for now. The fingerprints let an operator compare what a machine saved with the deployment's committed roots.
- **Rotation follows the login.** A root enters the bundle at least one full session lifetime before any server switches to it ([REQ-PKI-065](/requirements/pki/#REQ-PKI-065)), and leaves only once no server chains to it ([REQ-PKI-066](/requirements/pki/#REQ-PKI-066)).

## Consequences

- A person needs no file by hand: signing in brings the roots, and the next login brings a changed set.
- A machine that never signs in again keeps its old bundle. The rotation rule bounds this to one session lifetime for a machine that is in use.
- The issuer becomes a source of trust for private servers. Anyone who can change the setting, or the issuer's answer, can add a root that the CLI trusts; the authenticated document and the public TLS bound who can, and the fingerprints let an operator see it.
- What must follow: the setting and its chart value, the field in the discovery document for the CLI, the saved file and the default in the CLI, and the tests of the records above.

## Roads not taken

- **The chain returned with the client certificate.** What the CLI does today; it fails as soon as a server chains to another private root.
- **A bundle file on each machine, defaulting to the OpenBao CA file.** Every machine would need the file and every rotation a new copy, and nothing tells a person that the copy is stale.
- **A public document with no sign-in.** A static file anyone can fetch adds a channel to protect and a URL to publish, for roots that only a signed-in CLI uses.
- **A signature over the bundle now.** It would need a signing key and a pin on every machine before the first bundle is served; the authenticated document over public TLS covers the case meanwhile.

## Follow-ups

- The setting, `trust.roots`, the saved bundle and its use as the default: [#2028](https://github.com/truvity/sluis/issues/2028).
- Open: a signature over `trust.roots`, deferred by the owner on 2026-12-02.
