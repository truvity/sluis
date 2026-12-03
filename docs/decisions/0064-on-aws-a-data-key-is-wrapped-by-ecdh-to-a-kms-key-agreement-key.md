# 0064 — On AWS a data key is wrapped by ECDH to a KMS key-agreement key, as on a card, and a boundary has no symmetric KMS key

**Status:** Proposed
**Date:** 2026-12-03

Proposal: [issue #2040](https://github.com/truvity/sluis/issues/2040).

## Context

[0006](/decisions/0006-keys-and-sealing/) gives a boundary on AWS one symmetric KMS key: `key@` makes each data key with `GenerateDataKey` under it, with the encryption context {boundary, tenant, purpose}, and the baseline is 1 symmetric key and 5 asymmetric keys. On boards the same data key is made in software and wrapped by ECDH P-384 for each card's key-agreement key and for the backup recovery key. So sluis has two wrap methods, one per runtime.

The mechanics of sealing moved to atoom's `seal` block ([seal block](https://github.com/truvity/atoom/blob/master/blocks/seal/docs/seal-block.md), READ 2026-12-03, atoom v0.14.0). It has one wrap method: ECDH-ES on P-384 with an ephemeral key, HKDF-SHA384 over `domain | installation | scope | purpose | generation | recipient`, and AES key wrap (RFC 3394). It reaches the key store only through the key port's `Ecdh`, which the `awskms` driver serves with `DeriveSharedSecret` on a `KEY_AGREEMENT` key ([awskms layout](https://github.com/truvity/atoom/blob/master/key/awskms/docs/layout.md)). The key port has no call for `GenerateDataKey`. The maintainer settled on 2026-12-03 that atoom keeps that one method on every installation, AWS included, with tenants separated by seal scopes, and adds no symmetric KMS mode. sluis's scopes in the block are its tenants (empty for the boundary's own keys) and its KV stores.

This record partly supersedes 0006 and 0010. The parts it replaces:

- In 0006, "Key purposes": the bullet "A boundary's one symmetric KMS key is shared by all its data keys, each wrap under its own encryption context", and the words "(an encryption context under a key policy)" in the sharing test.
- In 0006, "Keys per boundary on AWS": the count "1 symmetric key and 5 asymmetric keys", the table row `Symmetric`, the bullet "The symmetric key's policy names `key@`'s role alone" as far as it names the symmetric key, the bullet "A data key is made with `GenerateDataKey` under the symmetric key", the bullet "KMS automatic rotation applies to the symmetric key", and in the archive bullet the words "`key@` calls `GenerateDataKey` under it for `exporter@`" and "does not change the baseline of 1 + 5".
- In 0006, "Where a tenant's keys live": the operations "Encrypt, Decrypt, GenerateDataKey" in the customer-account bullet.
- In 0006, "Data keys": "On AWS it is made by `GenerateDataKey` under the boundary's one symmetric key".
- In 0006, "DataKeyWrap": the bullet "On AWS there are two wraps" and the diagram's node "AWS: GenerateDataKey ciphertext".
- In 0006, "Rotation": "The symmetric KMS key uses KMS automatic rotation".
- In 0010, "The archive key": the bullet "On AWS key@ calls `GenerateDataKey` for exporter@", and in "Residency" the sentence "Only the symmetric key is replicated, for loss protection".

Everything else in 0006 and 0010 stands: five data keys per tenant and four per boundary, the purposes, the signed list of recipients, the cache, erasure by deleting wraps, the backup recovery key and the archive format.

## Decision

### One wrap method on every runtime

- **A data key is made in `key@`'s memory and wrapped by ECDH P-384 for each recipient, on AWS as on boards.** On AWS the recipient is the boundary's KMS key-agreement key (`ECC_NIST_P384`, `KEY_AGREEMENT`); on a board it is each card's key in slot `9d`. Every data key is also wrapped for the backup recovery key ([0006](/decisions/0006-keys-and-sealing/#the-backup-recovery-key)), so REQ-KEYS-100 is the same wrap on both runtimes.
- **Making a wrap needs only the recipient's public key.** A new tenant, a new generation and a rewrap cost no KMS call; opening a wrap costs one `DeriveSharedSecret`, on a cache miss only ([0006](/decisions/0006-keys-and-sealing/#the-cache)).
- **The KMS key-agreement key is a recipient of the `KeyPlan`** like a card: its id is the RFC 7638 thumbprint of its public key, and `key@` wraps to it only because the signed list names it ([0006](/decisions/0006-keys-and-sealing/#who-may-receive-a-wrap)).
- **The key policy of the key-agreement key names `key@`'s role alone** for `kms:DeriveSharedSecret`, as the signing keys' policies do for `kms:Sign`; the control-plane rule of 0006's "Rotation" applies unchanged.

### Keys per boundary on AWS

A boundary on AWS needs **6 asymmetric keys and no symmetric key**, with one trust domain and one audit writer instance: the key-agreement key (P-384, wrapping), the token-signing key, the X.509 intermediate (with the PKI add-on), the SSH user CA and the SSH host CA (P-384 each), and the audit log's P-256 key. Each further trust domain adds one P-384 key and each further writer instance one P-256 key, as before.

### What the encryption context did, and what does it now

| The symmetric key gave | Lost | What holds it now |
|---|---|---|
| A wrap bound to {boundary, tenant, purpose} by the KMS encryption context | KMS no longer sees which tenant or purpose a wrap is for | The HKDF info of the wrap binds the installation, the scope (the tenant, or `-`), the purpose, the generation and the recipient: a wrap moved to another scope, purpose or generation derives another key and does not open. The envelope also binds the address ([0006](/decisions/0006-keys-and-sealing/#seal-and-open)) |
| A CloudTrail event per data-key open, carrying {boundary, tenant, purpose} | A `DeriveSharedSecret` event names the key and the caller, not the tenant | `key@`'s audit facts, which name the tenant and the purpose of a seal, an open and a refusal; CloudTrail still shows each KMS use by `key@`'s role and nobody else's |
| A key-policy condition on the encryption context for each use (REQ-ISO-069) | No KMS-side condition per use, tenant or purpose: `DeriveSharedSecret` takes no context | `key@`'s rules per actor, purpose and scope, and the grant check for `data` and `evidence` ([0007](/decisions/0007-policy-and-sealed-grants/)); the key policy names `key@`'s role alone, which is the only principal the condition ever narrowed |
| KMS automatic rotation of the wrapping key | No automatic yearly rotation | Rotation by a new key-agreement key: added to the `KeyPlan` as a recipient, every data key rewrapped for it (`Rewrap`), then the old key's wraps deleted and the key retired, as a card is replaced ([0006](/decisions/0006-keys-and-sealing/#rotation)). The data keys rotate by generation as before |

### The backup archive key on AWS

- **The archive key is wrapped by ECDH P-384 on AWS too,** for the key-agreement public keys named in the `BackupPlan`: the restore role's dedicated KMS key-agreement key, which may live in another account and which only the restore role may use, and the backup recovery key. `key@` gives `exporter@` public keys only, so the backup job wraps without being able to unwrap, as on boards ([0010](/decisions/0010-backup-and-recovery/#the-archive-key)).
- **An archive of one runtime restores on the other with no rewrap** when its plan names the target's restore key, because both runtimes now wrap the same way. A board archive that names only board keys still needs the backup recovery key's rewrap.

## Consequences

- One wrap method, one code path and one set of test vectors for every runtime; the `awskms` driver needs only the key port, and sluis needs no AWS-only branch in `key@`.
- A tenant and a generation cost no KMS call to create; only a cache miss calls KMS. `DeriveSharedSecret` is an ECC operation, and the ECC request quota is shared with token signing in the account and Region ([0037](/decisions/0037-capacity-is-measured-before-it-is-promised/#the-key-service-from-lambda)), so cache misses and signatures now draw on one quota (UNVERIFIED that `DeriveSharedSecret` counts against that quota; the capacity spike checks it).
- KMS stops being a second witness of which tenant's key is opened; `key@`'s audit facts are the only per-tenant record of it. A compromised `key@` already yielded its cached data keys and the use of KMS ([0006](/decisions/0006-keys-and-sealing/#consequences)), so the reach of a compromise does not grow.
- Rotation of the wrapping key becomes an operator step with a rewrap pass, not a setting; principle 3's event rule applies to the KMS key as to a card.
- The region rule of [0010](/decisions/0010-backup-and-recovery/) loses its one replicated key: a multi-Region replica of the key-agreement key, or the backup recovery key's wrap alone, carries loss protection; see Follow-ups.
- A customer-account tenant's wrapping key is a key-agreement key in that account, used through `DeriveSharedSecret`, `Sign` and `GetPublicKey` only.

## Roads not taken

- **Keep `GenerateDataKey` under one symmetric key on AWS.** Two wrap methods, an AWS-only path in `key@` and a call the key port does not have; atoom declined the mode on 2026-12-03.
- **A symmetric KMS key per tenant, or per tenant and purpose.** It brings back the context's per-tenant trail at the price of a KMS key and a policy per tenant, which 0006 already refused.
- **`Encrypt` and `Decrypt` of a software data key under a symmetric KMS key, beside ECDH.** Still a second method and a symmetric key in the baseline, for an audit trail that `key@`'s facts give.

## Follow-ups

- The requirements that follow, rewritten when this record is accepted: REQ-ISO-068, REQ-ISO-069, REQ-KEYS-049, REQ-KEYS-050, REQ-KEYS-051, REQ-KEYS-068 and REQ-BACKUP-018, with the key registry (`docs/architecture/keys.yaml`) and the pages that state the AWS baseline. [#2040](https://github.com/truvity/sluis/issues/2040).
- Open: loss protection of the wrapping key on AWS, a multi-Region replica of the key-agreement key (UNVERIFIED that KMS replicates a `KEY_AGREEMENT` key) or the backup recovery key's wrap alone. [#2040](https://github.com/truvity/sluis/issues/2040).
- Open: whether the `seal` block takes a recipient list per scope, which a customer-account tenant needs for its own key-agreement key. [#2040](https://github.com/truvity/sluis/issues/2040).
- On acceptance: the status of [0006](/decisions/0006-keys-and-sealing/) and of [0010](/decisions/0010-backup-and-recovery/) becomes "Accepted; partly superseded by 0064".
