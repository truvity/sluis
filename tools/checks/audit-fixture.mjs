#!/usr/bin/env node
// The go-writer fixture of truvity/audit, copied into third_party/audit/go-writer/ (issue #2000), offline.
//
// tools/audit/fixture.sh copies the fixture of audit at one commit and writes third_party/audit/PIN: the source, the
// commit, the path in audit, and the sha256 of every file. This check keeps the copy honest with no network:
//
//   - the PIN names truvity/audit, a full commit id and the fixture's path, and lists each file once;
//   - every file of the copy is in the PIN with its sha256, and every file of the PIN is in the copy.
//
// Whether the copy is audit's file at that commit is `tools/audit/fixture.sh verify`'s, which fetches. Moving the pin is
// `tools/audit/fixture.sh sync COMMIT`, which changes the copy and the PIN together.
//
// usage: tools/checks/audit-fixture.mjs [repo-root]
import { createHash } from 'node:crypto';
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs';
import { join, relative } from 'node:path';
import { reporter, repoRoot } from './lib.mjs';

const root = repoRoot();
const { error, finish } = reporter('check-audit-fixture');

const DIR = 'third_party/audit/go-writer';
const PIN = 'third_party/audit/PIN';
const PATH = 'writer/internal/writerd/testdata/go-writer';

if (!existsSync(join(root, PIN))) error(`${PIN} is missing`);
if (!existsSync(join(root, DIR))) error(`${DIR} is missing`);
if (!existsSync(join(root, PIN)) || !existsSync(join(root, DIR))) finish(0, 'files');

const pinned = {};
const files = new Map();
for (const [i, line] of readFileSync(join(root, PIN), 'utf8').split('\n').entries()) {
  if (!line.trim() || line.startsWith('#')) continue;
  const f = /^file: ([0-9a-f]{64}) (\S+)$/.exec(line);
  if (f) {
    if (files.has(f[2])) error(`${PIN}:${i + 1}: ${f[2]} is listed twice`);
    files.set(f[2], f[1]);
    continue;
  }
  const m = /^(source|commit|path): (\S+)$/.exec(line);
  if (!m) { error(`${PIN}:${i + 1}: expected "source: ...", "commit: ...", "path: ..." or "file: <sha256> <path>"`); continue; }
  if (m[1] in pinned) error(`${PIN}:${i + 1}: ${m[1]} is given twice`);
  pinned[m[1]] = m[2];
}
if (pinned.source !== 'truvity/audit') error(`${PIN}: source must be truvity/audit`);
if (!/^[0-9a-f]{40}$/.test(pinned.commit ?? '')) error(`${PIN}: commit must be a full 40-digit commit id of truvity/audit`);
if (pinned.path !== PATH) error(`${PIN}: path must be ${PATH}`);
if (!files.size) error(`${PIN}: lists no file`);

const walk = (d) => readdirSync(d).flatMap((n) => (statSync(join(d, n)).isDirectory() ? walk(join(d, n)) : [join(d, n)]));
const copy = walk(join(root, DIR)).map((p) => relative(join(root, DIR), p));
for (const rel of copy) {
  const want = files.get(rel);
  if (!want) { error(`${DIR}/${rel} is not in ${PIN}; copy with tools/audit/fixture.sh, never by hand`); continue; }
  const got = createHash('sha256').update(readFileSync(join(root, DIR, rel))).digest('hex');
  if (got !== want) error(`${DIR}/${rel}: its sha256 is ${got}, but ${PIN} pins ${want}`);
}
for (const rel of files.keys()) if (!copy.includes(rel)) error(`${PIN} lists ${rel}, which ${DIR} does not have`);

finish(copy.length, 'files of the audit fixture');
