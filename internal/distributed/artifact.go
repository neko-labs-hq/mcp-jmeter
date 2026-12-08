package distributed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ErrArtifactImmutable is returned when a Put would overwrite an existing
// artifact with different content. Artifact keys are content capabilities:
// replacing one must never invalidate a job that already references it.
var ErrArtifactImmutable = errors.New("artifact already exists with different content")

// ErrArtifactTooLarge is returned when an upload exceeds the store's limit.
var ErrArtifactTooLarge = errors.New("artifact exceeds size limit")

// ErrArtifactDigestMismatch is returned when an upload under
// inputs/<namespace>/<sha256>/... does not hash to the advertised key.
var ErrArtifactDigestMismatch = errors.New("artifact content does not match content-addressed key")

// InputNamespace derives the tenant-scoped prefix for a submitter's uploads.
// The raw principal ID is hashed so arbitrary IDs cannot inject path
// separators or collide after sanitization.
func InputNamespace(principalID string) string {
	sum := sha256.Sum256([]byte(principalID))
	return hex.EncodeToString(sum[:8])
}

// InputArtifactKey returns a content-addressed, per-submitter key. Two
// submitters can upload a file with the same basename without sharing (or
// overwriting) an object; the same submitter re-uploading identical bytes
// resolves to the same immutable key. sha must be the lowercase/uppercase hex
// SHA-256 of the bytes; an invalid value is replaced with a random segment so
// the key stays path-safe, but the coordinator will reject such a key because
// it is not content-addressed.
func InputArtifactKey(principalID, name, sha string) string {
	sum := strings.ToLower(strings.TrimSpace(sha))
	if !isSHA256Hex(sum) {
		sum = newID("sha")
	}
	return "inputs/" + InputNamespace(principalID) + "/" + sum + "/" + artifactBaseName(name, "plan.jmx")
}

func isSHA256Hex(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func isInputKeyFor(key, principalID string) bool {
	parts := strings.Split(strings.TrimPrefix(key, "/"), "/")
	return len(parts) >= 3 && parts[0] == "inputs" && parts[1] == InputNamespace(principalID)
}

// inputArtifactDigest validates the canonical
// inputs/<namespace>/<sha256>/<name> shape and returns the advertised digest.
// The namespace is the 16-hex tenant hash produced by InputNamespace.
func inputArtifactDigest(key string) (string, bool) {
	parts := strings.Split(key, "/")
	if len(parts) != 4 || parts[0] != "inputs" || !isHexN(parts[1], 16) ||
		!isSHA256Hex(parts[2]) || parts[3] == "" {
		return "", false
	}
	return strings.ToLower(parts[2]), true
}

func isHexN(s string, n int) bool {
	if len(s) != n {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func jobIDFromArtifactKey(key string) (string, bool) {
	parts := strings.Split(strings.TrimPrefix(key, "/"), "/")
	if len(parts) >= 3 && parts[0] == "jobs" && parts[1] != "" {
		return parts[1], true
	}
	return "", false
}

// generationFromArtifactKey parses jobs/<jobID>/run-<n>/... exactly. The
// number is the job's monotonic execution generation, not the retry attempt:
// a requeued job keeps its retry budget but always gets a fresh generation, so
// new output can never collide with an earlier execution's immutable keys.
func generationFromArtifactKey(key string) (jobID string, generation int, ok bool) {
	parts := strings.Split(key, "/")
	if len(parts) < 4 || parts[0] != "jobs" || parts[1] == "" {
		return "", 0, false
	}
	const prefix = "run-"
	if !strings.HasPrefix(parts[2], prefix) {
		return "", 0, false
	}
	digits := strings.TrimPrefix(parts[2], prefix)
	n, err := strconv.Atoi(digits)
	if err != nil || n <= 0 || strconv.Itoa(n) != digits {
		return "", 0, false
	}
	return parts[1], n, true
}

func artifactBaseName(name, fallback string) string {
	// Treat both separators as path separators on every OS so a key never
	// contains a backslash (canonicalArtifactKey rejects it) and cannot gain
	// an unintended directory component when moved between platforms.
	name = path.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '_'
		}
		return r
	}, name)
	if name == "." || name == "" || name == ".." || name == "/" {
		return fallback
	}
	return name
}

// ArtifactStore is the only filesystem boundary exposed to workers. Keys are
// logical object names, never arbitrary paths supplied to runner.RunTest.
// An S3/MinIO/R2 backend can implement this without touching the protocol —
// Put must be atomic (temp object + commit) and Open streams. Both operations
// honor ctx so a cancelled job stops waiting for a slow transfer.
type ArtifactStore interface {
	Put(ctx context.Context, key string, r io.Reader) (ArtifactRef, error)
	Open(ctx context.Context, key string) (io.ReadCloser, ArtifactRef, error)
}

// AdminArtifactStore is the optional coordinator-side extension for retention
// and readiness probing. Workers never see it.
type AdminArtifactStore interface {
	ArtifactStore
	Delete(ctx context.Context, key string) error
	// List returns all committed keys (no temp objects).
	List(ctx context.Context) ([]string, error)
	// CleanupOlderThan removes committed objects last modified before cutoff
	// plus orphaned temp objects, and returns removed keys.
	CleanupOlderThan(ctx context.Context, cutoff time.Time) ([]string, error)
	// Ping verifies the backend is usable (probe write+delete).
	Ping(ctx context.Context) error
}

type FileArtifactStore struct {
	Root     string
	MaxBytes int64
}

func NewFileArtifactStore(root string, maxBytes int64) (*FileArtifactStore, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("artifact root is required")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, err
	}
	// The sandbox root itself may legitimately be a symlink (e.g. /data on a
	// container); resolve it once so every later component check is relative
	// to the real directory.
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	if maxBytes <= 0 {
		maxBytes = 512 << 20
	}
	return &FileArtifactStore{Root: abs, MaxBytes: maxBytes}, nil
}

// canonicalArtifactKey validates a slash-separated logical key without
// rewriting it. Authorization and storage must operate on the same string:
// a key like "jobs/a/../b" would otherwise pass a lexical job check and then
// be cleaned into a different job's prefix by the filesystem backend.
func canonicalArtifactKey(key string) (string, error) {
	invalid := key == "" || strings.HasPrefix(key, "/") ||
		strings.ContainsAny(key, "\\\x00") || path.Clean(key) != key ||
		strings.ContainsFunc(key, func(r rune) bool { return r < 0x20 || r == 0x7f })
	if !invalid {
		for _, part := range strings.Split(key, "/") {
			if part == "" || part == "." || part == ".." {
				invalid = true
				break
			}
		}
	}
	if invalid {
		return "", fmt.Errorf("invalid artifact key %q", key)
	}
	return key, nil
}

// artifactRelativePath validates a logical key and converts it to an
// OS-relative path. canonicalArtifactKey already rejects absolute paths,
// traversal, backslashes and control characters.
func artifactRelativePath(key string) (string, error) {
	key, err := canonicalArtifactKey(key)
	if err != nil {
		return "", err
	}
	rel := filepath.FromSlash(key)
	if filepath.IsAbs(rel) || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("invalid artifact key %q", key)
	}
	return rel, nil
}

func (s *FileArtifactStore) openRoot() (*os.Root, error) {
	return os.OpenRoot(s.Root)
}

// rejectSymlinkComponents walks every existing component below root with
// Lstat. Missing components are fine (Put creates them); any symlink is
// rejected. os.Root independently guarantees that a symlink swap cannot escape
// the artifact root, closing the check-then-use race that a plain filepath
// check cannot.
func rejectSymlinkComponents(root *os.Root, target string) error {
	if target == "" || target == "." {
		return nil
	}
	cur := "."
	for _, part := range strings.Split(target, string(os.PathSeparator)) {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		info, err := root.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("artifact path contains symlink: %s", cur)
		}
	}
	return nil
}

// openNoFollow opens name inside root and proves the opened file is the same
// inode that Lstat observed. Reading only starts after the check, so a symlink
// swapped in between the two calls is rejected instead of leaking the target.
func openNoFollow(root *os.Root, name string) (*os.File, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if before.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("artifact path is a symlink: %s", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !after.Mode().IsRegular() || !os.SameFile(before, after) {
		f.Close()
		return nil, fmt.Errorf("artifact path changed while opening: %s", name)
	}
	return f, nil
}

// createTempFile inside root uses O_EXCL so concurrent uploads cannot clobber
// each other's spool file.
func createTempFile(root *os.Root, dir string) (*os.File, string, error) {
	for i := 0; i < 100; i++ {
		name := filepath.Join(dir, newID(".artifact"))
		f, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			return f, name, nil
		}
		if !os.IsExist(err) {
			return nil, "", err
		}
	}
	return nil, "", errors.New("could not allocate artifact temp file")
}

// contextReader stops a spool/copy promptly when the job is cancelled instead
// of waiting for the next network or disk operation to notice.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	select {
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	default:
		return r.r.Read(p)
	}
}

func (s *FileArtifactStore) Put(ctx context.Context, key string, r io.Reader) (ArtifactRef, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return ArtifactRef{}, err
	}
	key, err := canonicalArtifactKey(key)
	if err != nil {
		return ArtifactRef{}, err
	}
	rel, err := artifactRelativePath(key)
	if err != nil {
		return ArtifactRef{}, err
	}
	root, err := s.openRoot()
	if err != nil {
		return ArtifactRef{}, err
	}
	defer root.Close()
	if err := rejectSymlinkComponents(root, rel); err != nil {
		return ArtifactRef{}, err
	}
	dir := filepath.Dir(rel)
	if err := root.MkdirAll(dir, 0o700); err != nil {
		return ArtifactRef{}, err
	}
	// MkdirAll may have traversed a directory that did not exist during the
	// first check; verify the final path again before creating a temp file.
	if err := rejectSymlinkComponents(root, rel); err != nil {
		return ArtifactRef{}, err
	}
	tmp, tmpName, err := createTempFile(root, dir)
	if err != nil {
		return ArtifactRef{}, err
	}
	defer root.Remove(tmpName)
	h := sha256.New()
	written, err := io.Copy(io.MultiWriter(tmp, h),
		io.LimitReader(contextReader{ctx: ctx, r: r}, s.MaxBytes+1))
	if err != nil {
		tmp.Close()
		return ArtifactRef{}, err
	}
	if written > s.MaxBytes {
		tmp.Close()
		return ArtifactRef{}, fmt.Errorf("%w: %d bytes", ErrArtifactTooLarge, s.MaxBytes)
	}
	if err := tmp.Close(); err != nil {
		return ArtifactRef{}, err
	}
	if err := ctx.Err(); err != nil {
		return ArtifactRef{}, err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	ref := ArtifactRef{Name: filepath.Base(rel), Key: key, SHA256: sum, Size: written}

	// Idempotent re-upload of the same bytes is harmless. Different bytes for
	// an existing key are a conflict: a job may already reference the old
	// checksum, and overwriting it would be a silent integrity failure.
	if existing, err := s.matchExisting(ctx, root, rel, key, sum, written); err == nil {
		return existing, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return ArtifactRef{}, err
	}
	// Hard-link the finished temp file into place. Unlike rename it fails if
	// the destination exists, so two concurrent Put calls cannot overwrite
	// each other; the loser compares content and returns the winner's ref.
	if err := root.Link(tmpName, rel); err != nil {
		if os.IsExist(err) {
			if existing, matchErr := s.matchExisting(ctx, root, rel, key, sum, written); matchErr == nil {
				return existing, nil
			} else if !errors.Is(matchErr, os.ErrNotExist) {
				return ArtifactRef{}, matchErr
			}
		}
		return ArtifactRef{}, err
	}
	return ref, nil
}

// matchExisting verifies that name already holds exactly the bytes described
// by sum/size. It returns os.ErrNotExist when no committed object exists.
func (s *FileArtifactStore) matchExisting(ctx context.Context, root *os.Root, name, key, sum string, size int64) (ArtifactRef, error) {
	f, err := openNoFollow(root, name)
	if err != nil {
		return ArtifactRef{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return ArtifactRef{}, err
	}
	if st.Size() != size {
		return ArtifactRef{}, fmt.Errorf("%w: %s", ErrArtifactImmutable, key)
	}
	h := sha256.New()
	if _, err := io.Copy(h,
		io.LimitReader(contextReader{ctx: ctx, r: f}, s.MaxBytes+1)); err != nil {
		return ArtifactRef{}, err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, sum) {
		return ArtifactRef{}, fmt.Errorf("%w: %s", ErrArtifactImmutable, key)
	}
	return ArtifactRef{Name: filepath.Base(name), Key: key, SHA256: got, Size: st.Size()}, nil
}

func (s *FileArtifactStore) Open(ctx context.Context, key string) (io.ReadCloser, ArtifactRef, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, ArtifactRef{}, err
	}
	key, err := canonicalArtifactKey(key)
	if err != nil {
		return nil, ArtifactRef{}, err
	}
	rel, err := artifactRelativePath(key)
	if err != nil {
		return nil, ArtifactRef{}, err
	}
	root, err := s.openRoot()
	if err != nil {
		return nil, ArtifactRef{}, err
	}
	defer root.Close()
	f, err := openNoFollow(root, rel)
	if err != nil {
		return nil, ArtifactRef{}, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, ArtifactRef{}, err
	}
	if st.Size() > s.MaxBytes {
		f.Close()
		return nil, ArtifactRef{}, fmt.Errorf("artifact exceeds %d bytes", s.MaxBytes)
	}
	h := sha256.New()
	if _, err := io.Copy(h,
		io.LimitReader(contextReader{ctx: ctx, r: f}, s.MaxBytes+1)); err != nil {
		f.Close()
		return nil, ArtifactRef{}, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, ArtifactRef{}, err
	}
	return f, ArtifactRef{Name: filepath.Base(rel), Key: key, SHA256: hex.EncodeToString(h.Sum(nil)), Size: st.Size()}, nil
}

// Delete removes a committed object; missing key returns os.ErrNotExist.
func (s *FileArtifactStore) Delete(ctx context.Context, key string) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	rel, err := artifactRelativePath(key)
	if err != nil {
		return err
	}
	root, err := s.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := rejectSymlinkComponents(root, rel); err != nil {
		return err
	}
	err = root.Remove(rel)
	if err != nil && os.IsNotExist(err) {
		return os.ErrNotExist
	}
	return err
}

// List returns committed object keys (slash-separated), skipping temp files.
func (s *FileArtifactStore) List(ctx context.Context) ([]string, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	root, err := s.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var keys []string
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." || d.IsDir() || strings.HasPrefix(d.Name(), ".artifact-") {
			return nil
		}
		keys = append(keys, filepath.ToSlash(p))
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(keys)
	return keys, nil
}

// CleanupOlderThan removes committed objects whose mtime predates cutoff and
// any orphaned ".artifact-*" temp files, then prunes empty directories.
func (s *FileArtifactStore) CleanupOlderThan(ctx context.Context, cutoff time.Time) ([]string, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	root, err := s.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var removed []string
	var dirs []string
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		if d.IsDir() {
			dirs = append(dirs, p)
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		isTemp := strings.HasPrefix(d.Name(), ".artifact-")
		if isTemp || info.ModTime().Before(cutoff) {
			if err := root.Remove(filepath.FromSlash(p)); err == nil {
				removed = append(removed, filepath.ToSlash(p))
			}
		}
		return nil
	})
	if err != nil {
		return removed, err
	}
	// Prune empty dirs bottom-up.
	sort.Slice(dirs, func(i, j int) bool {
		di, dj := strings.Count(dirs[i], "/"), strings.Count(dirs[j], "/")
		if di != dj {
			return di > dj
		}
		return dirs[i] > dirs[j]
	})
	for _, dir := range dirs {
		_ = root.Remove(filepath.FromSlash(dir)) // fails silently if non-empty — intended
	}
	sort.Strings(removed)
	return removed, nil
}

// Ping verifies the root is writable with a probe object.
func (s *FileArtifactStore) Ping(ctx context.Context) error {
	key := ".readyz-probe"
	if _, err := s.Put(ctx, key, strings.NewReader("ok")); err != nil {
		return err
	}
	return s.Delete(ctx, key)
}

func VerifyArtifact(ref ArtifactRef, r io.Reader) error {
	if ref.SHA256 == "" {
		return nil
	}
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, ref.SHA256) {
		return fmt.Errorf("artifact %q checksum mismatch: got %s, want %s", ref.Key, got, ref.SHA256)
	}
	return nil
}
