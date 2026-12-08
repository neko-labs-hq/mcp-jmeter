//go:build linux

package runner

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"syscall"
	"time"
)

// linuxGuardianScript wraps argv in a process-group guardian: when the parent dies
// (Pdeathsig -> SIGTERM/HUP/INT), the trap sends SIGKILL to the entire process
// group (kill -KILL 0), killing both the intermediate shell and descendant JVMs.
const linuxGuardianScript = `trap 'kill -KILL 0 2>/dev/null; exit 143' TERM HUP INT; "$@" & child=$!; wait "$child"; rc=$?; exit "$rc"`

func runJmeterCommandLinuxContext(ctx context.Context, argv []string, env []string, timeoutSec int, cwd string) (string, string, int, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(argv) == 0 {
		return "", "", -1, false, errors.New("argv rỗng")
	}

	args := append([]string{"-c", linuxGuardianScript, "mcp-jmeter-guardian"}, argv...)
	cmd := exec.Command("/bin/sh", args...)
	stdoutBuf, stderrBuf := &lockedBuffer{}, &lockedBuffer{}
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf
	cmd.Stdin = nil
	if env != nil {
		cmd.Env = env
	}
	if cwd != "" {
		cmd.Dir = cwd
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid:   true,
		Pdeathsig: syscall.SIGTERM,
	}

	// Pdeathsig is tied to the OS thread that called fork/clone; if that thread exits
	// before the child finishes, the kernel sends a spurious Pdeathsig. LockOSThread
	// pins a single OS thread from before Start() until Wait() completes.
	startCh := make(chan error, 1)
	doneCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := cmd.Start(); err != nil {
			startCh <- err
			return
		}
		startCh <- nil
		doneCh <- cmd.Wait()
	}()

	if err := <-startCh; err != nil {
		return "", "", -1, false, err
	}

	timeout := time.Duration(timeoutSec) * time.Second
	select {
	case err := <-doneCh:
		rc := 0
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				rc = ee.ExitCode()
			} else {
				return stdoutBuf.String(), stderrBuf.String(), -1, false, err
			}
		}
		return stdoutBuf.String(), stderrBuf.String(), rc, false, nil
	case <-time.After(timeout):
		killTree(cmd)
		select {
		case <-doneCh:
		case <-time.After(10 * time.Second):
		}
		return stdoutBuf.String(), stderrBuf.String(), -1, true, nil
	case <-ctx.Done():
		killTree(cmd)
		select {
		case <-doneCh:
		case <-time.After(10 * time.Second):
		}
		return stdoutBuf.String(), stderrBuf.String(), -1, true, ctx.Err()
	}
}
