//! What the reader reads of the boundary's config, through store@ (ADR 0005, "Configuration loading"):
//! `AuditLog`, which declares the project and its logs. The reader serves the logs of kind `audit`, the
//! ones the indexer follows; the usage log has no index (0028, REQ-AUDIT-098). It also reads the default tenant of
//! `Boundary`, the operator's own tenant, under which the indexer files an entry that names no tenant (audit 0025).

use std::time::Duration;

use connectrpc::ConnectError;
use sluis_kit::Client;
use sluis_proto::sluis::config::v2alpha1::{AuditLog, Boundary};
use sluis_store::{Error as StoreError, Kind, Store};

use crate::ports::down;

/// The singleton id of a singleton config kind (PLAN.md D-17).
const ID: &str = "default";
/// The kind of log the reader serves.
pub const AUDIT: &str = "audit";
/// How long one read may take.
const READ: Duration = Duration::from_secs(5);

struct AuditLogKind;
impl Kind for AuditLogKind {
    type Id = &'static str;
    type Value = AuditLog;
    const NAME: &'static str = "AuditLog";
}

/// A log the reader serves.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Log {
    /// The audit project.
    pub project: String,
    /// The log kind (`audit`).
    pub kind: String,
    /// The log's id.
    pub id: String,
    /// The scope's own tenant, the operator's: the boundary's default tenant, or empty when it declares none.
    /// The row of an entry that names no tenant is filed under it (audit 0025).
    pub operator: String,
}

impl Log {
    /// `<kind>/<log>/`: the prefix of the log in the project's bucket.
    #[must_use]
    pub fn prefix(&self) -> String {
        format!("{}/{}/", self.kind, self.id)
    }
}

struct BoundaryKind;
impl Kind for BoundaryKind {
    type Id = &'static str;
    type Value = Boundary;
    const NAME: &'static str = "Boundary";
}

/// The reader of `AuditLog` and of the boundary's default tenant.
pub struct Config {
    logs: Store<AuditLogKind>,
    boundary: Store<BoundaryKind>,
}

impl Config {
    /// A reader over store@'s socket.
    ///
    /// # Errors
    ///
    /// When the kind is not in the registry.
    pub fn new(store: &Client) -> Result<Self, StoreError> {
        Ok(Self {
            logs: Store::new(store.clone())?,
            boundary: Store::new(store.clone())?,
        })
    }

    /// The logs of kind `audit`.
    ///
    /// # Errors
    ///
    /// `unavailable` when store@ does not answer or the config is absent: the reader does not know what to
    /// read, so it reads nothing.
    pub async fn logs(&self) -> Result<Vec<Log>, ConnectError> {
        let doc = match tokio::time::timeout(READ, self.logs.get("", ID)).await {
            Ok(Ok(item)) => item.value,
            Ok(Err(StoreError::NotFound)) | Ok(Err(_)) | Err(_) => return Err(down("config")),
        };
        let project = doc.project;
        if project.is_empty() || project.contains('/') {
            return Err(down("config"));
        }
        // A boundary with no document, or no default tenant, has no operator's tenant: a row of an entry that
        // names no tenant then matches no tenant, and is refused as an integrity failure if one is ever found.
        let operator = match tokio::time::timeout(READ, self.boundary.get("", ID)).await {
            Ok(Ok(item)) => item.value.default_tenant,
            Ok(Err(StoreError::NotFound)) => String::new(),
            Ok(Err(_)) | Err(_) => return Err(down("config")),
        };
        let mut out = Vec::new();
        for l in doc.logs {
            if l.kind != AUDIT {
                continue;
            }
            if l.id.is_empty() || l.id.contains('/') {
                return Err(down("config"));
            }
            out.push(Log {
                project: project.clone(),
                kind: l.kind,
                id: l.id,
                operator: operator.clone(),
            });
        }
        Ok(out)
    }
}
