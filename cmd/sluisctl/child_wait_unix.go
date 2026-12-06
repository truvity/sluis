//go:build unix

package main

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// sharesTerminalForeground says whether the controlling terminal's foreground
// process group is this process's and the child (pid) is in it, which is when a
// Ctrl-C has been delivered to the child by the terminal itself. With no
// controlling terminal, or any doubt, it is false: the signal is then passed on.
func sharesTerminalForeground(child int) bool {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return false
	}
	defer func() { _ = tty.Close() }()
	foreground, err := unix.IoctlGetInt(int(tty.Fd()), unix.TIOCGPGRP)
	if err != nil {
		return false
	}
	mine := unix.Getpgrp()
	theirs, err := unix.Getpgid(child)

	return err == nil && foreground == mine && theirs == mine
}
