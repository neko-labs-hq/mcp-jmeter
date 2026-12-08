package runner

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureWithinRootRejectsEscapeAndSymlink(t *testing.T) {
	root := t.TempDir()
	if err := ensureWithinRoot(filepath.Join(root, "run.jtl"), &root); err != nil {
		t.Fatalf("inside path rejected: %v", err)
	}
	outside := t.TempDir()
	if err := ensureWithinRoot(filepath.Join(outside, "run.jtl"), &root); err == nil {
		t.Fatal("outside path accepted")
	}

	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks not available: %v", err)
	}
	if err := ensureWithinRoot(filepath.Join(link, "run.jtl"), &root); err == nil {
		t.Fatal("path through symlink accepted")
	}
}

func TestResolveOutputPathHonorsAllowedRoot(t *testing.T) {
	root := t.TempDir()
	if _, err := resolveOutputPath(filepath.Join(root, "x.jtl"), &root); err != nil {
		t.Fatalf("inside path: %v", err)
	}
	if _, err := resolveOutputPath(filepath.Join(t.TempDir(), "x.jtl"), &root); err == nil {
		t.Fatal("outside path accepted")
	}
}
