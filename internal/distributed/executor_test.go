package distributed

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExecutorRejectsUnsafeJMXBeforeStartingJMeter(t *testing.T) {
	store, err := NewFileArtifactStore(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	jmx := `<jmeterTestPlan version="1.2"><hashTree>` +
		`<JSR223Sampler testclass="JSR223Sampler"><stringProp name="script">Runtime.getRuntime().exec("id")</stringProp>` +
		`</JSR223Sampler></hashTree></jmeterTestPlan>`
	ref, err := store.Put(context.Background(), "inputs/tenant/plan.jmx", strings.NewReader(jmx))
	if err != nil {
		t.Fatal(err)
	}
	exec := &JMeterExecutor{Artifacts: store, WorkRoot: t.TempDir()}
	_, err = exec.Execute(context.Background(), Job{
		ID: "job-1", Attempt: 1,
		Spec: JobSpec{JMXArtifact: ref},
	})
	if err == nil {
		t.Fatal("unsafe JMX was accepted")
	}
	var opErr *OpError
	if !errors.As(err, &opErr) || opErr.Op != "jmx.policy" {
		t.Fatalf("err=%v, want jmx.policy OpError", err)
	}
	if IsRetryable(err) {
		t.Fatal("policy rejection must be terminal, not retryable")
	}
}

func TestExecutorOutputsAreGenerationScoped(t *testing.T) {
	store, err := NewFileArtifactStore(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	workdir := t.TempDir()
	jtl := filepath.Join(workdir, "run.jtl")
	logPath := filepath.Join(workdir, "jmeter.log")
	if err := os.WriteFile(jtl, []byte("jtl"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte("log"), 0o600); err != nil {
		t.Fatal(err)
	}
	exec := &JMeterExecutor{Artifacts: store}
	refs, err := exec.uploadOutputs(context.Background(), "job-9", 2, workdir, jtl, logPath, "", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, ref := range refs {
		keys = append(keys, ref.Key)
	}
	joined := strings.Join(keys, ",")
	if !strings.Contains(joined, "jobs/job-9/run-2/run.jtl") ||
		!strings.Contains(joined, "jobs/job-9/run-2/jmeter.log") {
		t.Fatalf("keys=%v", keys)
	}
	// A retry with the same content must not collide with generation 1.
	if _, err := exec.uploadOutputs(context.Background(), "job-9", 1, workdir, jtl, logPath, "", 1<<20); err != nil {
		t.Fatalf("generation 1 upload: %v", err)
	}
}
