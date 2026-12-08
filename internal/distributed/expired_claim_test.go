package distributed

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A response whose lease already expired must never launch an execution.
func TestVerifyExpiredClaimNeverStartsExecution(t *testing.T) {
	store := NewMemoryStore(100 * time.Millisecond)
	base := NewCoordinator(store).Handler()
	assigned := make(chan struct{})
	release := make(chan struct{})
	var delayed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/heartbeat") {
			w.WriteHeader(503)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/claim") && delayed.CompareAndSwap(false, true) {
			rec := httptest.NewRecorder()
			base.ServeHTTP(rec, r)
			close(assigned)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			for k, vs := range rec.Header() {
				for _, v := range vs {
					w.Header().Add(k, v)
				}
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
			return
		}
		base.ServeHTTP(w, r)
	}))
	defer srv.Close()
	if _, _, err := store.Submit(specWithKey("expired"), time.Now()); err != nil {
		t.Fatal(err)
	}
	starts := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	agent := Agent{Client: &Client{BaseURL: srv.URL}, Registration: RegisterWorkerRequest{ID: "old"}, PollInterval: time.Hour, HeartbeatInterval: 20 * time.Millisecond, RPCTimeout: time.Second,
		Execute: func(ctx context.Context, _ Job) ([]ArtifactRef, error) {
			starts <- ctx.Err()
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	go func() { done <- agent.Run(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-assigned:
	case <-time.After(time.Second):
		t.Fatal("claim not assigned")
	}
	time.Sleep(150 * time.Millisecond)
	if n, _ := store.ExpireLeases(time.Now()); n != 1 {
		t.Fatalf("expired=%d", n)
	}
	if _, err := store.RegisterWorker(RegisterWorkerRequest{ID: "new"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	replacement, err := store.ClaimNext("new", time.Now())
	if err != nil || replacement == nil {
		t.Fatalf("replacement: %+v %v", replacement, err)
	}
	close(release)
	select {
	case startErr := <-starts:
		t.Fatalf("expired generation 1 invoked Execute with ctx.Err()=%v after generation %d was assigned to %s", startErr, replacement.Generation, replacement.WorkerID)
	case <-time.After(200 * time.Millisecond):
	}
}
