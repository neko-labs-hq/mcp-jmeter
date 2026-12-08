package distributed

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
)

// Metrics is a lock-light counter set for the coordinator. It avoids pulling a
// metrics dependency for six counters; the /metrics endpoint renders
// Prometheus text exposition format directly.
type Metrics struct {
	submitted   atomic.Int64
	claimed     atomic.Int64
	heartbeats  atomic.Int64
	artifactsUp atomic.Int64
	artifactMB  atomic.Int64
	expired     atomic.Int64

	mu        sync.Mutex
	completed map[string]*atomic.Int64
}

// NewMetrics returns a zeroed Metrics.
func NewMetrics() *Metrics {
	return &Metrics{completed: map[string]*atomic.Int64{}}
}

// JobSubmitted counts accepted job submissions (not idempotent replays).
func (m *Metrics) JobSubmitted() { m.submitted.Add(1) }

// JobClaimed counts worker claims (each attempt counts once).
func (m *Metrics) JobClaimed() { m.claimed.Add(1) }

// JobCompleted counts terminal transitions by final status.
func (m *Metrics) JobCompleted(status string) {
	m.mu.Lock()
	c, ok := m.completed[status]
	if !ok {
		c = &atomic.Int64{}
		m.completed[status] = c
	}
	m.mu.Unlock()
	c.Add(1)
}

// Heartbeat counts worker heartbeats.
func (m *Metrics) Heartbeat() { m.heartbeats.Add(1) }

// ArtifactUploaded counts uploads and bytes.
func (m *Metrics) ArtifactUploaded(size int64) {
	m.artifactsUp.Add(1)
	m.artifactMB.Add(size)
}

// LeaseExpired counts jobs whose lease lapsed (requeue + expire).
func (m *Metrics) LeaseExpired(n int) { m.expired.Add(int64(n)) }

// LeaseExpiredTotal exposes the counter for tests and ops checks.
func (m *Metrics) LeaseExpiredTotal() int64 { return m.expired.Load() }

func (m *Metrics) writePrometheus(b *strings.Builder) {
	b.WriteString("# TYPE mcpjmeter_jobs_submitted_total counter\n")
	fmt.Fprintf(b, "mcpjmeter_jobs_submitted_total %d\n", m.submitted.Load())
	b.WriteString("# TYPE mcpjmeter_jobs_claimed_total counter\n")
	fmt.Fprintf(b, "mcpjmeter_jobs_claimed_total %d\n", m.claimed.Load())
	m.mu.Lock()
	keys := make([]string, 0, len(m.completed))
	for k := range m.completed {
		keys = append(keys, k)
	}
	m.mu.Unlock()
	b.WriteString("# TYPE mcpjmeter_jobs_completed_total counter\n")
	for _, k := range keys {
		m.mu.Lock()
		v := m.completed[k].Load()
		m.mu.Unlock()
		fmt.Fprintf(b, "mcpjmeter_jobs_completed_total{status=%q} %d\n", k, v)
	}
	b.WriteString("# TYPE mcpjmeter_heartbeats_total counter\n")
	fmt.Fprintf(b, "mcpjmeter_heartbeats_total %d\n", m.heartbeats.Load())
	b.WriteString("# TYPE mcpjmeter_lease_expired_total counter\n")
	fmt.Fprintf(b, "mcpjmeter_lease_expired_total %d\n", m.expired.Load())
	b.WriteString("# TYPE mcpjmeter_artifacts_uploaded_total counter\n")
	fmt.Fprintf(b, "mcpjmeter_artifacts_uploaded_total %d\n", m.artifactsUp.Load())
	b.WriteString("# TYPE mcpjmeter_artifacts_uploaded_bytes_total counter\n")
	fmt.Fprintf(b, "mcpjmeter_artifacts_uploaded_bytes_total %d\n", m.artifactMB.Load())
}
