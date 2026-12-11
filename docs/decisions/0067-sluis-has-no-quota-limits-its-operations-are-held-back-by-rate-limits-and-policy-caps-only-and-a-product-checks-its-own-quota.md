# 0067 — sluis has no quota limits, its operations are held back by rate limits and policy caps only, and a product checks its own quota

**Status:** Accepted
**Date:** 2026-12-11

Proposal: [issue #1846](https://github.com/truvity/sluis/issues/1846), withdrawn by this record.

## Context

[0046](/decisions/0046-limits-on-the-request-path-and-usage-in-audit/) put a limit check on the request path of sluis, next to the policy decision: a counter of use for a customer and a product in the current period, compared with a limit that the product writes, and a refusal before any work is done. [0053](/decisions/0053-the-limit-counter-is-keyed-by-customer-and-product-and-sluis-never-uses-the-organisation/) keyed that counter by the customer and the product, or by the tenant and the client, and [0066](/decisions/0066-store-moves-onto-atooms-state-block-and-no-stored-item-moves/) planned its place in the state block (a counter row and step S8). The check had no actor, no counter kind and no caller: it was planned, and nothing of it was built ([#1846](https://github.com/truvity/sluis/issues/1846)).

[0048](/decisions/0048-product-apis-take-the-identity-providers-tokens/) had already decided that a product API takes the identity provider's token and never a sluis token, so a product's paid action is on no path that sluis serves. A limit check in sluis would count the use of one product for it, on a path that the product does not take.

Owner decision, 2026-12-11: sluis carries no quota limits. This record states that decision and says which parts of earlier records it replaces.

## Decision

- **sluis has no quota limits at all.** It checks no limit, keeps no counter of use and holds no limit that a product writes.
- **sluis has no quota limits; its operations are held back by rate limits (the edge, Cloudflare's WAF, then `entry`'s token buckets per client and per source, [0036](/decisions/0036-volumetric-abuse/)) and by policy caps on mints; never by a count of use per customer or product.** The two rate-limit layers are the ones that 0036 decides, and the edge does not replace the buckets. The policy caps are the live tokens per caller and target and the mints per caller per hour ([REQ-EXCH-022](/requirements/exch/#REQ-EXCH-022), [0025](/decisions/0025-integrations/)). A sign-in, a token mint and a signature are bounded by these and by nothing that counts use for a customer.
- **A product checks its own quota.** The product owns its plans, its limits and its counters, and a product API never takes a sluis token ([0048](/decisions/0048-product-apis-take-the-identity-providers-tokens/)).
- **sluis does not check product limits.** It does not hold them, read them or enforce them for a product, and no product writes a limit into sluis.

### What this supersedes

- **[0046](/decisions/0046-limits-on-the-request-path-and-usage-in-audit/), in part.**
  - The section "Limits and balances" as far as it says that sluis checks a limit on the request path, compares a counter of use for a customer and a product with a limit, refuses at the limit, holds the counter, and that the product writes the limit.
  - The sentence "The counters of the limit check are made from them", in the usage bullet of "Usage goes to audit".
  - The section "The counters: the starting point", which measures the counter of the check, with its design peak.
  - The consequences "The limit check adds one counter update to the request path of every limited operation" and "A price change, a new plan and a new customer need no sluis deploy. The product writes the limit", and the line that REQ-QUOTA-097 states the check.
  - The roads not taken "No limit check, usage only" (it is the road taken now, for sluis), and the two about the shape of a counter write.
  - The Follow-ups on the shape of the counters, on the actor of the check and on what the path does when the check cannot answer, and the limit-check half of the Follow-up on the emitter.
  - Not touched: the usage records and how sluis hands them to audit, the required call, the idempotency key of a usage event and that a usage event holds no personal data. The usage records to audit stay unchanged (owner decision, 2026-12-11).
  - 0046's status line holds one record number, and it now names this one. 0053 had already superseded other words of 0046, and that stands.
- **[0053](/decisions/0053-the-limit-counter-is-keyed-by-customer-and-product-and-sluis-never-uses-the-organisation/), in part.** The key of the counter (the customer and the product, or the tenant and the client), the counting of staff and robots, and the consequences and Follow-up about the check. The rule that sluis does not use the organisation, and calls no organisation service, in a policy decision stands, as does the `org` attribute of `Person` and `Account`. 0053's status line now names this record.
- **[0066](/decisions/0066-store-moves-onto-atooms-state-block-and-no-stored-item-moves/), by amendment.** The Counters row of its table and step S8 planned a limit counter. Both are withdrawn: sluis has no counter, so store@ gets no counter kind for one. The block's counters (atoom's own) are not changed, and `RateWindow` stays a temp kind.
- **[0048](/decisions/0048-product-apis-take-the-identity-providers-tokens/) and [0051](/decisions/0051-exchange-targets-resource-clients-only-and-policy-decides-who-gets-what/)** name the limit check in passing, as a reader of the facts of the subject token. Those words lapse with the check. Both status lines stand, because the rest of each record is untouched.
- **The planned limit check ([#1846](https://github.com/truvity/sluis/issues/1846)) is withdrawn.** The requirement rows REQ-QUOTA-097, REQ-QUOTA-098, REQ-QUOTA-099 and REQ-QUOTA-100 are withdrawn and keep their ids. REQ-QUOTA-101 keeps its rule for a policy decision and drops the limit check.

## Consequences

- There is no limit check on the request path of sluis, no counter of use, no counter kind in store@ and no limit configuration. The path is shorter by one counter update per operation, and nothing of it has to be built.
- No quota limit on how much one customer or one product may use is enforced in sluis. What holds the volume back is the two rate-limit layers of [0036](/decisions/0036-volumetric-abuse/), Cloudflare's WAF at the edge and then `entry`'s buckets per client and per source, and the policy caps on mints. This is a weaker control than a per-customer counter would have been: a rate limit is not a quota, so a caller that stays under the rates is not stopped by a count over a day or a month, and nothing in sluis counts use per customer or per product. The [threat model](/security/threat-model/) says so in its row T-45.
- A product that sells by use counts that use itself, in its own code and with its own data, and sluis never sees the counter.
- The rate limits and the policy caps stay as they are: `entry`'s buckets (built, [0036](/decisions/0036-volumetric-abuse/)) and the caps on mints (REQ-EXCH-022, [0025](/decisions/0025-integrations/)). Quota is consumption control only, and it is the product's. If sluis ever needs more rate limiting, it can be added later, as a rate limit and not as a count of use.
- Nothing is written into sluis when a plan, a price or a limit changes, so no sluis deploy is needed for one either.
- The architecture, requirement, glossary and roadmap pages that described a limit check now say that there is none.

## Roads not taken

- **The limit check on the request path, as 0046 and 0053 plan it.** It counts the use of a product on a path that the product's own API never takes ([0048](/decisions/0048-product-apis-take-the-identity-providers-tokens/)), and the owner decided that sluis has no quota limits and that products own their quota.
- **sluis counts its own operations through the shared quota library.** sluis would check limits for its own operations only, through the library that products use. It lost with the rest: the owner decided that sluis has no quota limits.
- **The library counts on a table of its own, with atoom's storage driver in process.** This was one way to count sluis's own operations. It is moot: sluis counts nothing, and the owner decided that products own their quota.
- **The library counts through store@, with a counter kind.** This was the other way to count sluis's own operations, and it would have made store@ declare a counter kind. It is moot for the same reason.
- **Rate limiting for quota.** Not needed: consumption control is the product's, and the two rate-limit layers of [0036](/decisions/0036-volumetric-abuse/) and the policy caps on mints already bound what sluis spends.
- **Everything at the edge.** [0036](/decisions/0036-volumetric-abuse/) already rejects it: the edge does not know clients or tenants, so `entry`'s buckets and the policy caps stay.

## Follow-ups

- Requirements: REQ-QUOTA-097 to REQ-QUOTA-100 are withdrawn with this record, and REQ-QUOTA-101 is reworded. REQ-TEST-021 keeps the smoke of the usage stream, and its limit-check half is withdrawn as REQ-TEST-022.
- The planned limit check, [#1846](https://github.com/truvity/sluis/issues/1846), is withdrawn, and the roadmap drops the item.
- The facts that a policy decision reads from the subject token stay with [#1843](https://github.com/truvity/sluis/issues/1843).
