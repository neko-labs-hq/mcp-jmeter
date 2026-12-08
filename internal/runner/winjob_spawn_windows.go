//go:build windows

package runner

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// winjob_spawn_windows.go spawns processes directly inside a Job Object via
// PROC_THREAD_ATTRIBUTE_JOB_LIST (CreateProcessW + attribute list) instead of
// calling exec.Cmd and assigning the job afterward.
//
// Assigning a job after Start() leaves a race window where killing the parent
// before AssignProcessToJobObject leaves an unprotected child process. Using
// PROC_THREAD_ATTRIBUTE_JOB_LIST places the process in the job atomically at
// creation with no suspended state, orphan window, or thread snapshot/resume.
// Any setup failure rejects execution before a process is created.
//
// With KILL_ON_JOB_CLOSE, the child and all descendants automatically assigned
// to the job survive only while the parent holds the job handle; if the parent
// dies for any reason, Windows terminates the entire tree.

// procThreadAttributeJobList is ProcThreadAttributeValue(13, FALSE, TRUE, FALSE),
// which golang.org/x/sys/windows does not export.
const procThreadAttributeJobList = 0x0002000D

type winExit struct {
	code    uint32
	waitErr error
}

// winChildProc represents a child process created directly inside a Job Object.
type winChildProc struct {
	pid  uint32
	proc windows.Handle
	done chan winExit
}

// win* wraps Win32 syscalls so fault-injection tests can fail individual steps.
var (
	winCreateJobObject  = windows.CreateJobObject
	winSetInfoJobObject = windows.SetInformationJobObject
	winCloseHandle      = windows.CloseHandle
	winNewAttrList      = windows.NewProcThreadAttributeList
	winAttrUpdate       = func(al *windows.ProcThreadAttributeListContainer, attr uintptr, val unsafe.Pointer, size uintptr) error {
		return al.Update(attr, val, size)
	}
	winAttrDelete          = func(al *windows.ProcThreadAttributeListContainer) { al.Delete() }
	winCreateProcess       = windows.CreateProcess
	winWaitForSingleObject = windows.WaitForSingleObject
	winGetExitCodeProcess  = windows.GetExitCodeProcess
	winSetHandleInfo       = windows.SetHandleInformation
	winUTF16PtrFromString  = windows.UTF16PtrFromString
	winComposeCmdLine      = windows.ComposeCommandLine
	winLookPath            = exec.LookPath
	winGetSystemDirectory  = windows.GetSystemDirectory
)

// runJmeterCommandWinContext is the Windows implementation of runJmeterCommandContext,
// returning (stdout, stderr, rc, timedOut, err) with raw process exit code in rc.
func runJmeterCommandWinContext(ctx context.Context, argv []string, env []string, timeoutSec int, cwd string) (string, string, int, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	stdoutBuf, stderrBuf := &lockedBuffer{}, &lockedBuffer{}

	child, release, err := spawnWinJobChild(argv, env, cwd, stdoutBuf, stderrBuf)
	if err != nil {
		return "", "", -1, false, err
	}
	defer release()

	timeout := time.Duration(timeoutSec) * time.Second
	select {
	case ex := <-child.done:
		if ex.waitErr != nil {
			return stdoutBuf.String(), stderrBuf.String(), -1, false,
				fmt.Errorf("wait process: %w", ex.waitErr)
		}
		return stdoutBuf.String(), stderrBuf.String(), int(ex.code), false, nil
	case <-time.After(timeout):
		killWinTree(child.pid)
		select {
		case <-child.done:
		case <-time.After(10 * time.Second):
		}
		return stdoutBuf.String(), stderrBuf.String(), -1, true, nil
	case <-ctx.Done():
		killWinTree(child.pid)
		select {
		case <-child.done:
		case <-time.After(10 * time.Second):
		}
		return stdoutBuf.String(), stderrBuf.String(), -1, true, ctx.Err()
	}
}

// spawnWinJobChild creates a child process inside a KILL_ON_JOB_CLOSE Job Object.
// The returned release function closes the job and process handles after exit.
// Any error before CreateProcess guarantees no process was created.
func spawnWinJobChild(argv []string, env []string, cwd string, stdoutW, stderrW io.Writer) (*winChildProc, func(), error) {
	noop := func() {}
	if len(argv) == 0 || argv[0] == "" {
		return nil, noop, fmt.Errorf("argv rỗng")
	}

	// 1) Create the KILL_ON_JOB_CLOSE Job Object before creating the process.
	job, err := winCreateJobObject(nil, nil)
	if err != nil {
		return nil, noop, fmt.Errorf("CreateJobObject: %w", err)
	}
	failJob := func(err error) (*winChildProc, func(), error) {
		_ = winCloseHandle(job)
		return nil, noop, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	ret, err := winSetInfoJobObject(job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if err != nil {
		return failJob(fmt.Errorf("SetInformationJobObject: %w", err))
	}
	if ret == 0 {
		return failJob(fmt.Errorf("SetInformationJobObject: ret=0"))
	}

	// 2) Create stdout/stderr pipes and NUL stdin. Read ends are not inheritable;
	// only write ends and NUL appear in HANDLE_LIST so the child does not inherit
	// read ends and io.Copy sees EOF once the entire process tree exits.
	outR, outW, err := os.Pipe()
	if err != nil {
		return failJob(fmt.Errorf("pipe stdout: %w", err))
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		return failJob(fmt.Errorf("pipe stderr: %w", err))
	}
	nul, err := os.OpenFile(os.DevNull, os.O_RDONLY, 0)
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		_ = errR.Close()
		_ = errW.Close()
		return failJob(fmt.Errorf("mở NUL: %w", err))
	}
	cleanupPipes := func() {
		_ = outR.Close()
		_ = outW.Close()
		_ = errR.Close()
		_ = errW.Close()
		_ = nul.Close()
	}
	for _, h := range []uintptr{outW.Fd(), errW.Fd(), nul.Fd()} {
		if err := winSetHandleInfo(windows.Handle(h), windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
			cleanupPipes()
			return failJob(fmt.Errorf("SetHandleInformation: %w", err))
		}
	}

	// 3) Build attribute list: JOB_LIST (spawn already inside job) and
	// HANDLE_LIST (inherit only the three standard handles).
	al, err := winNewAttrList(2)
	if err != nil {
		cleanupPipes()
		return failJob(fmt.Errorf("NewProcThreadAttributeList: %w", err))
	}
	defer winAttrDelete(al)
	jobH := job
	if err := winAttrUpdate(al, procThreadAttributeJobList,
		unsafe.Pointer(&jobH), unsafe.Sizeof(jobH)); err != nil {
		cleanupPipes()
		return failJob(fmt.Errorf("Update JOB_LIST: %w", err))
	}
	stdHandles := []windows.Handle{
		windows.Handle(nul.Fd()),
		windows.Handle(outW.Fd()),
		windows.Handle(errW.Fd()),
	}
	if err := winAttrUpdate(al, windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST,
		unsafe.Pointer(&stdHandles[0]),
		uintptr(len(stdHandles))*unsafe.Sizeof(stdHandles[0])); err != nil {
		cleanupPipes()
		return failJob(fmt.Errorf("Update HANDLE_LIST: %w", err))
	}

	// 4) Command line + env block + cwd.
	appName, cmdLine, err := winResolveArgv(argv)
	if err != nil {
		cleanupPipes()
		return failJob(fmt.Errorf("resolve argv: %w", err))
	}
	envBlock, err := winEnvBlock(env)
	if err != nil {
		cleanupPipes()
		return failJob(fmt.Errorf("env block: %w", err))
	}
	var appNameP, cmdLineP, dirP, envP *uint16
	if appNameP, err = winUTF16PtrFromString(appName); err != nil {
		cleanupPipes()
		return failJob(fmt.Errorf("utf16 appName: %w", err))
	}
	if cmdLineP, err = winUTF16PtrFromString(cmdLine); err != nil {
		cleanupPipes()
		return failJob(fmt.Errorf("utf16 cmdLine: %w", err))
	}
	if cwd != "" {
		if dirP, err = winUTF16PtrFromString(cwd); err != nil {
			cleanupPipes()
			return failJob(fmt.Errorf("utf16 cwd: %w", err))
		}
	}
	if len(envBlock) > 0 {
		// Env block contains embedded NULs, so UTF16PtrFromString cannot be used;
		// encode UTF-16 manually (utf16.Encode handles surrogate pairs).
		u16 := utf16.Encode([]rune(envBlock))
		u16 = append(u16, 0)
		envP = &u16[0]
	}

	// 5) Call CreateProcessW with EXTENDED_STARTUPINFO_PRESENT so the process
	// starts immediately inside the job with no suspended state or race window.
	si := &windows.StartupInfoEx{
		StartupInfo: windows.StartupInfo{
			Cb:        uint32(unsafe.Sizeof(windows.StartupInfoEx{})),
			Flags:     windows.STARTF_USESTDHANDLES,
			StdInput:  windows.Handle(nul.Fd()),
			StdOutput: windows.Handle(outW.Fd()),
			StdErr:    windows.Handle(errW.Fd()),
		},
		ProcThreadAttributeList: al.List(),
	}
	pi := &windows.ProcessInformation{}
	var createFlags uint32 = windows.CREATE_UNICODE_ENVIRONMENT |
		windows.EXTENDED_STARTUPINFO_PRESENT |
		windows.CREATE_NEW_PROCESS_GROUP
	if err := winCreateProcess(appNameP, cmdLineP, nil, nil, true,
		createFlags, envP, dirP, &si.StartupInfo, pi); err != nil {
		cleanupPipes()
		return failJob(fmt.Errorf("CreateProcess %s: %w", appName, err))
	}

	// Process is created and inside the job: close parent's write ends so
	// io.Copy reaches EOF once all descendants exit.
	_ = outW.Close()
	_ = errW.Close()
	_ = nul.Close()
	_ = winCloseHandle(pi.Thread) // thread handle unneeded; process runs independently

	pid, err := windows.GetProcessId(pi.Process)
	if err != nil {
		_ = winCloseHandle(pi.Process)
		_ = winCloseHandle(pi.Thread)
		cleanupPipes()
		return failJob(fmt.Errorf("GetProcessId: %w", err))
	}
	childProc := &winChildProc{
		pid:  pid,
		proc: pi.Process,
		done: make(chan winExit, 1),
	}
	releaseFn := func() {
		_ = winCloseHandle(job)
		_ = winCloseHandle(pi.Process)
		_ = outR.Close()
		_ = errR.Close()
	}

	// 6) Wait and drain pipes; io.Copy finishes only after every process in the
	// tree closes its inherited write handle.
	go func() {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _, _ = io.Copy(stdoutW, outR) }()
		go func() { defer wg.Done(); _, _ = io.Copy(stderrW, errR) }()
		event, waitErr := winWaitForSingleObject(pi.Process, windows.INFINITE)
		var code uint32
		if waitErr == nil && event == windows.WAIT_OBJECT_0 {
			_ = winGetExitCodeProcess(pi.Process, &code)
		} else if waitErr == nil {
			waitErr = fmt.Errorf("WaitForSingleObject event=%d", event)
		}
		wg.Wait()
		childProc.done <- winExit{code: code, waitErr: waitErr}
	}()

	return childProc, releaseFn, nil
}

// winResolveArgv resolves appName and builds the full command line for CreateProcessW.
// Like exec.Cmd, appName is resolved via LookPath when needed while argv[0] stays
// intact in ComposeCommandLine(argv).
//
// Batch scripts (.bat/.cmd) are wrapped in `cmd.exe /d /s /c "<original cmdline>"`
// (/d skips AutoRun, /s preserves inner quotes); the Job Object covers the full
// cmd.exe -> jmeter.bat -> java.exe tree.
func winResolveArgv(argv []string) (appName, cmdLine string, err error) {
	appName = argv[0]
	if !filepath.IsAbs(appName) && !strings.ContainsAny(appName, `/\`) {
		if lp, lerr := winLookPath(appName); lerr == nil {
			appName = lp
		}
	}
	ext := strings.ToLower(filepath.Ext(appName))
	if ext == ".bat" || ext == ".cmd" {
		comspec := winComSpec()
		inner := winComposeCmdLine(argv)
		return comspec, comspec + ` /d /s /c "` + inner + `"`, nil
	}
	cmdLine = winComposeCmdLine(argv)
	return appName, cmdLine, nil
}

// winEnvBlock formats a sorted, NUL-delimited, double-NUL-terminated environment
// block; env=nil inherits os.Environ() like exec.Cmd.
func winEnvBlock(env []string) (string, error) {
	list := env
	if list == nil {
		list = os.Environ()
	}
	sorted := append([]string(nil), list...)
	sort.Strings(sorted)
	var sb strings.Builder
	for _, e := range sorted {
		sb.WriteString(e)
		sb.WriteByte(0)
	}
	sb.WriteByte(0)
	return sb.String(), nil
}

// killWinTree runs taskkill /F /T on timeout or context cancellation (the Job Object
// handles parent death automatically).
func killWinTree(pid uint32) {
	killer := exec.Command("taskkill", "/F", "/T", "/PID", fmt.Sprint(pid))
	_ = killer.Run()
}

// winComSpec returns the full path to cmd.exe for batch wrapping.
func winComSpec() string {
	if cs := os.Getenv("COMSPEC"); cs != "" {
		return cs
	}
	if dir, err := winGetSystemDirectory(); err == nil {
		return filepath.Join(dir, "cmd.exe")
	}
	return `C:\Windows\System32\cmd.exe`
}
