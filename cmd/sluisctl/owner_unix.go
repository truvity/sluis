//go:build unix

package main

import (
	"io/fs"
	"os"
	"syscall"
)

// processUID is the user this process runs as; a variable so a test can play
// another user's entry.
var processUID = os.Getuid

// fileOwner is the user id that owns the file info describes; a variable so a
// test can give a directory another owner.
var fileOwner = func(info fs.FileInfo) (uid int64, ok bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}

	return int64(stat.Uid), true
}

// ownedByCurrentUser is whether info, from an Lstat, is owned by the user this
// process runs as.
func ownedByCurrentUser(info fs.FileInfo) bool {
	uid, ok := fileOwner(info)

	return ok && uid == int64(processUID())
}

// trustedRootOwner is whether the directory info describes belongs to the
// current user or to root. In a sticky directory owned by anyone else, that
// owner can rename entries, ours included.
func trustedRootOwner(info fs.FileInfo) bool {
	uid, ok := fileOwner(info)

	return ok && (uid == 0 || uid == int64(processUID()))
}
