//go:build !windows

package runner

import (
	"os/exec"
	"syscall"
)

// spawnProc starts a new process group so child java processes share the pgid.
func spawnProc(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killTree kills the entire process group.
func killTree(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	if cmd.ProcessState != nil && cmd.ProcessState.Exited() {
		return
	}
	pgid, err := syscall.Getpgid(cmd.Process.Pid)
	if err == nil {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	} else {
		_ = cmd.Process.Kill()
	}
}

// guardChild on non-Linux POSIX has no orphan containment and returns a sentinel
// error so callers log an explicit warning. Supporting orphan containment here
// requires a platform-specific mechanism (e.g. wrapper/cgroup) and kill tests.
func guardChild(cmd *exec.Cmd) (func(), error) {
	return func() {}, errOrphanGuardUnsupported
}
