//! The bridge (ADR 0066, Q1 B): `sluis.store.v2alpha1.StoreService` mapped onto the state block, so that the Rust and Go actors
//! and both kits keep calling store@ as they did while they move to atoom's clients (S4, S5). S6 deletes it, and no release is
//! tagged while it exists.
//!
//! Each call is the block's own call, with the caller's context: the block names the caller, asks sluis's hooks and reports a
//! refusal to the events hook, so the bridge adds no rule and no fact of its own. It maps the messages field by field (the two
//! contracts differ only in the order of an address's fields, the name of the grant's field and the counter of an item) and the
//! values the block serves in their raw form back into the messages sluis's readers decode: a secret of `UpstreamSecret` or
//! `InstallationClientSecret` (atoom 0032 serves its bytes), and a `Policy` or a `GrantVocabulary` (an opaque document's
//! payload).

use std::sync::Arc;

use atoom_blocks_state::StateBlock;
use atoom_blocks_state::atoom::common::v1alpha1::IndexEntry as StateIndexEntry;
use atoom_blocks_state::atoom::state::v1alpha1 as st;
use atoom_blocks_state::atoom::state::v1alpha1::StateService as _;
use buffa::Message as _;
use bytes::Bytes;
use connectrpc::error::ErrorCode;
use connectrpc::{
    ConnectError, HasMessageView, RequestContext, Response, ServiceRequest, ServiceResult,
    ServiceStream,
};
use futures::StreamExt as _;
use sluis_proto::atoom::common::v1alpha1::IndexEntry;
use sluis_proto::sluis::config::v2alpha1 as pb;
use sluis_proto::sluis::store::v2alpha1 as sv;
use sluis_proto::sluis::r#type::v2alpha1::Address;

/// `sluis.store.v2alpha1.StoreService` over the block.
pub struct Bridge {
    block: Arc<StateBlock>,
}

impl Bridge {
    #[must_use]
    pub fn new(block: Arc<StateBlock>) -> Self {
        Self { block }
    }
}

/// The request as the block's handler takes it: its wire bytes and their view.
fn wire<M: HasMessageView>(m: &M) -> Bytes {
    Bytes::from(m.encode_to_vec())
}

fn view_of<'a, M: HasMessageView>(body: &'a Bytes) -> Result<M::View<'a>, ConnectError> {
    M::decode_view(body).map_err(|_| ConnectError::new(ErrorCode::Internal, "bridge"))
}

fn to_state_address(a: &Address) -> st::Address {
    st::Address {
        tenant: a.tenant.clone(),
        kind: a.kind.clone(),
        id: a.id.clone(),
        ..st::Address::default()
    }
}

fn to_sluis_address(a: &st::Address) -> Address {
    Address {
        kind: a.kind.clone(),
        tenant: a.tenant.clone(),
        id: a.id.clone(),
        ..Address::default()
    }
}

/// The value as sluis's readers decode it: the message of a secret kind or of an opaque config kind, built from the raw bytes
/// the block serves; any other value as it is.
fn sluis_value(a: &st::Address, value: Vec<u8>) -> Vec<u8> {
    match a.kind.as_str() {
        "installation-client-secret" => pb::InstallationClientSecret {
            client: a.id.clone(),
            secret: value,
            ..pb::InstallationClientSecret::default()
        }
        .encode_to_vec(),
        "upstream-secret" => pb::UpstreamSecret {
            upstream: a.id.clone(),
            secret: value,
            ..pb::UpstreamSecret::default()
        }
        .encode_to_vec(),
        "policy" => pb::Policy {
            id: a.id.clone(),
            cedar: String::from_utf8_lossy(&value).into_owned(),
            ..pb::Policy::default()
        }
        .encode_to_vec(),
        "grant-vocabulary" => pb::GrantVocabulary {
            document: value,
            ..pb::GrantVocabulary::default()
        }
        .encode_to_vec(),
        _ => value,
    }
}

fn to_sluis_item(i: st::Item) -> sv::Item {
    let address = i.address.as_option().cloned().unwrap_or_default();
    sv::Item {
        address: to_sluis_address(&address).into(),
        version: i.version,
        value: if i.value.is_empty() {
            i.value
        } else {
            sluis_value(&address, i.value)
        },
        expires_at: i.expires_at,
        indexes: i
            .indexes
            .into_iter()
            .map(|e| IndexEntry {
                name: e.name,
                value: e.value,
                ..IndexEntry::default()
            })
            .collect(),
        ..sv::Item::default()
    }
}

#[allow(refining_impl_trait)] // the generated trait returns `impl Encodable`; the concrete type is fine
impl sv::StoreService for Bridge {
    async fn get(
        &self,
        ctx: RequestContext,
        request: ServiceRequest<'_, sv::GetRequest>,
    ) -> ServiceResult<sv::GetResponse> {
        let r = request.to_owned_message();
        let req = st::GetRequest {
            address: r
                .address
                .as_option()
                .map(to_state_address)
                .unwrap_or_default()
                .into(),
            consistency: r.consistency.to_i32().into(),
            if_none_match: r.if_none_match,
            ..st::GetRequest::default()
        };
        let body = wire(&req);
        let view = view_of::<st::GetRequest>(&body)?;
        let got = self
            .block
            .get(ctx, ServiceRequest::from_parts(&view, &body))
            .await?
            .body;
        Response::ok(sv::GetResponse {
            unchanged: got.unchanged,
            item: got.item.into_option().map(to_sluis_item).into(),
            provenance: got
                .provenance
                .into_iter()
                .map(|p| sv::Provenance {
                    field_path: p.field_path,
                    layer: p.layer.to_i32().into(),
                    version: p.version,
                    ..sv::Provenance::default()
                })
                .collect(),
            ..sv::GetResponse::default()
        })
    }

    async fn list(
        &self,
        ctx: RequestContext,
        request: ServiceRequest<'_, sv::ListRequest>,
    ) -> ServiceResult<sv::ListResponse> {
        let r = request.to_owned_message();
        let req = st::ListRequest {
            kind: r.kind,
            tenant: r.tenant,
            index: r.index,
            index_value: r.index_value,
            page_size: r.page_size,
            page_token: r.page_token,
            consistency: r.consistency.to_i32().into(),
            ..st::ListRequest::default()
        };
        let body = wire(&req);
        let view = view_of::<st::ListRequest>(&body)?;
        let got = self
            .block
            .list(ctx, ServiceRequest::from_parts(&view, &body))
            .await?
            .body;
        Response::ok(sv::ListResponse {
            items: got.items.into_iter().map(to_sluis_item).collect(),
            next_page_token: got.next_page_token,
            resume_point: got.resume_point,
            log_epoch: got.log_epoch,
            ..sv::ListResponse::default()
        })
    }

    async fn write(
        &self,
        ctx: RequestContext,
        request: ServiceRequest<'_, sv::WriteRequest>,
    ) -> ServiceResult<sv::WriteResponse> {
        let r = request.to_owned_message();
        let req = st::WriteRequest {
            operations: r
                .operations
                .into_iter()
                .map(|o| st::Operation {
                    verb: o.verb.to_i32().into(),
                    address: o
                        .address
                        .as_option()
                        .map(to_state_address)
                        .unwrap_or_default()
                        .into(),
                    value: o.value,
                    if_version: o.if_version,
                    ttl: o.ttl,
                    indexes: o
                        .indexes
                        .into_iter()
                        .map(|e| StateIndexEntry {
                            name: e.name,
                            value: e.value,
                            ..StateIndexEntry::default()
                        })
                        .collect(),
                    ..st::Operation::default()
                })
                .collect(),
            // sluis's sealed grant, which the rules hook opens (atoom 0028 Q9 A).
            authorization: r.grant,
            ..st::WriteRequest::default()
        };
        let body = wire(&req);
        let view = view_of::<st::WriteRequest>(&body)?;
        let got = self
            .block
            .write(ctx, ServiceRequest::from_parts(&view, &body))
            .await?
            .body;
        Response::ok(sv::WriteResponse {
            items: got.items.into_iter().map(to_sluis_item).collect(),
            ..sv::WriteResponse::default()
        })
    }

    async fn watch(
        &self,
        ctx: RequestContext,
        request: ServiceRequest<'_, sv::WatchRequest>,
    ) -> ServiceResult<ServiceStream<sv::WatchResponse>> {
        let r = request.to_owned_message();
        let req = st::WatchRequest {
            kind: r.kind,
            tenant: r.tenant,
            resume_point: r.resume_point,
            log_epoch: r.log_epoch,
            ..st::WatchRequest::default()
        };
        let body = wire(&req);
        let view = view_of::<st::WatchRequest>(&body)?;
        let stream = self
            .block
            .watch(ctx, ServiceRequest::from_parts(&view, &body))
            .await?
            .body;
        Response::stream_ok(stream.map(|m| {
            m.map(|w| sv::WatchResponse {
                resume_point: w.resume_point,
                r#type: w.r#type.to_i32().into(),
                item: w.item.into_option().map(to_sluis_item).into(),
                log_epoch: w.log_epoch,
                caught_up: w.caught_up,
                ..sv::WatchResponse::default()
            })
        }))
    }

    async fn get_signed_config(
        &self,
        ctx: RequestContext,
        request: ServiceRequest<'_, sv::GetSignedConfigRequest>,
    ) -> ServiceResult<sv::GetSignedConfigResponse> {
        let req = st::GetSignedConfigRequest {
            kind: request.to_owned_message().kind,
            ..st::GetSignedConfigRequest::default()
        };
        let body = wire(&req);
        let view = view_of::<st::GetSignedConfigRequest>(&body)?;
        let got = self
            .block
            .get_signed_config(ctx, ServiceRequest::from_parts(&view, &body))
            .await?
            .body;
        Response::ok(sv::GetSignedConfigResponse {
            document: got.document,
            ..sv::GetSignedConfigResponse::default()
        })
    }
}
