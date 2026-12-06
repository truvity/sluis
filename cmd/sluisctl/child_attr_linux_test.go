//go:build linux

package main

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestTheChildIsToldToEndWhenSluisctlDoes(t *testing.T) {
	cmd := exec.Command("true")
	setChildAttrs(cmd)
	if cmd.SysProcAttr == nil || cmd.SysProcAttr.Pdeathsig != syscall.SIGTERM {
		t.Fatalf("SysProcAttr = %+v, want Pdeathsig SIGTERM", cmd.SysProcAttr)
	}
}

// gone is whether the process is not running: no longer there, or a zombie
// waiting to be reaped by whatever adopted it.
func gone(pid int) bool {
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return true
	}
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	fields := raw[strings.LastIndexByte(string(raw), ')')+2:]

	return len(fields) > 0 && fields[0] == 'Z'
}

// The real thing: a sluisctl that is killed outright does not leave the child
// running.
func TestAKilledSluisctlDoesNotOrphanItsChild(t *testing.T) {
	parent := exec.Command(os.Args[0], "-test.run=^TestChildHelperProcess$")
	parent.Env = helperEnv("orphan")
	out, err := parent.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = parent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = parent.Process.Kill(); _, _ = parent.Process.Wait() })

	var pid int
	lines := bufio.NewScanner(out)
	for lines.Scan() {
		if rest, ok := strings.CutPrefix(lines.Text(), "pid "); ok {
			pid, _ = strconv.Atoi(rest)
			break
		}
	}
	if pid == 0 {
		t.Fatal("the child never said its pid")
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	if err = parent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_, _ = parent.Process.Wait()
	for deadline := time.Now().Add(10 * time.Second); !gone(pid); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the child (pid %d) outlived sluisctl", pid)
		}
	}
}
