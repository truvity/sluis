//go:build !linux

package main

import "os/exec"

// setChildAttrs does nothing where the kernel has no parent-death signal.
func setChildAttrs(*exec.Cmd) {}
