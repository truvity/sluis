# 0063 — On DynamoDB a store@ role reaches only its own boundary's partitions, so an L2 prefix is held by the engine, and tenants stay separated by the store's rules and their keys

**Status:** Proposed
**Date:** 2026-12-03

Proposal: [issue #2039](https://github.com/truvity/sluis/issues/2039).

## Context

atoom proposes a new layout for its `dynamodb` store driver in its record 0039 (proposed, not yet in atoom's [decisions](https://github.com/truvity/atoom/tree/master/docs/decisions)). Today the driver keeps every item of a table under one partition key, the byte `0x01`, with the item's key as the sort key, and every index entry under a partition of its own (name, value) ([layout](https://github.com/truvity/atoom/blob/master/store/dynamodb/docs/layout.md), READ 2026-12-03, atoom v0.14.0). Two things follow: IAM cannot tell one boundary's items from another's, so a role that may use the table may use all of it; and the whole table shares the throughput of one partition key value. The driver also keeps no change log (`tail_log: false`), so no kind can be watched on DynamoDB.

The proposed layout, as atoom's record states it:

- the partition key is `<scope>/<tenant>`, or `<scope>/-` for an item with no tenant; the sort key is `<kind>/<id>`;
- an index entry lives under `<scope>/<tenant>#ix/<index>`;
- one change log per scope;
- a table gets the new layout only when it is created with a layout marker; an existing table keeps its layout;
- the role of a store holder gets `dynamodb:LeadingKeys` of `<scope>` and `<scope>/*` (StringLike), and `Scan` and queries of a global secondary index are denied;
- there are no per-tenant credentials or session tags: tenants stay separated by the state block's rules, sealed grants and the tenant's own data keys, each wrap bound to its seal scope ([0064](/decisions/0064-on-aws-a-data-key-is-wrapped-by-ecdh-to-a-kms-key-agreement-key/)).

sluis's scope is the boundary: the address of an item is `<boundary>/<tenant | ->/<kind>/<id>` ([0004](/decisions/0004-the-data-model/)), byte for byte the key at the driver. A boundary name and a tenant name are each one address part (lower-case letters, digits, `-`, `_` and `.`), so neither holds `/`, `#`, `*` or `?`, and `<boundary>/*` matches no other boundary's partition. The block lists and indexes within one tenant already: `List` builds its prefix from the boundary, the tenant and the kind, so no sluis caller lists across tenants through the store today, by index or otherwise (READ, atoom `blocks/state/src/service.rs`, v0.14.0).

The ladder of [0008](/decisions/0008-boundaries-and-tenants/#the-ladder) says that an L2 boundary has "its own store@ and its own units, with their own uid or role, on the parent's engine under its own address prefix". On DynamoDB the prefix is held today only by the scope that store@ starts its block with: the role itself reaches every boundary's items in the table. [0005](/decisions/0005-the-store/#engines) says the table is "reachable by store@'s role only", which reads as one role. [0011](/decisions/0011-runtimes-and-installations/) gives every `actor@boundary` its own function and role, so on one table there is one store@ role per boundary at L2, and the parent's role serves its own boundary and its L1 children. No sluis Lambda installation is built ([0011](/decisions/0011-runtimes-and-installations/)), so no sluis table exists in the old layout.

## Decision

This record is conditional on atoom's record 0039 being accepted with the layout above. If atoom decides otherwise, this record is withdrawn.

### What the engine holds on DynamoDB

- **Each store@ role on a table is limited to the partitions of the boundaries it serves.** The role of `store@<boundary>` gets `dynamodb:LeadingKeys` `<boundary>` and `<boundary>/*`, plus the same pair for each L1 boundary it serves, and no other key; `Scan` and secondary-index queries are denied. The policy is generated from the boundary declarations, as every holder's IAM policy is ([0002](/decisions/0002-families-of-actors/)).
- **An L2 boundary's prefix on its parent's table is held by IAM.** A compromised store@ of one L2 boundary can neither read nor change the items of its parent or of a sibling at the engine. Before, it could do both, and only its block's scope and the sealing under each boundary's own wrapping key (from L1) stood in the way; the sealing kept sealed values unreadable, but plain and hashed kinds were readable and every item was writable and deletable.
- **An L1 boundary gains nothing at the engine.** It uses its parent's store@ and so its parent's role ([0008](/decisions/0008-boundaries-and-tenants/#the-ladder)); its separation stays its own wrapping key.
- **The restore identity of `sluis restore` is limited the same way** to the target boundary's partitions ([0010](/decisions/0010-backup-and-recovery/#restore)), so a restore into one boundary of a shared table cannot overwrite another.

### What does not change

- **Tenants are not separated by IAM.** A tenant is L0: the store's rule with a grant sealed for the tenant, key@'s grant check and the tenant's own data keys ([0008](/decisions/0008-boundaries-and-tenants/#tenants)). The tenant's partition is a unit of throughput and of listing, not of access. No per-tenant role, session tag or credential is added: store@ serves every tenant of its boundary, and a credential per tenant would put tenant identity into a platform credential that the store, not IAM, already checks.
- **rqlite and PostgreSQL keep the prefix in store@ alone.** rqlite has no access control per key, and the `postgres` driver's design is its own ([#1238](https://github.com/truvity/sluis/issues/1238)). The ladder's L2 row is engine-enforced on DynamoDB only.
- **L3 keeps its reasons.** An engine of its own still buys a failure domain, a backup, a restore target and throughput of its own ([0008](/decisions/0008-boundaries-and-tenants/#example-installations)). On DynamoDB, L2 now also buys access separation at the engine, which narrows the gap without closing it.

### What sluis takes from the layout

- **A sluis table is created with the layout marker from its first item.** sluis never runs a table in the old layout, so it needs no migration. A move between layouts is a backup and a restore, as any move between engines is ([0010](/decisions/0010-backup-and-recovery/#restore)).
- **Watch works on DynamoDB once the driver keeps the change log.** The readers that [0005](/decisions/0005-the-store/#rules) lists (policy, key@, `entry`'s key set, exporter@) get their resume points on the Lambda installation from the boundary's log. Every logged write of a boundary raises the one head of that log; the watchable kinds are low-rate (keys, revocations, policy, tunables and the exportable kinds), and the capacity spike counts it ([0037](/decisions/0037-capacity-is-measured-before-it-is-promised/#the-spike)).
- **A pass over every tenant starts from a list of tenants, never from a scan.** No sluis caller lists across tenants today, and the engine now refuses the scan that would. A pass such as a rewrap for a new recipient, the backup or a check that an erased tenant left nothing reads its tenants from the `Tenant` items, one listing per tenant.

## Consequences

- The L2 row of the ladder means what it says on DynamoDB: a second store@ on a shared table is a second access boundary, not only a second process.
- The throughput ceiling moves from the table to each partition: one per (boundary, tenant) and one for the boundary's items with no tenant, `<boundary>/-`. That partition holds the boundary's own kinds, the leases, the `RateWindow` buckets of a source address ([0036](/decisions/0036-volumetric-abuse/)) and the boundary's log head, so it is the one to measure first. A single hot item, such as a limit counter ([0046](/decisions/0046-limits-on-the-request-path-and-usage-in-audit/)), keeps its own limit whatever the layout.
- Erasing or promoting a tenant ([0008](/decisions/0008-boundaries-and-tenants/#tenant-lifecycle)) touches one partition of the table plus the boundary's index entries for it, so "reads back clean" is one query per kind.
- A role's policy grows by one pair of keys per L1 boundary it serves. With the design's 5 to 10 customer boundaries ([0008](/decisions/0008-boundaries-and-tenants/#scale)) this is far within IAM's size limits (UNVERIFIED for a role that serves many L1 boundaries).
- DynamoDB Streams do not honour `LeadingKeys`. A function that reads a table's stream reads every boundary's changes on that table ([0009](/decisions/0009-export/#on-lambda), [0011](/decisions/0011-runtimes-and-installations/)). On a table shared by L2 boundaries the stream is the one path around the new limit; see Follow-ups.
- The record depends on a decision in another repository. Until atoom accepts its record 0039, the ladder's L2 row stays as [0008](/decisions/0008-boundaries-and-tenants/#the-ladder) states it.

## Roads not taken

- **A role or session tag per tenant, with `LeadingKeys` of `<boundary>/<tenant>`.** store@ would assume a role per call or per tenant, an STS call on the hot path and a credential cache per tenant, to repeat a check that the store's rule, the sealed grant and key@ already make; atoom's record declines it for the same reason.
- **A table per boundary at L2.** That is L3 under another name: the role is separated, and so are throughput, backup and failure domain, at the price of an engine per boundary.
- **Keep the single partition and separate L2 boundaries by store@'s scope only.** The ladder's L2 row would stay a claim that no engine checks, and the table would keep one partition key's throughput.
- **A partition per boundary only, `<boundary>`, with the tenant in the sort key.** IAM would hold the boundary the same way, but every tenant of a boundary would share one partition's throughput, and a tenant's items would not be one unit to list and erase.

## Follow-ups

- Open: the stream on a table shared by L2 boundaries. The options are a stream of keys only with a filter per boundary (the keys of other boundaries stay visible to each exporter@), a waker outside every boundary that invokes each boundary's exporter@ (a new component with the stream's read), or L3 for any boundary whose exporter@ must not see a sibling's keys. [#1797](https://github.com/truvity/sluis/issues/1797).
- The IAM policy of each store@ role and of the restore identity, generated from the boundary declarations, with the `dynamodb` driver of the Lambda installation: [#1792](https://github.com/truvity/sluis/issues/1792).
- The capacity spike measures the `<boundary>/-` partition and the log head: [#1713](https://github.com/truvity/sluis/issues/1713).
- On acceptance, after atoom accepts its record 0039: the status of [0005](/decisions/0005-the-store/) and of [0008](/decisions/0008-boundaries-and-tenants/) becomes "Accepted; partly superseded by 0063". The parts are 0005's DynamoDB row under "Engines" ("A table per installation, reachable by store@'s role only") and the consequence that a compromised store@ "can also change or delete items in its store", and 0008's L2 row of "The ladder" for the DynamoDB engine.
