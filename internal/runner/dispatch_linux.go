//go:build linux

package runner

import "context"

// runJmeterCommandContext runs via a process-group guardian on Linux with
// PR_SET_PDEATHSIG so descendant JVMs are killed if the parent receives SIGKILL.
func runJmeterCommandContext(ctx context.Context, argv []string, env []string, timeoutSec int, cwd string) (string, string, int, bool, error) {
	return runJmeterCommandLinuxContext(ctx, argv, env, timeoutSec, cwd)
}
