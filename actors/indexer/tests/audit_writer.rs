//! The indexer over a log that audit's writer made (truvity/audit, `writer/internal/writerd`), copied into
//! `third_party/audit/go-writer/` and pinned in `third_party/audit/PIN` (`just check-audit-fixture`). It holds the
//! form of an entry whose record names no tenant (audit record 0025): no `metadata.tenant_uid`, sealed under the
//! scope's own evidence key at the address `[scope, "-", kind, id]`. The indexer files such an entry under the
//! scope's own tenant, the operator's, which is the default tenant of sluis's `Boundary`.
//!
//! key@ cannot open under the scope's own evidence key yet: that comes with the seal-block step. The stand-in for
//! key@ answers from the fixture's `opened.json`, what audit's writer's stand-in opened each entry to, at the address
//! the entry was sealed at, so a wrong address is a refusal.

#![allow(clippy::unwrap_used, clippy::expect_used)] // a failed unwrap in a test is the failure

mod common;

use common::{BOUNDARY, Env, by_tenant, value};
use indexer::run::Runner;

/// verifies: REQ-AUDIT-005
#[tokio::test]
async fn the_log_of_audits_writer_is_indexed_and_a_record_of_no_tenant_is_the_operators() {
    let env = Env::audit_writer(Some("operator")).await;
    let mut runner = Runner::new(&env.settings).unwrap();
    let r = runner.round().await;
    assert_eq!((r.halted, r.transient, r.steps), (0, 0, 1), "{r:?}");
    // 40 messages, four batches of ten and a seal entry each: 44 entries, 40 of them records.
    assert_eq!(env.cursor_size(), 44);
    let rows = env.search(&["*"], "").await;
    assert_eq!(rows.len(), 40);
    // Tenants rotate acme, globex and none; a record of no tenant is filed under the operator's tenant.
    let per = by_tenant(&rows);
    assert_eq!(
        (per["acme"], per["globex"], per["operator"], per.len()),
        (14, 13, 13, 3)
    );
    for r in rows.iter().filter(|r| r.tenant == "operator") {
        let v = value(r);
        assert!(
            v["metadata"].get("tenant_uid").is_none(),
            "a record filed under the operator's tenant names a tenant"
        );
    }
    for r in rows.iter().filter(|r| r.tenant != "operator") {
        assert_eq!(value(r)["metadata"]["tenant_uid"], r.tenant.as_str());
    }
    // A search under one tenant finds its own records only, and the operator's under the operator's.
    assert_eq!(env.search(&["acme"], "").await.len(), 14);
    assert_eq!(env.search(&["operator"], "").await.len(), 13);
    assert_eq!(env.search(&["operator"], "store").await.len(), 6);
    // Each entry was opened at the address it was sealed at: a tenant's own, or the scope's own (`-`, which key@
    // writes for an address with no tenant) for an entry that names none.
    let addresses = env.control.addresses.lock().unwrap().clone();
    assert_eq!(addresses.len(), 40);
    assert_eq!(addresses.iter().filter(|a| a.tenant.is_empty()).count(), 13);
    assert!(
        addresses
            .iter()
            .all(|a| a.kind == indexer::entry::SEAL_KIND)
    );
    // Indexed again, nothing changes.
    let again = runner.round().await;
    assert_eq!((again.steps, again.halted, again.transient), (0, 0, 0));
    assert_eq!(env.search(&["*"], "").await.len(), 40);
    assert_eq!(BOUNDARY, "dev");
}

/// An entry that names no tenant has nowhere to be filed when the boundary declares no operator's tenant: the log
/// halts at it, and nothing of the step is indexed.
#[tokio::test]
async fn with_no_operators_tenant_a_record_of_no_tenant_halts_the_log() {
    let env = Env::audit_writer(None).await;
    let mut runner = Runner::new(&env.settings).unwrap();
    let r = runner.round().await;
    assert_eq!((r.halted, r.steps), (1, 0), "{r:?}");
    assert_eq!(env.cursor_size(), 0);
    assert!(env.search(&["*"], "").await.is_empty());
}

/// The stand-in for key@ opens an entry only at the address it was sealed at. An entry that names no tenant is
/// opened at the scope's own address and never at the operator's tenant's: had the indexer asked at the operator's
/// tenant, nothing would open and the log would halt.
#[tokio::test]
async fn a_record_of_no_tenant_is_opened_at_the_scopes_own_address() {
    let env = Env::audit_writer(Some("operator")).await;
    let table = env.control.table.lock().unwrap().clone().unwrap();
    let none = table.iter().find(|t| t.tenant.is_empty()).unwrap();
    assert_eq!(none.address[1], "-");
    let own = sluis_proto::sluis::r#type::v2alpha1::Address {
        kind: none.kind.clone(),
        id: none.id.clone(),
        ..Default::default()
    };
    assert!(none.at(&own));
    let as_operator = sluis_proto::sluis::r#type::v2alpha1::Address {
        tenant: "operator".into(),
        ..own
    };
    assert!(!none.at(&as_operator));
}
