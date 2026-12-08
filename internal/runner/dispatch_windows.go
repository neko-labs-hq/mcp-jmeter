//go:build windows

package runner

import "context"

// runJmeterCommandContext spawns Windows processes directly inside a Job Object via
// PROC_THREAD_ATTRIBUTE_JOB_LIST (winjob_spawn_windows.go): the created process is
// already in the job, eliminating both the running-before-assign race window and
// suspended orphans. Any containment error rejects execution before a process exists.
func runJmeterCommandContext(ctx context.Context, argv []string, env []string, timeoutSec int, cwd string) (string, string, int, bool, error) {
	return runJmeterCommandWinContext(ctx, argv, env, timeoutSec, cwd)
}
