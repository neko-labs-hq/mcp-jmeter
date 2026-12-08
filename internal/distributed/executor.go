package distributed

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/neko-labs-hq/mcp-jmeter/internal/jmxpolicy"
	"github.com/neko-labs-hq/mcp-jmeter/internal/runner"
)

// OpError classifies executor failures: Retryable means a transient backend or
// transport issue (job may succeed on another attempt); terminal means the
// artifact/spec itself is bad (checksum mismatch, oversize, missing object) and
// retrying would reproduce it.
type OpError struct {
	Op        string
	Retryable bool
	Err       error
}

func (e *OpError) Error() string { return fmt.Sprintf("%s: %v", e.Op, e.Err) }
func (e *OpError) Unwrap() error { return e.Err }

// IsRetryable reports whether err came from a retryable executor operation.
func IsRetryable(err error) bool {
	var oe *OpError
	return errors.As(err, &oe) && oe.Retryable
}

// JMeterExecutor downloads a job's JMX into an isolated workspace, invokes the
// existing single-node runner, and uploads only declared result artifacts.
// The artifact store is the trust boundary: no coordinator path is passed to
// JMeter directly. Artifact transfers inherit ctx (so cancellation stops a
// download/upload immediately) and also have their own deadline via
// HTTPArtifactStore.Timeout; the JMeter run is bounded by ctx +
// JobSpec.TimeoutSec.
type JMeterExecutor struct {
	Artifacts ArtifactStore
	WorkRoot  string
	JMeterBin string
	MaxBytes  int64
	// AllowUnsafe disables the JMX code-execution gate. Leave false for any
	// worker that accepts submissions from other tenants; the safe deployment
	// is a container with a read-only rootfs, dropped capabilities, and no
	// network access beyond the SUT/coordinator.
	AllowUnsafe bool
}

func (e *JMeterExecutor) Execute(ctx context.Context, job Job) ([]ArtifactRef, error) {
	if e.Artifacts == nil {
		return nil, fmt.Errorf("artifact store is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	root := e.WorkRoot
	if root == "" {
		root = os.TempDir()
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	workdir, err := os.MkdirTemp(root, "mcp-jmeter-job-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(workdir)

	in, ref, err := e.Artifacts.Open(ctx, job.Spec.JMXArtifact.Key)
	if err != nil {
		return nil, &OpError{Op: "artifact.open", Retryable: true, Err: err}
	}
	defer in.Close()
	maxBytes := e.MaxBytes
	if maxBytes <= 0 {
		maxBytes = 512 << 20
	}
	data, err := io.ReadAll(io.LimitReader(in, maxBytes+1))
	if err != nil {
		return nil, &OpError{Op: "artifact.read", Retryable: true, Err: err}
	}
	if int64(len(data)) > maxBytes {
		return nil, &OpError{Op: "artifact.read",
			Err: fmt.Errorf("JMX artifact exceeds %d bytes", maxBytes)}
	}
	if job.Spec.JMXArtifact.SHA256 != "" {
		if err := VerifyArtifact(job.Spec.JMXArtifact, bytes.NewReader(data)); err != nil {
			return nil, &OpError{Op: "artifact.verify", Err: err}
		}
	}
	jmxPath := filepath.Join(workdir, safeArtifactName(ref.Name, "plan.jmx"))
	jmxFile, err := os.OpenFile(jmxPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := jmxFile.Write(data); err != nil {
		jmxFile.Close()
		return nil, err
	}
	if err := jmxFile.Close(); err != nil {
		return nil, err
	}
	if !e.AllowUnsafe {
		violations, err := jmxpolicy.Scan(data, workdir)
		if err != nil {
			return nil, &OpError{Op: "jmx.policy", Err: err}
		}
		if len(violations) > 0 {
			return nil, &OpError{Op: "jmx.policy", Err: &jmxpolicy.Error{Violations: violations}}
		}
	}

	jtlPath := filepath.Join(workdir, safeArtifactName(job.Spec.JTLName, "run.jtl"))
	logPath := filepath.Join(workdir, "jmeter.log")
	reportDir := filepath.Join(workdir, "report")
	var heap *int64
	if job.Spec.HeapMB != nil {
		v := *job.Spec.HeapMB
		heap = &v
	}
	res, runErr := runner.RunTest(&runner.RunOptions{
		Context:     ctx,
		TestFile:    jmxPath,
		JtlPath:     &jtlPath,
		LogPath:     &logPath,
		ReportDir:   reportDirIf(job.Spec.GenerateHTMLReport, reportDir),
		Properties:  job.Spec.Properties,
		JmeterBin:   e.JMeterBin,
		TimeoutSec:  job.Spec.TimeoutSec,
		AllowedRoot: &workdir,
		HeapMb:      heap,
	})
	artifacts, uploadErr := e.uploadOutputs(ctx, job.ID, job.Generation, workdir, jtlPath, logPath, reportDir, e.MaxBytes)
	if runErr != nil {
		if uploadErr != nil {
			return artifacts, &OpError{Op: "jmeter+upload", Retryable: true,
				Err: fmt.Errorf("%v; upload outputs: %v", runErr, uploadErr)}
		}
		return artifacts, runErr
	}
	if uploadErr != nil {
		return artifacts, &OpError{Op: "artifact.upload", Retryable: true, Err: uploadErr}
	}
	if res == nil || res.Returncode != 0 || res.TimedOut {
		if res == nil {
			return artifacts, fmt.Errorf("JMeter returned no result")
		}
		return artifacts, fmt.Errorf("JMeter failed: returncode=%d timedOut=%t", res.Returncode, res.TimedOut)
	}
	return artifacts, nil
}

func reportDirIf(enabled bool, path string) *string {
	if !enabled {
		return nil
	}
	return &path
}

func safeArtifactName(name, fallback string) string {
	name = filepath.Base(filepath.FromSlash(name))
	if name == "." || name == "" || name == string(filepath.Separator) {
		return fallback
	}
	return name
}

func (e *JMeterExecutor) uploadOutputs(ctx context.Context, jobID string, generation int, workdir, jtlPath, logPath, reportDir string, maxBytes int64) ([]ArtifactRef, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if generation <= 0 {
		generation = 1
	}
	// Generation-scoped prefix: every claim gets a fresh namespace, so a
	// requeued job never collides with an earlier execution's immutable
	// artifacts even though its retry attempt resets to 1.
	prefix := fmt.Sprintf("jobs/%s/run-%d/", jobID, generation)
	paths := []struct {
		path string
		key  string
	}{
		{jtlPath, prefix + filepath.Base(jtlPath)},
		{logPath, prefix + "jmeter.log"},
	}
	if reportDir != "" {
		_ = filepath.WalkDir(reportDir, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry == nil || !entry.Type().IsRegular() {
				return nil
			}
			rel, relErr := filepath.Rel(workdir, path)
			if relErr != nil {
				return relErr
			}
			paths = append(paths, struct {
				path string
				key  string
			}{path, prefix + filepath.ToSlash(rel)})
			return nil
		})
	}
	refs := make([]ArtifactRef, 0, len(paths))
	for _, item := range paths {
		f, err := os.Open(item.path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return refs, err
		}
		if maxBytes > 0 {
			if st, statErr := f.Stat(); statErr == nil && st.Size() > maxBytes {
				f.Close()
				return refs, fmt.Errorf("output artifact %q exceeds %d bytes", item.key, maxBytes)
			}
		}
		ref, putErr := e.Artifacts.Put(ctx, item.key, f)
		f.Close()
		if putErr != nil {
			return refs, putErr
		}
		refs = append(refs, ref)
	}
	return refs, nil
}
