//go:build unix

package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A re-run of the test binary stands in for psql. The mode says what it does:
//
//	signals  prints ready, then each INT or HUP it is sent; TERM kills it
//	kill9    kills itself with SIGKILL
//	term     kills itself with SIGTERM (default action)
//	exit7    exits with status 7
//	sleep    prints its pid and waits
//	orphan   runs waitChildProcess over a sleep child (the parent of the test)
const childHelperEnv = "SCTL_TEST_CHILD_HELPER"

func TestChildHelperProcess(t *testing.T) {
	mode := os.Getenv(childHelperEnv)
	if mode == "" {
		t.Skip("a helper for the tests that run a child")
	}
	switch mode {
	case "signals":
		got := make(chan os.Signal, 4)
		signal.Notify(got, os.Interrupt, syscall.SIGHUP)
		fmt.Println("ready")
		for sig := range got {
			fmt.Println("got", sig)
		}
	case "kill9":
		fmt.Println("ready")
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		select {}
	case "term":
		signal.Reset(syscall.SIGTERM)
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		select {}
	case "exit7":
		os.Exit(7)
	case "sleep":
		fmt.Println("pid", os.Getpid())
		select {}
	case "orphan":
		err := waitChildProcess(os.Args[0], []string{"-test.run=^TestChildHelperProcess$"}, append(os.Environ(), childHelperEnv+"=sleep"))
		fmt.Println("parent ended:", err)
	}
	os.Exit(0)
}

func helperEnv(mode string) []string {
	return append(os.Environ(), childHelperEnv+"="+mode)
}

// runWaitChild runs the helper in the given mode through waitChildProcess, in
// the background, with its standard output in a file the test reads as it
// grows. It returns that reader and the result of the wait.
func runWaitChild(t *testing.T, mode string) (read func() string, result <-chan error) {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "child-stdout"))
	if err != nil {
		t.Fatal(err)
	}
	saved := stdout
	stdout = file
	t.Cleanup(func() { stdout = saved; _ = file.Close() })

	done := make(chan error, 1)
	go func() {
		done <- waitChildProcess(os.Args[0], []string{"-test.run=^TestChildHelperProcess$"}, helperEnv(mode))
	}()
	read = func() string {
		raw, _ := os.ReadFile(file.Name())
		return string(raw)
	}

	return read, done
}

func waitForOutput(t *testing.T, read func() string, want string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(read(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("the child never printed %q; it printed %q", want, read())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitForResult(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("the wait did not end")
		return nil
	}
}

func exitCodeOf(t *testing.T, err error) int {
	t.Helper()
	var code exitCodeError
	if !errors.As(err, &code) {
		t.Fatalf("not an exit code: %v", err)
	}

	return code.code
}

// A child that a signal killed is reported the way a shell reports it, 128 plus
// the signal's number, and not as a plain 1.
func TestAChildKilledByASignalExitsWith128PlusTheSignal(t *testing.T) {
	for mode, want := range map[string]int{"kill9": 128 + 9, "term": 128 + 15, "exit7": 7} {
		t.Run(mode, func(t *testing.T) {
			_, result := runWaitChild(t, mode)
			if got := exitCodeOf(t, waitForResult(t, result)); got != want {
				t.Errorf("exit code = %d, want %d", got, want)
			}
		})
	}
}

// An interrupt or hangup sent to sluisctl's own pid reaches the child when the
// terminal did not already deliver it, and a termination does, after which the
// child's death by that signal is sluisctl's exit status too.
func TestSignalsSentToSluisctlAloneReachTheChild(t *testing.T) {
	saved := childSharesForeground
	childSharesForeground = func(int) bool { return false }
	t.Cleanup(func() { childSharesForeground = saved })

	read, result := runWaitChild(t, "signals")
	waitForOutput(t, read, "ready")
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, read, "got interrupt")
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, read, "got hangup")
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if got := exitCodeOf(t, waitForResult(t, result)); got != 128+int(syscall.SIGTERM) {
		t.Errorf("exit code after a forwarded termination = %d, want %d", got, 128+int(syscall.SIGTERM))
	}
}

// When the terminal's foreground group holds both, Ctrl-C reached the child
// already, so it is not sent a second time; a termination still is.
func TestAnInterruptTheTerminalDeliveredIsNotForwardedAgain(t *testing.T) {
	saved := childSharesForeground
	childSharesForeground = func(int) bool { return true }
	t.Cleanup(func() { childSharesForeground = saved })

	read, result := runWaitChild(t, "signals")
	waitForOutput(t, read, "ready")
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if strings.Contains(read(), "got") {
		t.Fatalf("the interrupt was forwarded: %q", read())
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, read, "got hangup")
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if got := exitCodeOf(t, waitForResult(t, result)); got != 128+int(syscall.SIGTERM) {
		t.Errorf("exit code = %d", got)
	}
	if strings.Contains(read(), "interrupt") {
		t.Errorf("the interrupt reached the child: %q", read())
	}
}

// With no controlling terminal there is no foreground group to share: the
// check says no, so an interrupt is passed on.
func TestWithoutATerminalNothingIsShared(t *testing.T) {
	if _, err := os.OpenFile("/dev/tty", os.O_RDWR, 0); err == nil {
		t.Skip("this run has a controlling terminal")
	}
	if sharesTerminalForeground(os.Getpid()) {
		t.Error("shared a terminal there is none of")
	}
}
