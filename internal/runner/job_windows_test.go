//go:build windows

package runner

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Fault-injection tests for create-in-job containment: any setup step failure
// (job object -> attribute list -> std handles -> CreateProcess) must cause
// runJmeterCommandContext to reject execution — no process created outside the job,
// no suspended orphan, and no unprotected JVM.

func pingArgv() []string {
	// Clean process that runs ~29s if spawned — long enough to detect when
	// containment fails yet a process still runs.
	return []string{"ping.exe", "-n", "30", "127.0.0.1"}
}

func TestWinJobSpawnHappyPath(t *testing.T) {
	// CreateProcess + JOB_LIST: ping runs normally with rc=0.
	argv := []string{"ping.exe", "-n", "1", "127.0.0.1"}
	start := time.Now()
	out, _, rc, timedOut, err := runJmeterCommandContext(
		context.Background(), argv, nil, 30, "")
	if err != nil {
		t.Fatalf("run với containment thành công phải không lỗi: %v", err)
	}
	if timedOut || rc != 0 {
		t.Fatalf("rc=%d timedOut=%v, want 0/false", rc, timedOut)
	}
	if len(out) == 0 {
		t.Fatal("stdout rỗng — pipe capture không hoạt động")
	}
	t.Logf("happy path hoàn tất trong %s", time.Since(start).Round(time.Millisecond))
}

// TestWinJobSpawnJMeterBat exercises the real jmeter.bat launcher via
// CreateProcess+JOB_LIST: .bat files must be wrapped with cmd.exe /d /s /c,
// JMeter -v must print a version, and rc=0. This proves the Windows launcher
// works where ping.exe alone is insufficient.
func TestWinJobSpawnJMeterBat(t *testing.T) {
	exe, err := FindJmeter("")
	if err != nil {
		t.Skipf("không có JMeter: %v", err)
	}
	if !strings.HasSuffix(strings.ToLower(exe), ".bat") &&
		!strings.HasSuffix(strings.ToLower(exe), ".cmd") {
		t.Skipf("FindJmeter trả %s không phải batch — test wrap không áp dụng", exe)
	}
	out, _, rc, timedOut, err := runJmeterCommandContext(
		context.Background(), []string{exe, "-v"}, nil, 120, "")
	if err != nil {
		t.Fatalf("jmeter -v qua win-job spawn lỗi: %v\nstderr tail: %s",
			err, out[len(out)-min(500, len(out)):])
	}
	if timedOut || rc != 0 {
		t.Fatalf("jmeter -v rc=%d timedOut=%v", rc, timedOut)
	}
	// JMeter banner contains version in X.Y.Z format.
	if !regexp.MustCompile(`\d+\.\d+`).MatchString(out) {
		t.Fatalf("output jmeter -v không có version: %q", out[:min(300, len(out))])
	}
	t.Logf("jmeter -v ok: %s", strings.TrimSpace(strings.SplitN(out, "\n", 2)[0]))
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func TestWinJobSpawnFaultInjection(t *testing.T) {
	attrUpdateErr := func(attr uintptr) func(*testing.T) {
		return func(t *testing.T) {
			orig := winAttrUpdate
			winAttrUpdate = func(al *windows.ProcThreadAttributeListContainer, a uintptr, v unsafe.Pointer, s uintptr) error {
				if a == attr {
					return errors.New("injected attr update failure")
				}
				return orig(al, a, v, s)
			}
			t.Cleanup(func() { winAttrUpdate = orig })
		}
	}

	cases := []struct {
		name    string
		inject  func(t *testing.T)
		wantErr string
	}{
		{
			name: "CreateJobObject fails",
			inject: func(t *testing.T) {
				orig := winCreateJobObject
				winCreateJobObject = func(*windows.SecurityAttributes, *uint16) (windows.Handle, error) {
					return 0, errors.New("injected create job failure")
				}
				t.Cleanup(func() { winCreateJobObject = orig })
			},
			wantErr: "CreateJobObject",
		},
		{
			name: "SetInformationJobObject ret=0",
			inject: func(t *testing.T) {
				orig := winSetInfoJobObject
				winSetInfoJobObject = func(windows.Handle, uint32, uintptr, uint32) (int, error) {
					return 0, nil
				}
				t.Cleanup(func() { winSetInfoJobObject = orig })
			},
			wantErr: "SetInformationJobObject",
		},
		{
			name: "NewProcThreadAttributeList fails",
			inject: func(t *testing.T) {
				orig := winNewAttrList
				winNewAttrList = func(uint32) (*windows.ProcThreadAttributeListContainer, error) {
					return nil, errors.New("injected attrlist failure")
				}
				t.Cleanup(func() { winNewAttrList = orig })
			},
			wantErr: "NewProcThreadAttributeList",
		},
		{
			name:    "JOB_LIST update fails",
			inject:  attrUpdateErr(procThreadAttributeJobList),
			wantErr: "JOB_LIST",
		},
		{
			name:    "HANDLE_LIST update fails",
			inject:  attrUpdateErr(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST),
			wantErr: "HANDLE_LIST",
		},
		{
			name: "SetHandleInformation fails",
			inject: func(t *testing.T) {
				orig := winSetHandleInfo
				winSetHandleInfo = func(windows.Handle, uint32, uint32) error {
					return errors.New("injected sethandleinfo failure")
				}
				t.Cleanup(func() { winSetHandleInfo = orig })
			},
			wantErr: "SetHandleInformation",
		},
		{
			name: "CreateProcess fails",
			inject: func(t *testing.T) {
				orig := winCreateProcess
				winCreateProcess = func(*uint16, *uint16, *windows.SecurityAttributes, *windows.SecurityAttributes, bool, uint32, *uint16, *uint16, *windows.StartupInfo, *windows.ProcessInformation) error {
					return errors.New("injected createprocess failure")
				}
				t.Cleanup(func() { winCreateProcess = orig })
			},
			wantErr: "CreateProcess",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.inject(t)
			start := time.Now()
			_, _, _, _, err := runJmeterCommandContext(
				context.Background(), pingArgv(), nil, 60, "")
			elapsed := time.Since(start)
			if err == nil {
				t.Fatal("containment thất bại nhưng process vẫn chạy — có thể mồ côi")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("lỗi phải chứa %q, got: %v", tc.wantErr, err)
			}
			if elapsed > 15*time.Second {
				t.Fatalf("từ chối execution mất %s — process có thể bị treo", elapsed)
			}
			t.Logf("từ chối đúng sau %s: %v", elapsed.Round(time.Millisecond), err)
		})
	}
}
