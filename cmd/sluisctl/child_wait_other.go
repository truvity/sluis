//go:build !unix

package main

// sharesTerminalForeground is false where there are no process groups to
// compare: every interrupt is passed on.
func sharesTerminalForeground(int) bool { return false }
