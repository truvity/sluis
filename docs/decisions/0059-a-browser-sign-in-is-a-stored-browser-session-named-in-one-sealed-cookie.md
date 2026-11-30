# 0059 — A browser sign-in is a stored `BrowserSession`, and one sealed cookie names one per tenant

**Status:** Accepted
**Date:** 2026-11-30

Proposal: [issue #959](https://github.com/truvity/sluis/issues/959).

## Context

[0018](/decisions/0018-sign-in-sessions/) gives the limits of a human session, the session chains and the session cookie: the cookie is sealed and opened at key@ under the boundary's `cookie` key, and `signin` never holds that key. It does not give the browser sign-in a shape. `AuthorizeRequest` carries no session cookie, so every authorization goes to the upstream: a returning browser is never admitted by sluis itself, and `prompt=none` depends on the upstream's session. This record amends 0018 with that shape; it changes no rule of 0018.

Six pieces of work wait on it: RP-initiated logout ([#779](https://github.com/truvity/sluis/issues/779)), back-channel logout to every client of the person ([#780](https://github.com/truvity/sluis/issues/780)), the operator's end of a browser sign-in ([#1625](https://github.com/truvity/sluis/issues/1625)), the listing and revoking of sessions ([#793](https://github.com/truvity/sluis/issues/793)), the account picker per tenant ([#1894](https://github.com/truvity/sluis/issues/1894)) and the device verification page ([#855](https://github.com/truvity/sluis/issues/855)).

The forces:

- **It must be possible to end a browser sign-in from outside the browser.** After an operator ends a person's browser sign-in, the next authorization from that browser must ask for sign-in ([REQ-SESS-056](/requirements/sess/#REQ-SESS-056)). v1 deleted every session row and left the browser sign-in standing, so the next authorization completed silently. A global sign-out ends every session of the account ([REQ-SESS-011](/requirements/sess/#REQ-SESS-011)), and an operator and a person list and revoke sessions ([REQ-SESS-006](/requirements/sess/#REQ-SESS-006)).
- **One browser holds sessions of several tenants,** one identity per tenant, and logging out of one leaves the others ([0020](/decisions/0020-grant-vocabulary-and-token-claims/#one-identity-per-tenant-and-several-sessions-on-the-client), decision SB5 B).
- **The cookie is sealed at key@,** under the boundary's `cookie` key, on every request ([REQ-SESS-045](/requirements/sess/#REQ-SESS-045)). A new generation of that key ends every browser session of the boundary ([0041](/decisions/0041-a-compromised-key-is-revoked-then-replaced/)).
- **Session records hold no e-mail address or name** ([REQ-SESS-005](/requirements/sess/#REQ-SESS-005)) and survive process restarts and upgrades ([REQ-SESS-018](/requirements/sess/#REQ-SESS-018)). Each client session has a `sid` unique per client and single sign-on session ([REQ-SESS-004](/requirements/sess/#REQ-SESS-004)).
- **The cookie is `Secure`, `HttpOnly`, host-prefixed, without `Domain`** ([REQ-SESS-007](/requirements/sess/#REQ-SESS-007)), and named with an installation prefix ([REQ-SESS-019](/requirements/sess/#REQ-SESS-019)).

The maintainer chose option A of question S1 on 2026-11-30.

## Decision

### The stored session

- **A browser sign-in is an item of the temp kind `BrowserSession`,** written by `signin`, scoped to the boundary and the tenant. Its id is 256 random bits that `signin` makes when the sign-in completes; the id says nothing about the person or the tenant.
- **It names its tenant, its subject and its freshness:** the subject (the id of the `Person`, [0020](/decisions/0020-grant-vocabulary-and-token-claims/)), the start of the session, the `auth_time` and the authentication context of the latest authentication, and the freshness of a step-up ([0017](/decisions/0017-identity-and-sign-in/)). It holds no e-mail address and no name (REQ-SESS-005). The subject is personal data, so the item is sealed under the tenant's `chain` key, as the facts of a chain are ([0006](/decisions/0006-keys-and-sealing/)), and erased with the tenant.
- **Its time to live is the human absolute limit,** 24 hours from the start or less ([0018](/decisions/0018-sign-in-sessions/#human-sessions)). An expired item reads as absent. A step-up updates the freshness and never the start.
- **A session chain started from a browser session names it.** Each client session under one browser session has its own `sid` (REQ-SESS-004), and sign-out finds the chains under a browser session by that name, so that "the person's sign-out ends the browser session and every human session under it" of 0018 has something to follow.
- **It lives in the store, so a process restart or an upgrade keeps it** (REQ-SESS-018). Like a chain, it is lost with the temp class and is not in a backup: after a restore, people sign in again ([0010](/decisions/0010-backup-and-recovery/)).

### The cookie

- **One cookie, `__Host-sluis_session`, holds the browser's sessions, one entry per tenant** (SB5 B). An entry names the tenant, the id of the `BrowserSession` and the subject, so that an authorization knows whom it admits without opening the item. The cookie is sealed and opened at key@ under the boundary's `cookie` key, in the batch of the request's other opens (REQ-SESS-045), and `signin` never holds that key.
- **Its attributes are those of the sign-in cookie:** `Secure`, `Path=/`, no `Domain`, `HttpOnly` and `SameSite=Lax` (REQ-SESS-007), and its name carries the installation prefix as `__Host-sluis_signin` does (REQ-SESS-019). `entry` passes it to `signin` with the sign-in cookie and no other cookie.
- **A sign-in to another tenant adds an entry and leaves the others;** a sign-out of one tenant removes its entry and leaves the others.

### An authorization reads the store once

- **`AuthorizeRequest` carries the session cookie.** For the tenant of the request, `signin` takes the entry from the opened cookie and reads its `BrowserSession` once, linearizably, so that a session ended before the request began is seen at once.
- **A live item within the limits admits the browser without the upstream,** and `prompt=none` is answered from it. An absent item, an item of another tenant, or one past the limits that the request asks for (`max_age`, the authentication context) is no session: the request goes to sign-in as today, or is answered `login_required` under `prompt=none`, and the entry is dropped from the cookie.

### Ending a session is a store delete

- **Every end of a browser sign-in deletes its `BrowserSession`:** the person's sign-out ([#779](https://github.com/truvity/sluis/issues/779)), a global sign-out (REQ-SESS-011), an operator's end (REQ-SESS-056, [#1625](https://github.com/truvity/sluis/issues/1625)), the end the directory signals when it disables a person ([REQ-SESS-024](/requirements/sess/#REQ-SESS-024)), and a revoke from the listing (REQ-SESS-006). The delete is made under a grant that policy gives, as every end of a chain is ([0018](/decisions/0018-sign-in-sessions/#session-chains)). The cookie still names the id; the next authorization reads it absent and asks for sign-in.
- **Operators and people list and end browser sessions** through `signin`'s command-line interface and API, by person, from a declared index of `BrowserSession` keyed by a keyed hash of the subject, as the chains are listed. The console's page is built with the console ([0027](/decisions/0027-the-console/)).
- **A new generation of the `cookie` key ends every browser session of the boundary** at the next request, as [0041](/decisions/0041-a-compromised-key-is-revoked-then-replaced/) says; the items expire on their own.

## Consequences

- A person who signed in is admitted again within the day without the upstream, and `prompt=none` answers from sluis. This is the single sign-on that v1 had ([#793](https://github.com/truvity/sluis/issues/793)).
- An operator's end and a sign-out work, because the session they end is an item; the next authorization from that browser asks for sign-in (REQ-SESS-056).
- Every authorization that carries the cookie costs one store read, besides the open at key@ that 0018 already counts. On boards that is a linearizable read; on Lambda it is a DynamoDB read.
- An entry whose item has ended or expired costs one read of an absent item, which store@ records as a refusal, once: the entry is then dropped from the cookie.
- The cookie grows with the number of tenants a browser holds, and a cookie is at most 4 KiB. The account picker fixes the most entries it holds.
- `signin` gains a temp kind, its index by subject and the rules of the kind registry for them. The registry row, the kind page and the requirement rows follow with the code.
- The device verification page, the account picker, back-channel logout and the operator's end can now be built on one stored session.
- Requirements: REQ-SESS-004, REQ-SESS-005, REQ-SESS-006, REQ-SESS-007, REQ-SESS-011, REQ-SESS-018, REQ-SESS-019, REQ-SESS-024, REQ-SESS-045 and REQ-SESS-056 are met by this shape when it is built, and REQ-SESS-058 (sessions of several tenants in one browser) rests on it.

## Roads not taken

- **A stateless sealed cookie and no stored item (option B).** No store read, but nothing outside the browser can end it: an operator's end and a sign-out elsewhere leave it standing until it expires, which fails REQ-SESS-056 and REQ-SESS-011, as v1 did.
- **No browser session, every authorization at the upstream (option C).** Nothing to build, but there is no single sign-on: `prompt=none` depends on the upstream, the device page has nothing to check, and v1's single sign-on session (#793) is not met.
- **One cookie per tenant.** The names would show which tenants a browser holds, and a browser of many tenants would send many cookies on every request; one sealed cookie shows nothing.
- **The facts in the cookie only, and the item a bare marker.** A marker could not be listed by person or show an operator what it ends; the item holds the facts and the cookie the few that an authorization needs.
- **A durable kind.** A restore would bring back sessions of people who were signed out since the archive, and every sign-in would be a durable write.
- **The item keyed by the person.** A person on two browsers would share one session, and ending one browser would end both.

## Follow-ups

- The browser session built: the kind, the cookie and the admission of a returning browser ([#959](https://github.com/truvity/sluis/issues/959), [#793](https://github.com/truvity/sluis/issues/793)).
- RP-initiated logout ([#779](https://github.com/truvity/sluis/issues/779)) and back-channel logout ([#780](https://github.com/truvity/sluis/issues/780), [0060](/decisions/0060-back-channel-logout-is-sent-from-an-outbox-that-signin-keeps/)).
- The operator's end and the listing ([#1625](https://github.com/truvity/sluis/issues/1625), [#793](https://github.com/truvity/sluis/issues/793)).
- Open: the most tenants one cookie holds, and which entry a sign-in past it replaces, fixed with the account picker ([#1894](https://github.com/truvity/sluis/issues/1894)).
