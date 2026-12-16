package server

import (
	"context"
	"testing"
)

func TestProgressReporterStopsAfterClose(t *testing.T) {
	var calls int
	ctx, stop := withProgress(context.Background(), func(progress float64, total *float64, message string) {
		calls++
	})
	if !hasProgress(ctx) {
		t.Fatal("expected hasProgress=true")
	}
	emitProgress(ctx, 1, float64Ptr(4), "stage 1")
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	stop()
	emitProgress(ctx, 2, float64Ptr(4), "late")
	if calls != 1 {
		t.Fatalf("expected closed reporter to drop late notifications, calls = %d", calls)
	}
}
