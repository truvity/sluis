package main

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
)

// shellSignalBase is what a shell adds to a signal's number for the exit status
// of a command that a signal killed.
const shellSignalBase = 128

// childSharesForeground is whether a terminal interrupt reached the child as
// well as this process: the controlling terminal's foreground process group is
// this process's, and the child is still in it. A variable so a test stands in
// for the terminal.
var childSharesForeground = sharesTerminalForeground

// waitChildProcess runs binary as a child with this process's standard streams
// and waits for it, returning its exit code as an exitCodeError. It is for a
// command that has something to clean up after the child ends (runChild
// replaces the process, so nothing after it runs).
//
// Signals. The child stays in this process's process group, so Ctrl-C at the
// terminal is delivered to both by the terminal, and forwarding it as well
// would interrupt the child twice. An interrupt is therefore passed on only
// when the child did not get it that way: when the terminal's foreground group
// is not the one both of us are in (a `kill -INT` of this pid alone, a
// background run, no terminal). A termination or hangup is always passed on:
// the terminal sends no SIGTERM, and a second hangup changes nothing for a
// child already going. The exit status is the child's, or 128 plus the signal
// number when a signal killed it, as a shell reports.
//
// On Linux the child is also asked to end when this process does, even if
// this one is killed outright: see setChildAttrs.
func waitChildProcess(binary string, args, env []string) error {
	cmd := exec.Command(binary, args...) //nolint:gosec // the caller's own arguments, unchanged
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, stdout, os.Stderr
	cmd.Env = env
	setChildAttrs(cmd)

	// A parent-death signal follows the thread that started the child, not the
	// process, so that thread is kept until the child is gone.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// Registered before the child starts, so a signal in between is not lost
	// to the default action.
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)

	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case sig := <-signals:
				if sig != os.Interrupt || !childSharesForeground(cmd.Process.Pid) {
					_ = cmd.Process.Signal(sig)
				}
			case <-done:
				return
			}
		}
	}()

	err := cmd.Wait()
	close(done)

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitCodeError{childExitCode(exitErr)}
	}

	return err
}

// childExitCode is the code to exit with for a child that ended unsuccessfully:
// its own, or 128 plus the signal that killed it.
func childExitCode(exitErr *exec.ExitError) int {
	if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return shellSignalBase + int(status.Signal())
	}
	if code := exitErr.ExitCode(); code >= 0 {
		return code
	}

	return 1
}
