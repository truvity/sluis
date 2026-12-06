//go:build !unix

package main

import "io/fs"

// ownedByCurrentUser is false where ownership is not readable from the file's
// mode data, so nothing there is swept.
func ownedByCurrentUser(fs.FileInfo) bool { return false }

// trustedRootOwner is false where ownership is not readable: nothing is swept.
func trustedRootOwner(fs.FileInfo) bool { return false }
