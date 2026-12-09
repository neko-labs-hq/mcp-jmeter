// Package policy enforces directory sandboxing and host allow-listing.
//
// All paths must remain within JMETER_MCP_WORKDIR (default ./jmeter_workspace).
// The host allow-list is active only when JMETER_MCP_ALLOWED_HOSTS is set.
package policy

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Workdir returns the resolved working directory, creating it if missing.
func Workdir() (string, error) {
	raw := os.Getenv("JMETER_MCP_WORKDIR")
	if raw == "" {
		raw = "./jmeter_workspace"
	}
	p, err := filepath.Abs(raw)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(p, 0o700); err != nil {
		return "", err
	}
	// Resolve symlinks/junctions after ensuring the directory exists so short
	// paths (for example Windows 8.3 names) and parent links resolve consistently.
	if resolved, err := evalSymlinksAndJunctions(p); err == nil {
		p = resolved
	}
	return p, nil
}

// RunAllowed returns false when JMETER_MCP_ALLOW_RUN is "0", "false", or "no".
func RunAllowed() bool {
	v := strings.TrimSpace(os.Getenv("JMETER_MCP_ALLOW_RUN"))
	if v == "" {
		return true
	}
	l := strings.ToLower(v)
	return l != "0" && l != "false" && l != "no"
}

// Safe constrains path to workdir, rejecting ".." traversal and external absolute paths.
func Safe(path string, mustExist bool) (string, error) {
	root, err := Workdir()
	if err != nil {
		return "", err
	}
	p := path
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	// EvalSymlinks only works when the full path exists; if the leaf does not
	// exist yet, walk up to the nearest existing ancestor to block symlink
	// sandbox escapes at intermediate levels.
	resolved, err := resolveWithinRoot(abs)
	if err != nil {
		return "", fmt.Errorf("Không thể kiểm tra đường dẫn %s: %w", abs, err)
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("Đường dẫn %s nằm ngoài thư mục làm việc %s. "+
			"Đổi JMETER_MCP_WORKDIR nếu bạn thật sự cần chỗ khác.", resolved, root)
	}
	if mustExist {
		if _, err := os.Stat(resolved); err != nil {
			return "", fmt.Errorf("Không tìm thấy: %s", resolved)
		}
	}
	return resolved, nil
}

// resolveWithinRoot walks up parent directories only when os.Lstat reports
// ErrNotExist; if an existing segment fails EvalSymlinks (e.g., dangling
// symlink), it fails closed instead of returning an unresolved path. On Windows,
// Go 1.23+ marks NTFS junctions as fs.ModeIrregular rather than fs.ModeSymlink,
// causing EvalSymlinks to skip them, so this helper reads os.Readlink directly.
func resolveWithinRoot(abs string) (string, error) {
	cur := abs
	var tail []string
	for {
		if r, err := evalSymlinksAndJunctions(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				r = filepath.Join(r, tail[i])
			}
			return r, nil
		} else {
			_, lerr := os.Lstat(cur)
			if lerr == nil {
				return "", err
			}
			if !os.IsNotExist(lerr) {
				return "", lerr
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("không tìm thấy thư mục gốc tồn tại cho %s", abs)
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func evalSymlinksAndJunctions(p string) (string, error) {
	cur := p
	for step := 0; step < 40; step++ {
		r, err := filepath.EvalSymlinks(cur)
		if err != nil {
			return "", err
		}
		next, expanded, err := expandFirstIrregular(r)
		if err != nil {
			return "", err
		}
		if !expanded {
			return r, nil
		}
		cur = next
	}
	return "", fmt.Errorf("quá nhiều tầng symlink/junction khi kiểm tra %s", p)
}

func expandFirstIrregular(p string) (string, bool, error) {
	vol := filepath.VolumeName(p)
	rest := p[len(vol):]
	prefix := vol
	if strings.HasPrefix(rest, string(os.PathSeparator)) {
		prefix += string(os.PathSeparator)
		rest = rest[1:]
	}
	if rest == "" {
		return p, false, nil
	}
	parts := strings.Split(rest, string(os.PathSeparator))
	for i, part := range parts {
		if part == "" || part == "." {
			continue
		}
		prefix = filepath.Join(prefix, part)
		fi, err := os.Lstat(prefix)
		if err != nil {
			return "", false, err
		}
		if fi.Mode()&os.ModeIrregular != 0 {
			target, rerr := os.Readlink(prefix)
			if rerr != nil {
				return "", false, fmt.Errorf("reparse point %s không đọc được: %w", prefix, rerr)
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(prefix), target)
			}
			if i+1 < len(parts) {
				target = filepath.Join(append([]string{target}, parts[i+1:]...)...)
			}
			return filepath.Clean(target), true, nil
		}
	}
	return p, false, nil
}

// envInt64 reads a positive integer limit from env; 0 means unset (unlimited).
// Negative or unparseable values are treated as unset because caps are opt-in.
func envInt64(name string) int64 {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v <= 0 {
		return 0
	}
	return v
}

// MaxThreads returns JMETER_MCP_MAX_THREADS, capping peak configurable threads
// in create_test_plan (0 = unlimited).
func MaxThreads() int64 { return envInt64("JMETER_MCP_MAX_THREADS") }

// MaxDurationSec returns JMETER_MCP_MAX_DURATION_SEC, capping known test
// duration (scheduler duration or casutg ramp+hold). Infinite plans (loops=-1
// without duration) are blocked when set (0 = unlimited).
func MaxDurationSec() int64 { return envInt64("JMETER_MCP_MAX_DURATION_SEC") }

// MaxConcurrentRuns returns JMETER_MCP_MAX_CONCURRENT_RUNS, an MCP-side
// admission cap for run_test/validate_test_plan/build_html_report. This is an
// opt-in fast-fail layer (unset/invalid -> 0 disables it); the actual JVM
// concurrency limit is always enforced by internal/runner (default 2, queued),
// which also reads this env var when valid.
func MaxConcurrentRuns() int { return int(envInt64("JMETER_MCP_MAX_CONCURRENT_RUNS")) }

// AllowedHosts returns the permitted host list, or nil if the env var is unset.
func AllowedHosts() []string {
	raw := strings.TrimSpace(os.Getenv("JMETER_MCP_ALLOWED_HOSTS"))
	if raw == "" {
		return nil
	}
	var out []string
	for _, h := range strings.Split(raw, ",") {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			out = append(out, h)
		}
	}
	return out
}

// CheckHost rejects load generation against hosts outside the allow-list.
func CheckHost(host string) error {
	allowed := AllowedHosts()
	if allowed == nil {
		return nil
	}
	h := strings.ToLower(strings.TrimSpace(host))
	for _, entry := range allowed {
		if h == entry || (strings.HasPrefix(entry, ".") && strings.HasSuffix(h, entry)) {
			return nil
		}
	}
	return fmt.Errorf(
		"Host %q không nằm trong JMETER_MCP_ALLOWED_HOSTS (%s). "+
			"Đổ tải vào hệ thống không thuộc quyền kiểm soát của bạn là tấn công DoS.",
		host, strings.Join(allowed, ", "))
}
