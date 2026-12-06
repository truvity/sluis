package main

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// privateCopyPrefix names the per-run directories that hold a command's
	// own copy of the certificate pair (see privateLeaf).
	privateCopyPrefix = "sluisctl-pg-"
	// privateCopyMaxAge is how long one may sit untouched before a later run
	// removes it. A running command also holds a lock inside its directory (see
	// lockPrivateCopy), which the sweep honours, so a session that is suspended
	// or that outlives this age is never taken for a leftover.
	privateCopyMaxAge = 24 * time.Hour
)

// sweepStalePrivateCopies removes the private certificate copies a run left
// behind when it was killed before it could clean up: directories named
// sluisctl-pg-* directly under root that this user owns, that are real
// directories (never a symlink: Lstat, and nothing is followed), and whose
// modification time is more than maxAge before now, and whose lock no running
// command holds. Everything else, another user's entries included, is left
// alone. Best effort: a failure on one entry is passed over, and none is
// reported.
//
// A root that anyone can write to without the sticky bit is not swept at all:
// there another user could rename a directory of ours to a sluisctl-pg- name.
// Nor is one owned by a user other than this one or root, who could do the same.
func sweepStalePrivateCopies(root string, now time.Time, maxAge time.Duration) {
	if rootInfo, err := os.Stat(root); err != nil || unsafeSharedDir(rootInfo) || !trustedRootOwner(rootInfo) {
		return
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), privateCopyPrefix) {
			continue
		}
		path := filepath.Join(root, entry.Name())
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || !ownedByCurrentUser(info) || now.Sub(info.ModTime()) <= maxAge {
			continue
		}
		if release, free := claimPrivateCopy(path); free {
			_ = os.RemoveAll(path)
			release()
		}
	}
}

// unsafeSharedDir is whether info is a directory others can write to and
// rename entries of: writable by group or other, with no sticky bit.
func unsafeSharedDir(info os.FileInfo) bool {
	return info.Mode().Perm()&0o022 != 0 && info.Mode()&os.ModeSticky == 0
}
