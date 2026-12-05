# 0082 — The GitHub controller adopts an organisation setting it did not create, on a match or on an explicit overwrite

**Status:** Accepted (2026-12-06; proposed 2026-12-05). Amends [0080](0080-the-github-controller-reconciles-an-organisations-settings-from-a-document-it-reads-at-run-time.md)
(D8: the controller touches only what it created, and the one exception to it). Tracked in
[sluis#2058](https://github.com/truvity/sluis/issues/2058).
**Date:** 2026-12-05

## Context

[0080](0080-the-github-controller-reconciles-an-organisations-settings-from-a-document-it-reads-at-run-time.md) D8 says
the controller touches only the names it recorded writing. A name GitHub holds that is not in the record is a
`conflict` when it differs from the document, and is never written, adopted or removed. A secret's value cannot be
compared, so an existing secret the controller did not write is always a conflict. The one exception is the
installation's own variables, which the controller always writes.

The rule keeps the controller from overwriting what somebody else made. Its price is on the first day. An organisation
whose document declares settings that GitHub already holds cannot move from `report` to `enforce` with a clean report:
every such name is a `conflict`. The only remedy D8 gives is to delete the setting on GitHub and let the controller
create it again. That leaves a gap in which workflows read no value, and for a variable that is the release switch of a
pipeline or a flag of the estate, the gap is an outage of the thing it controls.

Two kinds of existing variable meet this. A vendor-owned variable, such as a release-automation switch or a fleet-estate
flag, carries a value the organisation chose and the platform does not set. A platform-valued variable carries a value
the installation sets; the controller already writes those, so they are not in this record's scope. Until adoption
ships, an operator falls back on D8's remedy, or on an interim writer outside sluis.

The maintainer decided on 2026-12-05 that sluis gets an adoption step for settings it did not create, and that the
adoption is explicit and audited, never silent. The first proposal on the issue was a named `adopt:` list in the
document. The design settled for this record drops it.

## Decision

1. **D1. The declaration is the explicit act.** The controller looks only at the names the document declares. The
   document is rendered from a reviewed registry, so a declared name has been reviewed already. There is no separate
   adopt list for variables or security configurations.
2. **D2. Variables and security configurations are adopted on an exact match.** A variable GitHub holds and the
   controller did not write is adopted when its value, visibility and repositories equal the document's. A security
   configuration is adopted when its settings and its attachment equal the document's. Adoption writes nothing to
   GitHub. It adds the name to the record, so from the next pass the name is managed as if the controller had created
   it. When any field differs, the name is not adopted and the row says which fields differ. Selected repositories are
   compared as a set of repository ids, order-free, after the document's repository names are resolved in the same
   pass. So a different order is not a difference, and a repository renamed between the document's render and the pass
   is compared by its id and not by a stale name.
3. **D3. A secret is adopted only with `adopt: overwrite`.** A secret's value cannot be read, so a match cannot be
   shown. The secret declaration gains one optional field, `adopt`, whose only value is `overwrite`. With it, a secret
   GitHub holds and the controller did not write is adopted: the next `enforce` pass writes the document's value over
   GitHub's and records the name. The value written is the one the declaration's `parameter` resolves to in the
   organisation's own store. The declaration never carries a value. `report` mode shows `would adopt: overwrite` first. Without the field the secret stays
   held, as `adopt held: cannot compare a secret`. The field is on secret declarations only.
4. **D4. One row per declared setting.** Every pass emits one row for each setting the document declares, with a state
   and a reason, in the service log and in the console's organisation settings view.

   | State | Meaning |
   |---|---|
   | `in sync` | GitHub already matches the document. |
   | `would adopt` | `report` mode: GitHub matches (or `adopt: overwrite` is set) and the controller did not create it. Nothing is recorded. |
   | `adopted` | `enforce` mode: the name was added to the record. For a variable or a configuration nothing was written to GitHub. |
   | `adopt held: differs <fields>` | GitHub holds the name and it differs. This is today's `conflict`, now naming the fields. |
   | `adopt held: cannot compare a secret` | A secret GitHub holds, with no `adopt: overwrite`. |
   | `create`, `update`, `remove` | As today. |
   | `removal held` | As today (D8's mass-removal guard). |

   The `changes=N` count of the pass log line counts writes only. Held rows have their own count. An adoption by match
   is not a write.
5. **D5. Adoption is audited.** `roster.github_org_setting.adopted` is one record per adoption. It names the
   organisation, the kind and the name, and says `matched` or `overwrite`. It never carries a value. A held adoption
   is audited once while it stands, as `conflict` is today. In `report` mode nothing is recorded or audited as adopted.
6. **D6. Adoption is one-shot.** Once a name is in the record, `adopt: overwrite` does nothing. The row reports the
   field as stale, so an operator can take it out of the document. A stale field is not an error and is not refused.
7. **D7. An adopted name is fully managed.** From the pass that records it, the name follows D8 of 0080 like any name
   the controller created. Dropping it from the document removes it from GitHub, subject to the same checks: the name
   must be one GitHub accepts, a platform-owned name the installation does not set is never removed, and a pass that
   would remove more than half of the document-owned recorded names removes none and reports `removal held`. This is
   the one way adoption widens what the controller may delete, and it is meant.
8. **D8. The installation's own variables keep their exception.** The controller always writes them from the
   installation's configuration, so they need no adoption and no `adopt` field.

## Consequences

- An organisation with existing settings moves to `enforce` without a gap. A variable that already equals the document
  is adopted with no write. A variable that differs is held, and the operator makes GitHub or the document match, then
  the next pass adopts it.
- The registry and its renderers do not change for variables and security configurations. Only a secret declaration
  gains a field, and only when its owner wants the overwrite.
- A secret is never adopted by accident. Its adoption replaces GitHub's value with the document's, so the operator
  reads that in the report before `enforce` runs.
- The one-time cost of adoption is a record entry. The lasting cost is D7: an adopted name that is later dropped from
  the document is removed from GitHub. An operator who adopts a name the organisation still needs must keep it in the
  document.
- The change count of a pass drops for an organisation moving to `enforce`, because adoptions are not writes. A
  dashboard that alerts on `changes` sees only the writes, and reads held rows from their own count.
- The audit catalogue gains one action, `roster.github_org_setting.adopted`, and moves to the next minor version with
  its released fixture.
- The report's `settings` object gains the rows and the held count. A console that does not know them ignores them.
- The guide for moving an organisation to `enforce` changes: an existing setting no longer needs deleting first.
- A writer outside sluis that set a name before adoption, such as an interim script, must stop writing that name once
  its row says `adopted`. Two writers on one managed name undo each other's changes at every pass.

## Known limits

- A match is a match at the moment of the pass. A value somebody changes on GitHub a minute later is overwritten by the
  next pass, as for any managed name.
- A variable GitHub holds that equals the document but belongs to somebody who expects to keep it is adopted all the
  same. The declaration in the reviewed registry is the only check, which is the reason for putting the registry
  review in front of it.

## Alternatives considered

**A named `adopt:` list for variables.** A second list beside the declarations, checked for names the document does not
declare and for platform-owned names. Rejected: it adds a field to the registry and a change to every renderer, and it
gives no extra safety, because a name is declared only after review and an adoption on match changes nothing on
GitHub.

**Implicit secret adoption.** Adopt a secret that exists, as for a variable. Rejected: a secret's value cannot be
compared, so adopting it silently would write the document's value over a value nobody has seen. The overwrite has to
be asked for by name.

**Keep D8 unchanged.** Rejected: it blocks `enforce` for every organisation that has settings already, and its
remedy, delete and recreate, leaves workflows without a value in between.
