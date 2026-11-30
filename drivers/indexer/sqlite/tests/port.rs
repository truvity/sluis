//! The index port over real Unix sockets behind sluis's guard: the contract (atoom's, `index/proto`) is the only way in, the caller is
//! known from the socket's peer uid, the indexer's socket answers the indexer only and the reader's
//! socket answers the reader only, and the reader's socket has no way to write.

#![allow(refining_impl_trait)]
#![allow(clippy::unwrap_used, clippy::expect_used)] // a failed unwrap in a test is the failure

use std::os::unix::fs::PermissionsExt;
use std::path::Path;

use atoom_index::atoom::index::v1alpha2::__buffa::oneof::value::Kind;
use atoom_index::atoom::index::v1alpha2::{
    ApplyRequest, Cursor, GetCursorRequest, IndexReadServiceClient, IndexServiceClient, LogRef,
    Partition, Row, SearchRequest, Value,
};
use atoom_index_sqlite::service::{Read, Write};
use atoom_index_sqlite::{Index, Schema};
use connectrpc::Router;
use connectrpc::error::ErrorCode;
use sluis_kit::{Allow, Identities, ServerConfig, dial, refusal_reason};

/// Serves one side on a socket, as the process `me_is` says it is.
fn serve(
    socket: &Path,
    router: Router,
    allow: Allow,
    me_is: &'static str,
) -> tokio::sync::oneshot::Sender<()> {
    let me = rustix::process::geteuid().as_raw();
    let ids = Identities::with(0, move |uid| (uid == me).then_some((me_is, 0)));
    let cfg = ServerConfig {
        actor: "driver-indexer-sqlite",
        boundary: "dev".into(),
        socket: socket.to_path_buf(),
        mode: 0o600,
        socket_gid: None,
        allow,
        default_deadline: std::time::Duration::from_secs(10),
    };
    let (tx, rx) = tokio::sync::oneshot::channel::<()>();
    tokio::spawn(sluis_kit::serve_with(
        cfg,
        router,
        async move {
            let _ = rx.await;
        },
        ids,
    ));
    tx
}

async fn up(socket: &Path) {
    for _ in 0..200 {
        if socket.exists() {
            return;
        }
        tokio::time::sleep(std::time::Duration::from_millis(10)).await;
    }
    panic!("no socket");
}

fn dir() -> tempfile::TempDir {
    let d = tempfile::tempdir().unwrap();
    std::fs::set_permissions(d.path(), std::fs::Permissions::from_mode(0o750)).unwrap();
    d
}

/// The declaration the host starts the index with (src/main.rs), the indexer's.
fn schema() -> Schema {
    Schema::parse_json(include_str!("../../../../actors/indexer/declaration.json")).unwrap()
}

fn text(t: &str) -> Value {
    Value {
        kind: Some(Kind::Text(t.into())),
        ..Value::default()
    }
}

fn int(n: i64) -> Value {
    Value {
        kind: Some(Kind::Int(n)),
        ..Value::default()
    }
}

fn row(n: u8) -> Row {
    let mut r = Row {
        tenant: "acme".into(),
        hash: vec![n; 48],
        seq: i64::from(n),
        time_ms: i64::from(n) * 10,
        entry_id: format!("rec-{n}"),
        entry: b"{}".to_vec(),
        ..Row::default()
    };
    for (k, v) in [
        ("recorded_ms", int(i64::from(n) * 10 + 1)),
        ("boundary", text("dev")),
        ("action", text("token.exchange")),
        ("class_uid", int(6003)),
        ("activity_id", int(1)),
        ("status_id", int(1)),
        ("status_code", text("ok")),
        ("actor_uid", text("exchange@dev")),
        ("actor_type_id", int(3)),
        ("product", text("sluis")),
    ] {
        r.columns.insert(k.into(), v);
    }
    r
}

fn log() -> LogRef {
    LogRef {
        scope: "sluis".into(),
        kind: "audit".into(),
        log: "main".into(),
        ..LogRef::default()
    }
}

fn search() -> SearchRequest {
    SearchRequest {
        partitions: vec![Partition {
            scope: "sluis".into(),
            kind: "audit".into(),
            ..Partition::default()
        }],
        tenants: vec!["acme".into()],
        ..SearchRequest::default()
    }
}

#[tokio::test]
async fn the_indexer_writes_and_the_reader_reads_each_on_its_own_socket() {
    let (d, s) = (dir(), tempfile::tempdir().unwrap());
    let index = Index::open(d.path(), &schema()).unwrap();
    let (wsock, rsock) = (s.path().join("index.sock"), s.path().join("index-ro.sock"));
    let stop_w = serve(
        &wsock,
        Write(index.clone()).router(),
        Allow::OwnerOnly("indexer"),
        "indexer",
    );
    let stop_r = serve(
        &rsock,
        Read(index).router(),
        Allow::Exact("reader"),
        "reader",
    );
    up(&wsock).await;
    up(&rsock).await;

    let w = dial(&wsock);
    let writer = IndexServiceClient::new(w.transport(), w.config());
    let applied = writer
        .apply(ApplyRequest {
            log: ::buffa::MessageField::some(log()),
            next: ::buffa::MessageField::some(Cursor {
                size: 2,
                root: vec![7; 32],
                ..Cursor::default()
            }),
            rows: vec![row(1), row(2)],
            ..ApplyRequest::default()
        })
        .await
        .unwrap()
        .into_owned();
    assert_eq!((applied.inserted, applied.duplicates), (2, 0));
    let stale = writer
        .apply(ApplyRequest {
            log: ::buffa::MessageField::some(log()),
            expect_size: 0,
            next: ::buffa::MessageField::some(Cursor {
                size: 3,
                root: vec![7; 32],
                ..Cursor::default()
            }),
            ..ApplyRequest::default()
        })
        .await
        .unwrap_err();
    assert_eq!(
        (stale.code, refusal_reason(&stale).as_deref()),
        (ErrorCode::Aborted, Some("version"))
    );
    let cur = writer
        .get_cursor(GetCursorRequest {
            log: ::buffa::MessageField::some(log()),
            ..GetCursorRequest::default()
        })
        .await
        .unwrap()
        .into_owned();
    assert_eq!(cur.cursor.as_option().map(|c| c.size), Some(2));

    let r = dial(&rsock);
    let reader = IndexReadServiceClient::new(r.transport(), r.config());
    let got = reader.search(search()).await.unwrap().into_owned();
    assert_eq!(
        got.rows
            .iter()
            .map(|r| r.entry_id.as_str())
            .collect::<Vec<_>>(),
        ["rec-2", "rec-1"]
    );
    let none = reader
        .search(SearchRequest {
            tenants: vec![],
            ..search()
        })
        .await
        .unwrap_err();
    assert_eq!(
        (none.code, refusal_reason(&none).as_deref()),
        (ErrorCode::InvalidArgument, Some("argument"))
    );

    // The reader's socket serves no write method: the write service is not on it.
    let on_ro = IndexServiceClient::new(r.transport(), r.config());
    let e = on_ro
        .apply(ApplyRequest {
            log: ::buffa::MessageField::some(log()),
            rows: vec![row(9)],
            ..ApplyRequest::default()
        })
        .await
        .unwrap_err();
    assert_eq!(e.code, ErrorCode::Unimplemented);
    assert_eq!(
        reader
            .search(search())
            .await
            .unwrap()
            .into_owned()
            .rows
            .len(),
        2
    );
    let _ = (stop_w.send(()), stop_r.send(()));
}

#[tokio::test]
async fn a_caller_that_is_not_the_one_named_is_refused_before_anything_is_read() {
    let (d, s) = (dir(), tempfile::tempdir().unwrap());
    let index = Index::open(d.path(), &schema()).unwrap();
    let (wsock, rsock) = (s.path().join("index.sock"), s.path().join("index-ro.sock"));
    // The writer's socket sees the reader as its caller, and the reader's socket sees the indexer.
    let stop_w = serve(
        &wsock,
        Write(index.clone()).router(),
        Allow::OwnerOnly("indexer"),
        "reader",
    );
    let stop_r = serve(
        &rsock,
        Read(index.clone()).router(),
        Allow::Exact("reader"),
        "indexer",
    );
    up(&wsock).await;
    up(&rsock).await;
    let w = dial(&wsock);
    let e = IndexServiceClient::new(w.transport(), w.config())
        .apply(ApplyRequest {
            log: ::buffa::MessageField::some(log()),
            rows: vec![row(1)],
            ..ApplyRequest::default()
        })
        .await
        .unwrap_err();
    assert_eq!(
        (e.code, refusal_reason(&e).as_deref()),
        (ErrorCode::PermissionDenied, Some("call_graph"))
    );
    let r = dial(&rsock);
    let e = IndexReadServiceClient::new(r.transport(), r.config())
        .search(search())
        .await
        .unwrap_err();
    assert_eq!(e.code, ErrorCode::PermissionDenied);
    // Nothing was written.
    assert!(index.search(&search()).unwrap().rows.is_empty());
    let _ = (stop_w.send(()), stop_r.send(()));
}

/// The smoke test of this host. atoom proves the sqlite index driver against the index contract in its own CI; this proves that the host starts
/// it behind sluis's two guarded sockets and that one batch goes in on the indexer's socket and one search comes out on the reader's
/// (`just atoom-smoke`).
#[tokio::test]
async fn the_atoom_driver_smoke_one_apply_and_one_search_through_the_guarded_sockets() {
    let (d, s) = (dir(), tempfile::tempdir().unwrap());
    let index = Index::open(d.path(), &schema()).unwrap();
    let (wsock, rsock) = (s.path().join("index.sock"), s.path().join("index-ro.sock"));
    // One process plays both callers, so each socket is served as the one that it answers (`OwnerOnly` and `Exact` are checked per socket).
    let stop_w = serve(
        &wsock,
        Write(index.clone()).router(),
        Allow::OwnerOnly("indexer"),
        "indexer",
    );
    let stop_r = serve(
        &rsock,
        Read(index).router(),
        Allow::Exact("reader"),
        "reader",
    );
    up(&wsock).await;
    up(&rsock).await;
    let w = dial(&wsock);
    IndexServiceClient::new(w.transport(), w.config())
        .apply(ApplyRequest {
            log: ::buffa::MessageField::some(log()),
            next: ::buffa::MessageField::some(Cursor {
                size: 1,
                root: vec![7; 32],
                ..Cursor::default()
            }),
            rows: vec![row(1)],
            ..ApplyRequest::default()
        })
        .await
        .unwrap();
    let r = dial(&rsock);
    let got = IndexReadServiceClient::new(r.transport(), r.config())
        .search(search())
        .await
        .unwrap()
        .into_owned();
    assert_eq!(got.rows.len(), 1);
    let _ = (stop_w.send(()), stop_r.send(()));
}
