//go:build linux

package main

import (
	"os/exec"
	"syscall"
)

// setChildAttrs asks the kernel to send the child SIGTERM when this process
// dies, however it dies. Without it a `kill -9` of sluisctl leaves psql running
// with its connection and the private copy of the certificate in place.
func setChildAttrs(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
}
