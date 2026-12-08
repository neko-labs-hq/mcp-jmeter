//go:build !windows && !linux

package runner

import "context"

// runJmeterCommandContext uses the exec.Cmd + Setpgid/killTree path on non-Linux
// POSIX (macOS/BSD). Orphan containment is unsupported (see errOrphanGuardUnsupported).
func runJmeterCommandContext(ctx context.Context, argv []string, env []string, timeoutSec int, cwd string) (string, string, int, bool, error) {
	return runJmeterCommandExec(ctx, argv, env, timeoutSec, cwd)
}
