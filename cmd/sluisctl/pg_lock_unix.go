//go:build unix

package main

import (
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// privateCopyLock is the file inside a private copy's directory that its
// running command holds a lock on.
const privateCopyLock = ".lock"

// lockPrivateCopy takes an exclusive, non-blocking lock on a file in dir and
// holds it until the returned function is called or the process ends, however
// it ends. A kernel lock follows the process, not a clock: a session suspended
// for days still holds it, and a killed run releases it. Failing to take it is
// not an error for the command: the copy is then only protected by its age.
func lockPrivateCopy(dir string) (unlock func()) {
	flags := os.O_RDWR | os.O_CREATE | os.O_EXCL | syscall.O_NOFOLLOW
	file, err := os.OpenFile(filepath.Join(dir, privateCopyLock), flags, 0o600) //nolint:gosec // a path this run just made
	if err != nil {
		return func() {}
	}
	if err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = file.Close()

		return func() {}
	}

	return func() { _ = file.Close() }
}

// claimPrivateCopy is whether no running command holds dir: it takes the lock
// itself, so none can begin to use the directory while it is removed, and
// release gives it up. A directory with no lock file (left by a release before
// there was one) is free; one whose lock file cannot be opened without
// following a link, is not a regular file of ours, or is held, is not.
func claimPrivateCopy(dir string) (release func(), free bool) {
	file, err := os.OpenFile(filepath.Join(dir, privateCopyLock), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // looked at, never written
	if err != nil {
		if os.IsNotExist(err) {
			return func() {}, true
		}

		return nil, false
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !ownedByCurrentUser(info) {
		_ = file.Close()

		return nil, false
	}
	if err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = file.Close()

		return nil, false
	}

	return func() { _ = file.Close() }, true
}
