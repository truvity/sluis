#!/usr/bin/env bash
# The go-writer fixture of truvity/audit, copied into third_party/audit/go-writer/ and pinned (issue #2000).
#
# audit makes the fixture with its writer (writer/internal/writerd, TestExportFixture): a log of 40 records, 13 of
# them naming no tenant (audit record 0025), its verifier key, and opened.json, what the writer's stand-in for the
# seal port opened each entry to, at its address. sluis's indexer and reader read it in their tests.
#
#   tools/audit/fixture.sh sync COMMIT   copy the fixture of audit at COMMIT (a full commit id) and write the PIN; needs
#                                        the network. Running it again at the same commit changes nothing.
#   tools/audit/fixture.sh verify        fetch audit at the PIN's commit and fail when the copy differs from it; needs the
#                                        network. The offline check of the copy against its PIN is
#                                        tools/checks/audit-fixture.mjs (`just check-audit-fixture`, in check-rules).
set -euo pipefail

repo=truvity/audit
src=writer/internal/writerd/testdata/go-writer
dir=third_party/audit/go-writer
pin=third_party/audit/PIN

cd "$(git rev-parse --show-toplevel)"
die() { echo "audit-fixture: $*" >&2; exit 1; }

# fetch COMMIT DEST: the fixture's directory of audit at COMMIT, into DEST.
fetch() {
	local commit=$1 dest=$2 tmp
	[[ "$commit" =~ ^[0-9a-f]{40}$ ]] || die "the commit is not a full commit id"
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' RETURN
	git -C "$tmp" init -q
	git -C "$tmp" remote add origin "https://github.com/$repo.git"
	git -C "$tmp" fetch -q --depth=1 --filter=blob:none origin "$commit"
	git -C "$tmp" sparse-checkout set --no-cone "/$src/"
	git -C "$tmp" checkout -q FETCH_HEAD
	[ "$(git -C "$tmp" rev-parse HEAD)" = "$commit" ] || die "audit did not give the commit asked for"
	[ -d "$tmp/$src" ] || die "audit at $commit has no $src"
	mkdir -p "$dest"
	cp -R "$tmp/$src/." "$dest/"
}

# pin_of DIR COMMIT: the PIN text of the files of DIR.
pin_of() {
	local d=$1 commit=$2
	echo "# The go-writer fixture of audit, copied unchanged by tools/audit/fixture.sh; never edit the files by hand."
	echo "source: $repo"
	echo "commit: $commit"
	echo "path: $src"
	(cd "$d" && find . -type f | sed 's|^\./||' | LC_ALL=C sort | while IFS= read -r f; do
		echo "file: $(sha256sum "$f" | cut -d' ' -f1) $f"
	done)
}

case "${1:-}" in
sync)
	commit=${2:-}
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	fetch "$commit" "$tmp/copy"
	rm -rf "$dir"
	mkdir -p "$(dirname "$dir")"
	cp -R "$tmp/copy" "$dir"
	pin_of "$dir" "$commit" >"$pin"
	echo "audit-fixture: copied $src of $repo at ${commit:0:12} to $dir"
	;;
verify)
	commit=$(sed -n 's/^commit: //p' "$pin")
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	fetch "$commit" "$tmp/copy"
	diff -r "$tmp/copy" "$dir" >/dev/null || die "$dir differs from $src of $repo at $commit"
	[ "$(pin_of "$tmp/copy" "$commit")" = "$(cat "$pin")" ] || die "$pin is not the PIN of $src at $commit"
	echo "audit-fixture: $dir is $src of $repo at ${commit:0:12}"
	;;
*)
	die "usage: tools/audit/fixture.sh sync COMMIT | verify"
	;;
esac
