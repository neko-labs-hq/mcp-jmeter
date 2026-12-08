package main

import (
	"testing"
	"time"

	"github.com/neko-labs-hq/mcp-jmeter/internal/distributed"
)

// TestExpireLeasesTickStoreError verifies that on a store error, the tick logs
// the error and does NOT increment the lease_expired metric (the metric only
// counts actually processed jobs).
func TestExpireLeasesTickStoreError(t *testing.T) {
	s, err := distributed.OpenSQLiteStore(":memory:", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	metrics := distributed.NewMetrics()
	expireLeasesTick(s, metrics, time.Now())
	if got := metrics.LeaseExpiredTotal(); got != 0 {
		t.Fatalf("lease_expired_total=%d sau lỗi store, want 0", got)
	}
}

// TestExpireLeasesTickCountsProcessed verifies that a successful tick counts processed jobs accurately.
func TestExpireLeasesTickCountsProcessed(t *testing.T) {
	s, err := distributed.OpenSQLiteStore(":memory:", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	if _, err := s.RegisterWorker(distributed.RegisterWorkerRequest{
		ID: "w1", Capabilities: distributed.WorkerCapabilities{Slots: 1},
	}, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Submit(distributed.SubmitJobRequest{
		Spec: distributed.JobSpec{JMXArtifact: distributed.ArtifactRef{Key: "plan.jmx"}},
	}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimNext("w1", now); err != nil {
		t.Fatal(err)
	}

	metrics := distributed.NewMetrics()
	expireLeasesTick(s, metrics, now.Add(2*time.Minute))
	if got := metrics.LeaseExpiredTotal(); got != 1 {
		t.Fatalf("lease_expired_total=%d, want 1", got)
	}
}
