//! What the config tests share: a pipeline that signs documents with a key made for the test, and the local
//! installation's config documents.
#![allow(dead_code, clippy::unwrap_used, clippy::expect_used)] // each test file uses some of it

use std::path::{Path, PathBuf};
use std::time::Duration;

use aws_lc_rs::rand::SystemRandom;
use aws_lc_rs::signature::{ECDSA_P384_SHA384_FIXED_SIGNING, EcdsaKeyPair, KeyPair};
use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use serde_json::json;
use store::bootstrap::{Bootstrap, Destination, Publisher};

/// The prefix of a P-384 SubjectPublicKeyInfo (RFC 5480), before the 97-byte point.
const SPKI_PREFIX: [u8; 23] = [
    0x30, 0x76, 0x30, 0x10, 0x06, 0x07, 0x2a, 0x86, 0x48, 0xce, 0x3d, 0x02, 0x01, 0x06, 0x05, 0x2b,
    0x81, 0x04, 0x00, 0x22, 0x03, 0x62, 0x00,
];

/// The config documents of the local installation, by kind segment: one of every config kind of the registry (the block
/// loads every config kind, and `{}` is a kind the boundary does not configure), in the order of the declarations. The
/// items kinds are JSON in the Protobuf JSON mapping; `Policy` and `RegulatedPartyPolicy` are Cedar texts and
/// `GrantVocabulary` is YAML, each the opaque payload of its one item.
pub const LOCAL: [(&str, &str); 33] = [
    (
        "boundary",
        include_str!("../../../../tests/installations/local/config/boundary.json"),
    ),
    (
        "trust-anchors",
        include_str!("../../../../tests/installations/local/config/trust-anchors.json"),
    ),
    (
        "regulated-party",
        include_str!("../../../../tests/installations/local/config/regulated-party.json"),
    ),
    (
        "key-plan",
        include_str!("../../../../tests/installations/local/config/key-plan.json"),
    ),
    (
        "tunables",
        include_str!("../../../../tests/installations/local/config/tunables.json"),
    ),
    (
        "front-host",
        include_str!("../../../../tests/installations/local/config/front-host.json"),
    ),
    (
        "usage-emitter",
        include_str!("../../../../tests/installations/local/config/usage-emitter.json"),
    ),
    (
        "upstream",
        include_str!("../../../../tests/installations/local/config/upstream.json"),
    ),
    (
        "integration",
        include_str!("../../../../tests/installations/local/config/integration.json"),
    ),
    (
        "log-settings",
        include_str!("../../../../tests/installations/local/config/log-settings.json"),
    ),
    (
        "retention",
        include_str!("../../../../tests/installations/local/config/retention.json"),
    ),
    (
        "token-lifetime",
        include_str!("../../../../tests/installations/local/config/token-lifetime.json"),
    ),
    (
        "sign-in-methods",
        include_str!("../../../../tests/installations/local/config/sign-in-methods.json"),
    ),
    (
        "policy",
        include_str!("../../../../tests/installations/local/config/policy.cedar"),
    ),
    (
        "regulated-party-policy",
        include_str!("../../../../tests/installations/local/config/regulated-party-policy.cedar"),
    ),
    (
        "grant-vocabulary",
        include_str!("../../../../tests/installations/local/config/grant-vocabulary.yaml"),
    ),
    (
        "client-document-gate",
        include_str!("../../../../tests/installations/local/config/client-document-gate.json"),
    ),
    (
        "client-template",
        include_str!("../../../../tests/installations/local/config/client-template.json"),
    ),
    (
        "installation-client",
        include_str!("../../../../tests/installations/local/config/installation-client.json"),
    ),
    (
        "branding",
        include_str!("../../../../tests/installations/local/config/branding.json"),
    ),
    (
        "first-admin",
        include_str!("../../../../tests/installations/local/config/first-admin.json"),
    ),
    (
        "break-glass-passkey",
        include_str!("../../../../tests/installations/local/config/break-glass-passkey.json"),
    ),
    (
        "slack-app",
        include_str!("../../../../tests/installations/local/config/slack-app.json"),
    ),
    (
        "minter-bounds",
        include_str!("../../../../tests/installations/local/config/minter-bounds.json"),
    ),
    (
        "exchange-trust",
        include_str!("../../../../tests/installations/local/config/exchange-trust.json"),
    ),
    (
        "pki-profile",
        include_str!("../../../../tests/installations/local/config/pki-profile.json"),
    ),
    (
        "rate-bound",
        include_str!("../../../../tests/installations/local/config/rate-bound.json"),
    ),
    (
        "export-destination",
        include_str!("../../../../tests/installations/local/config/export-destination.json"),
    ),
    (
        "backup-plan",
        include_str!("../../../../tests/installations/local/config/backup-plan.json"),
    ),
    (
        "meter",
        include_str!("../../../../tests/installations/local/config/meter.json"),
    ),
    (
        "audit-log",
        include_str!("../../../../tests/installations/local/config/audit-log.json"),
    ),
    (
        "audit-witnesses",
        include_str!("../../../../tests/installations/local/config/audit-witnesses.json"),
    ),
    (
        "audit-catalogue",
        include_str!("../../../../tests/installations/local/config/audit-catalogue.json"),
    ),
];

/// A publisher: a key pair made for the test, which signs documents.
pub struct Pipeline {
    key: EcdsaKeyPair,
    pub kid: String,
}

impl Pipeline {
    pub fn new(kid: &str) -> Self {
        Self {
            key: EcdsaKeyPair::generate(&ECDSA_P384_SHA384_FIXED_SIGNING).unwrap(),
            kid: kid.into(),
        }
    }

    /// The entry the bootstrap file pins for this key.
    pub fn publisher(&self, co_signs: &[&str]) -> Publisher {
        let mut der = SPKI_PREFIX.to_vec();
        der.extend_from_slice(self.key.public_key().as_ref());
        Publisher {
            kid: self.kid.clone(),
            spki_der: der,
            spki_sha384: String::new(),
            co_signs: co_signs.iter().map(|s| (*s).to_owned()).collect(),
        }
    }

    /// The signature object of `payload` at `seq`, for the document of the kind with the segment `segment`: the
    /// protected header names the kind (signed-config.md "The document").
    pub fn signature(&self, segment: &str, payload: &[u8], seq: u64) -> serde_json::Value {
        let kind = sluis_registry::kind_by_segment(segment).unwrap().name;
        let protected = URL_SAFE_NO_PAD.encode(
            serde_json::to_vec(&json!({"alg": "ES384", "kid": self.kid, "seq": seq, "kind": kind}))
                .unwrap(),
        );
        let input = format!("{protected}.{}", URL_SAFE_NO_PAD.encode(payload));
        let sig = self
            .key
            .sign(&SystemRandom::new(), input.as_bytes())
            .unwrap();
        json!({"protected": protected, "signature": URL_SAFE_NO_PAD.encode(sig.as_ref())})
    }

    /// A document of `payload` at `seq`, signed by this key alone.
    pub fn sign(&self, segment: &str, payload: &[u8], seq: u64) -> Vec<u8> {
        document(payload, &[self.signature(segment, payload, seq)])
    }
}

/// A document of several signatures.
pub fn document(payload: &[u8], signatures: &[serde_json::Value]) -> Vec<u8> {
    serde_json::to_vec(&json!({
        "payload": URL_SAFE_NO_PAD.encode(payload),
        "signatures": signatures,
    }))
    .unwrap()
}

/// Writes (or replaces, by a rename) the document of a kind.
pub fn put(dir: &Path, segment: &str, doc: &[u8]) {
    let next = dir.join(".next");
    std::fs::write(&next, doc).unwrap();
    std::fs::rename(next, dir.join(format!("{segment}.jws"))).unwrap();
}

/// The local document of the kind with the segment `segment`.
pub fn local(segment: &str) -> &'static str {
    LOCAL
        .iter()
        .find(|(s, _)| *s == segment)
        .unwrap_or_else(|| panic!("no local document of {segment}"))
        .1
}

/// The publishers the block verifies documents with: the keys of `b`, as store@ gives them to it.
pub fn publishers(b: &Bootstrap) -> Vec<atoom_signed::Publisher> {
    store::host::publishers(b).unwrap()
}

/// Signs every local source at `seq` into `dir`.
pub fn write_local(dir: &Path, p: &Pipeline, seq: u64) {
    for (segment, text) in LOCAL {
        put(dir, segment, &p.sign(segment, text.as_bytes(), seq));
    }
}

/// A bootstrap file for the boundary `dev` that pins `publishers`; the sockets are placeholders,
/// the loader reads only the config source's, which the caller dials.
pub fn bootstrap(publishers: Vec<Publisher>) -> Bootstrap {
    let d = |name: &str| Destination {
        driver: "file".into(),
        socket: PathBuf::from(format!("/nonexistent/{name}.sock")),
    };
    Bootstrap {
        boundary: "dev".into(),
        start_timeout: Duration::from_secs(5),
        start_timeout_set: true,
        config_source: d("config-source"),
        secret_source: d("secret-source"),
        durable: d("durable"),
        temp: d("temp"),
        publishers,
    }
}
