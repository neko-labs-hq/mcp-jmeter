//go:build windows

package runner

import (
	"os/exec"
	"strconv"
	"syscall"
)

// createNewProcessGroup — CREATE_NEW_PROCESS_GROUP (0x00000200).
const createNewProcessGroup = 0x00000200

// spawnProc is only referenced by the exec.Cmd path, which is bypassed on Windows
// in favor of runJmeterCommandWinContext (direct Job Object spawn). Kept so the
// fallback exec path remains compilable and valid if ever reused.
func spawnProc(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: createNewProcessGroup,
	}
}

// guardChild is a stub since the exec.Cmd path is not used on Windows (containment
// is handled via CreateProcess attribute list in winjob_spawn_windows.go). Calling
// the exec path on Windows would run without a job guard, which is why the Windows
// dispatch branch in runJmeterCommandContext must remain intact.
func guardChild(cmd *exec.Cmd) (func(), error) {
	return func() {}, nil
}

// killTree kills the entire process tree (cmd.exe launcher and child java JVM).
func killTree(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	if cmd.ProcessState != nil && cmd.ProcessState.Exited() {
		return
	}
	// taskkill /T terminates child processes; /F forces termination.
	killer := exec.Command("taskkill", "/F", "/T", "/PID", strconv.Itoa(cmd.Process.Pid))
	_ = killer.Run()
}
