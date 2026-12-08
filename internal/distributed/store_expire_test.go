package distributed

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// store_expire_test.go verifies that SQLiteStore.ExpireLeases does not swallow
// DB errors and rolls back cleanly when a mid-batch UPDATE fails.

func expireFixture(t *testing.T, s *SQLiteStore, workers, jobs int, now time.Time) []string {
	t.Helper()
	if _, err := s.db.Exec(`DELETE FROM jobs`); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, jobs)
	for i := 0; i < workers; i++ {
		if _, err := s.RegisterWorker(RegisterWorkerRequest{
			ID:           string(rune('a' + i)),
			Capabilities: WorkerCapabilities{Slots: 1},
		}, now); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < jobs; i++ {
		job, _, err := s.Submit(SubmitJobRequest{
			Spec: JobSpec{JMXArtifact: ArtifactRef{Key: "plan.jmx"}},
		}, now.Add(time.Duration(i)*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.ClaimNext(string(rune('a'+i)), now.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, job.ID)
	}
	return ids
}

// TestSQLiteExpireLeasesBeginError verifies that a closed DB returns an error and count 0.
func TestSQLiteExpireLeasesBeginError(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "j.db"), time.Minute)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	n, err := s.ExpireLeases(time.Now())
	if err == nil {
		t.Fatal("ExpireLeases trên DB đã đóng phải trả lỗi")
	}
	if n != 0 {
		t.Fatalf("count=%d, want 0 khi lỗi", n)
	}
}

// TestSQLiteExpireLeasesMidUpdateRollsBack uses a trigger to abort a mid-batch
// UPDATE and verifies ExpireLeases returns an error, count 0, and rolls back
// all changes so no job state is modified.
func TestSQLiteExpireLeasesMidUpdateRollsBack(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "j.db"), time.Minute)
	defer s.Close()
	now := time.Now()
	ids := expireFixture(t, s, 3, 3, now)
	badID := ids[1]

	if _, err := s.db.Exec(`CREATE TRIGGER expire_inject_fail
		BEFORE UPDATE ON jobs WHEN NEW.id='` + badID + `'
		BEGIN SELECT RAISE(ABORT, 'injected expire failure'); END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	defer s.db.Exec(`DROP TRIGGER IF EXISTS expire_inject_fail`)

	// ORDER BY submitted_at,id: ids[0] is updated first (written into the tx,
	// then rolled back) and ids[1] is updated second where the trigger aborts.
	// This proves an earlier successful write is rolled back, not just a failure
	// on the first statement.
	expireAt := now.Add(2 * time.Minute)
	before := make(map[string]*Job, len(ids))
	for _, id := range ids {
		j, err := s.GetJob(id)
		if err != nil {
			t.Fatal(err)
		}
		before[id] = j
	}
	n, err := s.ExpireLeases(expireAt)
	if err == nil {
		t.Fatal("ExpireLeases phải trả lỗi khi UPDATE giữa batch fail")
	}
	if n != 0 {
		t.Fatalf("count=%d, want 0 khi rollback", n)
	}
	if !strings.Contains(err.Error(), "injected expire failure") {
		t.Fatalf("error=%v, muốn thấy lỗi inject", err)
	}
	// Rollback: all 3 jobs must retain their exact pre-expire state — status,
	// attempt/generation, worker, lease token/expiry, error, and artifacts.
	for _, id := range ids {
		got, gerr := s.GetJob(id)
		if gerr != nil {
			t.Fatal(gerr)
		}
		want := before[id]
		if got.Status != want.Status || got.WorkerID != want.WorkerID ||
			got.Attempt != want.Attempt || got.Generation != want.Generation ||
			got.LeaseToken != want.LeaseToken || got.Error != want.Error ||
			!got.SubmittedAt.Equal(want.SubmittedAt) || !got.UpdatedAt.Equal(want.UpdatedAt) ||
			len(got.Artifacts) != len(want.Artifacts) {
			t.Fatalf("job %s đổi sau rollback:\n got=%+v\nwant=%+v", id, got, want)
		}
		if (got.LeaseExpiresAt == nil) != (want.LeaseExpiresAt == nil) ||
			(got.LeaseExpiresAt != nil && !got.LeaseExpiresAt.Equal(*want.LeaseExpiresAt)) {
			t.Fatalf("job %s leaseExpiresAt đổi sau rollback: %v vs %v",
				id, got.LeaseExpiresAt, want.LeaseExpiresAt)
		}
	}

	// Drop trigger -> re-running expire must process all 3 jobs.
	if _, err := s.db.Exec(`DROP TRIGGER expire_inject_fail`); err != nil {
		t.Fatal(err)
	}
	n, err = s.ExpireLeases(expireAt)
	if err != nil || n != 3 {
		t.Fatalf("expire sau khi gỡ trigger: n=%d err=%v", n, err)
	}
}

// TestSQLiteExpireLeasesScanError verifies that a corrupt row causing scanJob
// to fail during SELECT returns an error, count 0, and commits nothing.
func TestSQLiteExpireLeasesScanError(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "j.db"), time.Minute)
	defer s.Close()
	now := time.Now()
	ids := expireFixture(t, s, 2, 2, now)

	if _, err := s.db.Exec(`UPDATE jobs SET spec='not-json' WHERE id=?`, ids[0]); err != nil {
		t.Fatal(err)
	}
	n, err := s.ExpireLeases(now.Add(2 * time.Minute))
	if err == nil {
		t.Fatal("ExpireLeases phải trả lỗi khi scan row corrupt")
	}
	if n != 0 {
		t.Fatalf("count=%d, want 0", n)
	}
	// Healthy job remains untouched — no partial commit.
	got, err := s.GetJob(ids[1])
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusAssigned {
		t.Fatalf("job lành bị đổi sau lỗi scan: %+v", got)
	}
}

// TestSQLiteReadMethodsSurfaceStoreErrors verifies that ListJobs/ListWorkers/Stats
// return errors when the DB is broken instead of bogus empty lists or zeroes.
func TestSQLiteReadMethodsSurfaceStoreErrors(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "j.db"), time.Minute)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListJobs("", 0); err == nil {
		t.Fatal("ListJobs trên DB đóng phải trả lỗi")
	}
	if _, err := s.ListWorkers(); err == nil {
		t.Fatal("ListWorkers trên DB đóng phải trả lỗi")
	}
	if _, err := s.Stats(); err == nil {
		t.Fatal("Stats trên DB đóng phải trả lỗi")
	}
}

// TestCoordinatorReadEndpointsFailOnStoreError verifies that /readyz, /metrics,
// /jobs, and /workers return 503 on store errors instead of bogus empty payloads.
func TestCoordinatorReadEndpointsFailOnStoreError(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "j.db"), time.Minute)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	c := NewCoordinator(s)
	for _, path := range []string{"/readyz", "/metrics", "/jobs", "/workers"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		c.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("GET %s: code=%d, want 503 (body=%s)", path, w.Code, w.Body.String())
		}
	}
}
