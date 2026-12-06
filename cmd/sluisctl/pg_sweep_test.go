//go:build unix

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func agedDir(t *testing.T, path string, age time.Duration) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "client.key"), []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

// sweepRoot is a temporary directory only its owner can write to, like a
// per-user TMPDIR, whatever the umask: the sweep skips any other kind.
func sweepRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}

	return root
}

func pathExists(path string) bool {
	_, err := os.Lstat(path)

	return err == nil
}

func TestSweepRemovesOnlyOldRealDirectoriesOfTheCurrentUser(t *testing.T) {
	root := sweepRoot(t)
	outside := t.TempDir()
	agedDir(t, filepath.Join(root, "sluisctl-pg-old"), 48*time.Hour)
	agedDir(t, filepath.Join(root, "sluisctl-pg-young"), time.Hour)
	agedDir(t, filepath.Join(root, "sluisctl-pg-edge"), 23*time.Hour)
	agedDir(t, filepath.Join(root, "unrelated-old"), 48*time.Hour)
	agedDir(t, filepath.Join(outside, "target"), 72*time.Hour)
	if err := os.Symlink(filepath.Join(outside, "target"), filepath.Join(root, "sluisctl-pg-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sluisctl-pg-file"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-72 * time.Hour)
	if err := os.Chtimes(filepath.Join(root, "sluisctl-pg-file"), old, old); err != nil {
		t.Fatal(err)
	}

	sweepStalePrivateCopies(root, time.Now(), privateCopyMaxAge)

	if pathExists(filepath.Join(root, "sluisctl-pg-old")) {
		t.Error("an old private copy of this user's was left")
	}
	for _, kept := range []string{
		filepath.Join(root, "sluisctl-pg-young"),
		filepath.Join(root, "sluisctl-pg-edge"),
		filepath.Join(root, "unrelated-old"),
		filepath.Join(root, "sluisctl-pg-link"),
		filepath.Join(root, "sluisctl-pg-file"),
		filepath.Join(outside, "target", "client.key"),
	} {
		if !pathExists(kept) {
			t.Errorf("%s was removed", kept)
		}
	}
}

func TestSweepLeavesAnotherUsersDirectoriesAlone(t *testing.T) {
	root := sweepRoot(t)
	agedDir(t, filepath.Join(root, "sluisctl-pg-theirs"), 48*time.Hour)
	saved := processUID
	processUID = func() int { return os.Getuid() + 1 }
	t.Cleanup(func() { processUID = saved })

	sweepStalePrivateCopies(root, time.Now(), privateCopyMaxAge)

	if !pathExists(filepath.Join(root, "sluisctl-pg-theirs")) {
		t.Error("a directory that is not this user's was removed")
	}
}

func TestSweepOfAMissingDirectoryIsSilent(t *testing.T) {
	sweepStalePrivateCopies(filepath.Join(t.TempDir(), "absent"), time.Now(), privateCopyMaxAge)
}

// The sweep is skipped where another user could rename a directory of ours
// to a sluisctl-pg- name: a root anyone can write to without the sticky bit.
func TestSweepSkipsARootOthersCanRenameIn(t *testing.T) {
	for name, tc := range map[string]struct {
		mode      os.FileMode
		wantSwept bool
	}{
		"world-writable, no sticky":  {0o777, false},
		"group-writable, no sticky":  {0o770, false},
		"world-writable with sticky": {0o777 | os.ModeSticky, true},
		"private":                    {0o700, true},
		"others can read, not write": {0o755, true},
	} {
		t.Run(name, func(t *testing.T) {
			root := sweepRoot(t)
			dir := filepath.Join(root, "sluisctl-pg-old")
			agedDir(t, dir, 48*time.Hour)
			if err := os.Chmod(root, tc.mode); err != nil {
				t.Fatal(err)
			}

			sweepStalePrivateCopies(root, time.Now(), privateCopyMaxAge)

			if swept := !pathExists(dir); swept != tc.wantSwept {
				t.Errorf("swept = %v, want %v", swept, tc.wantSwept)
			}
		})
	}
}

// A root owned by another user who is not root is not swept either, whatever
// its mode: that owner can rename entries in it. Our own and root's are.
func TestSweepSkipsARootAnotherUserOwns(t *testing.T) {
	for name, tc := range map[string]struct {
		owner     func(actual int64) int64
		wantSwept bool
	}{
		"owned by this user":      {func(actual int64) int64 { return actual }, true},
		"owned by root":           {func(int64) int64 { return 0 }, true},
		"owned by another user":   {func(actual int64) int64 { return actual + 1 }, false},
		"a sticky root of theirs": {func(actual int64) int64 { return actual + 1000 }, false},
	} {
		t.Run(name, func(t *testing.T) {
			root := sweepRoot(t)
			if err := os.Chmod(root, 0o777|os.ModeSticky); err != nil {
				t.Fatal(err)
			}
			rootInfo, err := os.Stat(root)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(root, "sluisctl-pg-old")
			agedDir(t, dir, 48*time.Hour)
			saved := fileOwner
			fileOwner = func(info os.FileInfo) (int64, bool) {
				uid, ok := saved(info)
				if os.SameFile(info, rootInfo) {
					return tc.owner(uid), ok
				}

				return uid, ok
			}
			t.Cleanup(func() { fileOwner = saved })

			sweepStalePrivateCopies(root, time.Now(), privateCopyMaxAge)

			if swept := !pathExists(dir); swept != tc.wantSwept {
				t.Errorf("swept = %v, want %v", swept, tc.wantSwept)
			}
		})
	}
}

// A running command holds a lock inside its directory for as long as it lives,
// so a session suspended past the age limit is not a leftover. Once it ends,
// or was killed, the lock is gone with it.
func TestSweepNeverTakesADirectoryARunningCommandHolds(t *testing.T) {
	root := sweepRoot(t)
	dir := filepath.Join(root, "sluisctl-pg-live")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	unlock := lockPrivateCopy(dir)
	old := time.Now().Add(-72 * time.Hour)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}

	sweepStalePrivateCopies(root, time.Now(), privateCopyMaxAge)
	if !pathExists(dir) {
		t.Fatal("the sweep removed a directory whose lock is held")
	}
	unlock()
	sweepStalePrivateCopies(root, time.Now(), privateCopyMaxAge)
	if pathExists(dir) {
		t.Error("a directory whose lock was released was left")
	}
}

// A lock file that is a link, or not a regular file, is not looked through: the
// directory is left alone. One with no lock file at all (an older release's) is
// swept by age like any other.
func TestSweepDoesNotFollowOrTrustTheLockFile(t *testing.T) {
	root := sweepRoot(t)
	outside := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	agedDir(t, filepath.Join(root, "sluisctl-pg-linked"), 0)
	if err := os.Symlink(outside, filepath.Join(root, "sluisctl-pg-linked", privateCopyLock)); err != nil {
		t.Fatal(err)
	}
	agedDir(t, filepath.Join(root, "sluisctl-pg-fifo"), 0)
	if err := unix.Mkfifo(filepath.Join(root, "sluisctl-pg-fifo", privateCopyLock), 0o600); err != nil {
		t.Fatal(err)
	}
	agedDir(t, filepath.Join(root, "sluisctl-pg-nolock"), 0)
	old := time.Now().Add(-72 * time.Hour)
	for _, name := range []string{"sluisctl-pg-linked", "sluisctl-pg-fifo", "sluisctl-pg-nolock"} {
		if err := os.Chtimes(filepath.Join(root, name), old, old); err != nil {
			t.Fatal(err)
		}
	}

	sweepStalePrivateCopies(root, time.Now(), privateCopyMaxAge)

	for _, kept := range []string{"sluisctl-pg-linked", "sluisctl-pg-fifo"} {
		if !pathExists(filepath.Join(root, kept)) {
			t.Errorf("%s was removed", kept)
		}
	}
	if pathExists(filepath.Join(root, "sluisctl-pg-nolock")) {
		t.Error("a leftover with no lock file was kept")
	}
	if !pathExists(outside) {
		t.Error("the link's target was touched")
	}
}

// privateLeaf's directory is locked for the run and goes with its cleanup.
func TestThePrivateCopyIsLockedWhileTheRunLasts(t *testing.T) {
	t.Setenv("TMPDIR", sweepRoot(t))
	base, cleanup, err := privateLeaf(leaf{Certificate: "cert", Key: "key"})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(base)
	if release, free := claimPrivateCopy(dir); free {
		release()
		t.Error("the run's directory is not locked")
	}
	cleanup()
	if pathExists(dir) {
		t.Error("the directory outlived its cleanup")
	}
}

// `pg` and `psql` sweep before they make their own copy.
func TestPsqlSweepsOldPrivateCopiesBeforeItStarts(t *testing.T) {
	newFakeClient(t, "psql")
	testRunChild(t)
	bao := newFakeOpenBAO(t)
	issuer := newFakeIssuer(t)
	signedInHome(t, issuer)
	t.Setenv(envProfile, "")
	tmp := sweepRoot(t)
	t.Setenv("TMPDIR", tmp)
	agedDir(t, filepath.Join(tmp, "sluisctl-pg-left-by-a-kill"), 48*time.Hour)

	if _, err := captureStdoutErr(t, func() error {
		return run([]string{"psql", "--issuer", issuer, "--address", bao.URL, "-ns", "staging"})
	}); err != nil {
		t.Fatal(err)
	}
	if pathExists(filepath.Join(tmp, "sluisctl-pg-left-by-a-kill")) {
		t.Error("the old copy was not swept")
	}
}
