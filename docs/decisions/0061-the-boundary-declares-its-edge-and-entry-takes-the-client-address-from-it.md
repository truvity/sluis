# 0061 — The `Boundary` declares its edge, and `entry` takes the client address from it

**Status:** Accepted
**Date:** 2026-11-30

Proposal: [issue #1896](https://github.com/truvity/sluis/issues/1896).

## Context

[0036](/decisions/0036-volumetric-abuse/#at-the-edge) says that the address of a client comes from a source that the installation chooses: behind an edge that supplies the address in a header, that header; otherwise the last `X-Forwarded-For` entry, which the forwarder itself added. "An installation setting chooses the source, and the other header is ignored." It also says that a production installation on the internet declares its edge, and that `sluis config check` warns when it declares none ([REQ-SEC-025](/requirements/sec/#REQ-SEC-025)). The last `X-Forwarded-For` entry is built; the choice is planned, and no record says where the setting lives. This record amends 0036 with that place.

The address source is a fact of what stands in front of the boundary, not a bound on a rate. The same fact answers both questions: which header carries the client address, and whether an edge is declared at all.

The maintainer chose option B of question R1 on 2026-11-30.

## Decision

- **The config kind `Boundary` gains the field `edge`,** with the values `cloudflare` and `forwarder` ([0008](/decisions/0008-boundaries-and-tenants/)).
- **`entry` derives the client address from it.** With `cloudflare`, the address is `CF-Connecting-IP` and `X-Forwarded-For` is ignored. With `forwarder`, the address is the last `X-Forwarded-For` entry, as it is today, and `CF-Connecting-IP` is ignored. A request with no usable address in the header of its mode counts against its client only, as 0036 says.
- **A `Boundary` with no `edge` reads as `forwarder`,** which is the local installation and today's behaviour. `sluis config check` warns when a production installation's boundary on the internet has no `edge` (REQ-SEC-025); the warning reads this field and no other.
- **The header is trusted only because the entry point accepts the edge's traffic alone,** as 0036 says; declaring `cloudflare` on a boundary that others can reach directly is a configuration error that the documents of each shape warn about.

## Consequences

- One field answers both questions, so the warning and the source cannot disagree.
- `entry` reads `Boundary`, which it already may read; the rate bounds stay bounds.
- The code waits for the pull request that gives the operator a tenant of its own ([#2006](https://github.com/truvity/sluis/pull/2006)), which changes `Boundary` too. After it: the field, its schema and kind page, tests that the other header is ignored in each mode and that a request with no address counts per client only, and the documents of the edge rules per shape.
- Requirements: REQ-SEC-025, and the address rows of the rate limits ([#1896](https://github.com/truvity/sluis/issues/1896)).

## Roads not taken

- **A field of `RateBound` (option A).** The smallest change, since `entry` already reads it, but the source is a fact of the edge, not a bound, and the warning about a missing edge would read a rate document.
- **A new kind `Edge` (option C).** The cleanest separation, but a new kind with its schema, registry rows and page for one field that `Boundary` can hold.

## Follow-ups

- The field, the derivation in `entry` and the warning, after [#2006](https://github.com/truvity/sluis/pull/2006): [#1896](https://github.com/truvity/sluis/issues/1896).
