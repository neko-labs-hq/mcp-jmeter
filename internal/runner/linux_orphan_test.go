//go:build linux

package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestLinuxGuardianExitCodeAndArgvSafety(t *testing.T) {
	out, errOut, rc, timedOut, err := runJmeterCommandLinuxContext(
		context.Background(),
		[]string{"/bin/sh", "-c", `printf "%s|%s" "$1" "$2"; exit 42`, "_", "a b", "$HOME"},
		nil,
		10,
		"",
	)
	if err != nil {
		t.Fatalf("unexpected err: %v (stderr=%q)", err, errOut)
	}
	if timedOut {
		t.Fatal("unexpected timeout")
	}
	if rc != 42 {
		t.Fatalf("rc = %d, want 42", rc)
	}
	if out != "a b|$HOME" {
		t.Fatalf("stdout = %q, want %q", out, "a b|$HOME")
	}
}

func TestLinuxOrphanParentHelper(t *testing.T) {
	if os.Getenv("GO_WANT_LINUX_ORPHAN_PARENT") != "1" {
		return
	}
	pidFile := os.Getenv("ORPHAN_PID_FILE")
	if pidFile == "" {
		os.Exit(2)
	}
	_, _, _, _, err := runJmeterCommandLinuxContext(
		context.Background(),
		[]string{"/bin/sh", "-c", `sleep 60 & echo $! > "$1"; wait`, "_", pidFile},
		nil,
		60,
		"",
	)
	if err != nil {
		os.Exit(3)
	}
}

func waitForPIDFile(t *testing.T, pidFile string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(pidFile)
		if err == nil {
			s := strings.TrimSpace(string(raw))
			if s != "" {
				pid, perr := strconv.Atoi(s)
				if perr == nil && pid > 0 && syscall.Kill(pid, 0) == nil {
					return pid
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("grandchild PID did not appear/run in %s", pidFile)
	return 0
}

func assertPIDDead(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		err := syscall.Kill(pid, 0)
		if err == syscall.ESRCH {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("grandchild PID %d still alive after parent death/timeout", pid)
}

func TestLinuxOrphanContainmentKillsGrandchildOnParentSIGKILL(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	cmd := exec.Command(exe, "-test.run=^TestLinuxOrphanParentHelper$")
	cmd.Env = append(os.Environ(),
		"GO_WANT_LINUX_ORPHAN_PARENT=1",
		"ORPHAN_PID_FILE="+pidFile,
	)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	gpid := waitForPIDFile(t, pidFile)
	t.Cleanup(func() {
		if gpid > 0 {
			_ = syscall.Kill(gpid, syscall.SIGKILL)
		}
	})

	// Force-kill the parent worker directly with SIGKILL (no graceful cleanup).
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL parent: %v", err)
	}
	_ = cmd.Wait()

	assertPIDDead(t, gpid)
}

func TestLinuxTimeoutKillsGrandchild(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "timeout_grandchild.pid")
	done := make(chan struct{})
	var timedOut bool
	var runErr error
	go func() {
		_, _, _, timedOut, runErr = runJmeterCommandLinuxContext(
			context.Background(),
			[]string{"/bin/sh", "-c", `sleep 60 & echo $! > "$1"; wait`, "_", pidFile},
			nil,
			1,
			"",
		)
		close(done)
	}()

	gpid := waitForPIDFile(t, pidFile)
	t.Cleanup(func() {
		if gpid > 0 {
			_ = syscall.Kill(gpid, syscall.SIGKILL)
		}
	})

	<-done
	if runErr != nil {
		t.Fatalf("unexpected err: %v", runErr)
	}
	if !timedOut {
		t.Fatal("expected timedOut=true")
	}
	assertPIDDead(t, gpid)
}
