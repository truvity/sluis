# 0058 — The operator's tenant is its own and is never a customer's tenant

**Status:** Accepted
**Date:** 2026-11-30

Proposal: [issue #2000](https://github.com/truvity/sluis/issues/2000).

## Context

A record that concerns no tenant belongs to the scope's own tenant, the operator's ([audit 0025](https://github.com/truvity/audit/blob/master/docs/decisions/0025-a-record-with-no-tenant.md)). audit promises that a customer never sees such a record. In sluis, the operator's tenant is the boundary's default tenant, `default_tenant` of the `Boundary` config kind. The indexer files an entry that names no tenant under it, and the reader reads that entry only under a grant on that tenant or on every tenant ([Audit, "Records that name no tenant"](/concepts/audit/#records-that-name-no-tenant)).

The promise holds only if no customer's tenant has the same id. The local installation broke it: its `default_tenant` was `acme`, which the tests also use as a customer's tenant. A grant on acme would then read the operator's records.

sluis cannot check this today (READ 2026-11-30). Config never names a tenant except `default_tenant` ([0004](/decisions/0004-the-data-model/), [0008](/decisions/0008-boundaries-and-tenants/)), `Tenant` items are planned and not built, and policy does not model a tenant as a Cedar entity. So no list of customer tenants exists to compare the default tenant with.

The maintainer decided on 2026-11-30 that the operator's tenant is its own (Q27 A), and that until `Tenant` items exist the rule is a deployment rule, written down and not enforced (Q28 A).

## Decision

- **The operator's tenant is `Boundary.default_tenant`, and it is never a customer's tenant.** A customer's tenant is any tenant of the boundary other than the operator's. No customer's tenant may have the id of the default tenant. A record that names no tenant is therefore read only by the operator ([REQ-ISO-123](/requirements/iso/#REQ-ISO-123)).
- **Until `Tenant` items exist, this is a deployment rule.** The operator who writes a boundary's `Boundary` document chooses a default tenant that no customer uses. sluis does not check it, because it has nothing to check against.
- **When `Tenant` items land, their loader enforces it:** it refuses a customer's `Tenant` item whose id equals the boundary's `default_tenant`, and names the boundary and the tenant.
- **The test installations follow the rule.** The local installation's default tenant is `operator`. `acme` and `globex` stay as customers' tenants in the test data.

## Consequences

- A grant on a customer's tenant never reads a record that names no tenant, as audit 0025 promises.
- Until `Tenant` items exist, a deployment can still break the rule, and nothing refuses it. Each installation's default tenant is the operator's own, so it is checked in review.
- The sessions, passkeys and clients of the local installation now live in the tenant `operator`, because in the skeleton every one of them belongs to the default tenant. Only staff and operators sign in to sluis, so that tenant is theirs. A local run started before this change keeps its state under `acme`; `just local-down`, then `just local-up`, starts clean.
- The harness that reads the local audit log asks for the operator's tenant by default.

## Roads not taken

- **A reserved form for the operator's tenant, such as v1's `@platform`.** It would be checkable today, but every actor that takes a tenant id, and audit's `tenant_uid`, would need a new id rule.
- **A list of customer tenants in `Boundary`.** It puts tenants into config, which [0004](/decisions/0004-the-data-model/) rules out, and `Tenant` items will hold them.
- **No tenant for the operator's records, read only under every tenant.** It reverses part of the indexer and reader that already file such records under the default tenant, and audit 0025 names the scope's own tenant.
- **Check the default tenant against the grant vocabulary's scopes.** A scope is not a tenant, and nothing in the vocabulary marks a scope as a customer.

## Follow-ups

- Open: the `Tenant` items' loader refuses a customer's `Tenant` whose id equals `default_tenant` ([#1216](https://github.com/truvity/sluis/issues/1216)).
