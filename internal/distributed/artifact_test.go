package distributed

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFileArtifactStoreRoundTripAndChecksum(t *testing.T) {
	store, err := NewFileArtifactStore(t.TempDir(), 1024)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := store.Put(context.Background(), "jobs/j1/plan.jmx", strings.NewReader("<testplan/>"))
	if err != nil {
		t.Fatal(err)
	}
	f, got, err := store.Open(context.Background(), ref.Key)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got.SHA256 != ref.SHA256 || got.Size != ref.Size {
		t.Fatalf("metadata got=%+v want=%+v", got, ref)
	}
	if err := VerifyArtifact(got, f); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(context.Background(), "../escape", strings.NewReader("bad")); err == nil {
		t.Fatal("path traversal accepted")
	}
	if err := VerifyArtifact(ref, bytes.NewBufferString("tampered")); err == nil {
		t.Fatal("checksum mismatch accepted")
	}
	if _, err := io.ReadAll(f); err != nil {
		t.Fatal(err)
	}
}

func TestArtifactKeyMustBeCanonical(t *testing.T) {
	for _, key := range []string{
		"inputs/abc/def/plan.jmx",
		"jobs/j1/run-1/run.jtl",
		".readyz-probe",
		"a/..b",
	} {
		if got, err := canonicalArtifactKey(key); err != nil || got != key {
			t.Fatalf("canonicalArtifactKey(%q) = %q, %v", key, got, err)
		}
	}
	for _, key := range []string{
		"",
		"/abs",
		"../escape",
		"a/../b",
		"a/./b",
		"a//b",
		"a/",
		"a\\b",
		"a\x00b",
		"a\nb",
	} {
		if _, err := canonicalArtifactKey(key); err == nil {
			t.Fatalf("canonicalArtifactKey(%q) accepted non-canonical key", key)
		}
	}
	store, err := NewFileArtifactStore(t.TempDir(), 1024)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(context.Background(), "jobs/a/../b/plan.jmx", strings.NewReader("x")); err == nil {
		t.Fatal("store accepted non-canonical key")
	}
}

func TestFileArtifactStoreEnforcesSize(t *testing.T) {
	store, err := NewFileArtifactStore(t.TempDir(), 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(context.Background(), "x", strings.NewReader("1234")); err == nil {
		t.Fatal("oversize artifact accepted")
	}
}

func TestFileArtifactStorePartialUploadLeavesNoFile(t *testing.T) {
	store, err := NewFileArtifactStore(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	// A reader that fails midway must not leave a committed object.
	faulty := &failingReader{data: "partial-data", failAt: 5}
	if _, err := store.Put(context.Background(), "jobs/j1/plan.jmx", faulty); err == nil {
		t.Fatal("partial upload accepted")
	}
	if _, _, err := store.Open(context.Background(), "jobs/j1/plan.jmx"); !os.IsNotExist(err) {
		t.Fatalf("partial upload left committed object: %v", err)
	}
	// Temp file must be cleaned too.
	keys, err := store.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if strings.Contains(k, "artifact-") {
			t.Fatalf("temp file left behind: %s", k)
		}
	}
}

type failingReader struct {
	data   string
	failAt int
	pos    int
}

func (f *failingReader) Read(p []byte) (int, error) {
	if f.pos >= f.failAt {
		return 0, errors.New("injected read failure")
	}
	n := copy(p, f.data[f.pos:])
	f.pos += n
	return n, nil
}

func TestFileArtifactStoreConcurrentUpload(t *testing.T) {
	store, err := NewFileArtifactStore(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			key := fmt.Sprintf("jobs/j%d/run.jtl", i)
			if _, err := store.Put(context.Background(), key, strings.NewReader(strings.Repeat("x", 100))); err != nil {
				t.Errorf("put %s: %v", key, err)
			}
		}(i)
	}
	wg.Wait()
	keys, _ := store.List(context.Background())
	if len(keys) != 8 {
		t.Fatalf("keys=%v", keys)
	}
}

func TestFileArtifactStoreMissingObjectAndDelete(t *testing.T) {
	store, err := NewFileArtifactStore(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Open(context.Background(), "nope.jtl"); !os.IsNotExist(err) {
		t.Fatalf("open missing: %v", err)
	}
	if err := store.Delete(context.Background(), "nope.jtl"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("delete missing: %v", err)
	}
	ref, _ := store.Put(context.Background(), "a/b.jtl", strings.NewReader("x"))
	if err := store.Delete(context.Background(), ref.Key); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Open(context.Background(), ref.Key); !os.IsNotExist(err) {
		t.Fatal("deleted object still readable")
	}
}

func TestFileArtifactStoreIsImmutable(t *testing.T) {
	store, err := NewFileArtifactStore(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.Put(context.Background(), "inputs/a/plan.jmx", strings.NewReader("<test/>"))
	if err != nil {
		t.Fatal(err)
	}
	// Identical bytes are idempotent, even for a concurrent retry.
	again, err := store.Put(context.Background(), first.Key, strings.NewReader("<test/>"))
	if err != nil {
		t.Fatalf("idempotent put: %v", err)
	}
	if again.SHA256 != first.SHA256 || again.Size != first.Size {
		t.Fatalf("idempotent ref=%+v want=%+v", again, first)
	}
	// Different bytes for the same key must not overwrite a job's input.
	if _, err := store.Put(context.Background(), first.Key, strings.NewReader("<tampered/>")); !errors.Is(err, ErrArtifactImmutable) {
		t.Fatalf("overwrite err=%v, want ErrArtifactImmutable", err)
	}
	f, got, err := store.Open(context.Background(), first.Key)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	body, _ := io.ReadAll(f)
	if string(body) != "<test/>" || got.SHA256 != first.SHA256 {
		t.Fatalf("object changed: body=%q ref=%+v", body, got)
	}
}

func TestFileArtifactStoreRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	store, err := NewFileArtifactStore(root, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks not available: %v", err)
	}
	if _, err := store.Put(context.Background(), "escape/new.jtl", strings.NewReader("x")); err == nil {
		t.Fatal("put through symlinked directory accepted")
	}
	if _, _, err := store.Open(context.Background(), "escape/secret.txt"); err == nil {
		t.Fatal("open through symlinked directory accepted")
	}
	if err := store.Delete(context.Background(), "escape/secret.txt"); err == nil {
		t.Fatal("delete through symlinked directory accepted")
	}
	if _, err := os.Stat(filepath.Join(outside, "secret.txt")); err != nil {
		t.Fatalf("outside file was touched: %v", err)
	}
}

func TestInputArtifactKeysAreTenantScoped(t *testing.T) {
	sha := strings.Repeat("a", 64)
	a := InputArtifactKey("submitter-a", "plan.jmx", sha)
	b := InputArtifactKey("submitter-b", "plan.jmx", sha)
	if a == b {
		t.Fatalf("tenant keys collide: %s", a)
	}
	if !isInputKeyFor(a, "submitter-a") || isInputKeyFor(a, "submitter-b") {
		t.Fatalf("key namespace mismatch: %s", a)
	}
	if jobID, ok := jobIDFromArtifactKey("jobs/job-1/run-1/run.jtl"); !ok || jobID != "job-1" {
		t.Fatalf("job id parse: %q %v", jobID, ok)
	}
}

func TestFileArtifactStoreRetentionCleanup(t *testing.T) {
	root := t.TempDir()
	store, err := NewFileArtifactStore(root, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	old, _ := store.Put(context.Background(), "old/run.jtl", strings.NewReader("old"))
	fresh, _ := store.Put(context.Background(), "new/run.jtl", strings.NewReader("fresh"))
	// Orphan temp object.
	tmp, _ := os.CreateTemp(filepath.Join(root, "old"), ".artifact-*")
	tmp.WriteString("junk")
	tmp.Close()
	// Age the old object.
	past := time.Now().Add(-48 * time.Hour)
	os.Chtimes(filepath.Join(root, filepath.FromSlash(old.Key)), past, past)

	removed, err := store.CleanupOlderThan(context.Background(), time.Now().Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 2 {
		t.Fatalf("removed=%v", removed)
	}
	if _, _, err := store.Open(context.Background(), old.Key); !os.IsNotExist(err) {
		t.Fatal("old object survived cleanup")
	}
	if f, _, err := store.Open(context.Background(), fresh.Key); err != nil {
		t.Fatal("fresh object removed")
	} else {
		f.Close()
	}
	if err := store.Ping(context.Background()); err != nil {
		t.Fatalf("ping: %v", err)
	}
}
