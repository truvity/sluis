package main

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
)

// waitChildProcess runs binary as a child with this process's standard streams
// and waits for it, returning its exit code as an exitCodeError. It is for a
// command that has something to clean up after the child ends (runChild
// replaces the process, so nothing after it runs).
//
// The terminal's own signals reach the child as well, since both are in its
// foreground process group, so an interrupt is left to the child and not
// forwarded twice; a termination or hangup aimed at this process alone is
// passed on.
func waitChildProcess(binary string, args, env []string) error {
	cmd := exec.Command(binary, args...) //nolint:gosec // the caller's own arguments, unchanged
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, stdout, os.Stderr
	cmd.Env = env

	if err := cmd.Start(); err != nil {
		return err
	}
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case sig := <-signals:
				if sig != os.Interrupt {
					_ = cmd.Process.Signal(sig)
				}
			case <-done:
				return
			}
		}
	}()

	err := cmd.Wait()
	close(done)
	signal.Stop(signals)

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code := exitErr.ExitCode()
		if code < 0 {
			code = 1
		}

		return exitCodeError{code}
	}

	return err
}
