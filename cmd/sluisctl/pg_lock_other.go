//go:build !unix

package main

// lockPrivateCopy does nothing where there is no flock; nothing is swept there.
func lockPrivateCopy(string) func() { return func() {} }

// claimPrivateCopy never frees a directory where there is no lock to look at.
func claimPrivateCopy(string) (func(), bool) { return nil, false }
