package distributed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/signer"
)

// S3ArtifactStore is the shared ArtifactStore backend for S3-compatible
// object storage (AWS S3, MinIO, Cloudflare R2). Object PUTs are atomic — an
// object is either fully committed or invisible — and integrity rides on
// SHA-256 in user metadata, verified the same way as the file backend.
//
// Immutability is enforced with a conditional create:
//
//	PUT ... If-None-Match: *
//
// S3 returns 412 (or 409 while another conditional write is in flight) instead
// of overwriting an existing key. MinIO older than conditional-write support
// may ignore the header; the per-key lock still makes the check-then-Put
// sequence atomic inside this coordinator, which is the supported
// single-coordinator topology.
type S3ArtifactStore struct {
	Client   *minio.Client
	Bucket   string
	Prefix   string // optional key prefix, e.g. "jmeter/"
	MaxBytes int64

	endpoint     *url.URL
	accessKey    string
	secretKey    string
	sessionToken string
	region       string
	httpClient   *http.Client
	locks        keyedLocks
}

// S3Config configures the S3 backend from environment/flags.
type S3Config struct {
	Endpoint     string // host[:port], no scheme — e.g. "localhost:9000"
	Bucket       string
	AccessKey    string
	SecretKey    string
	SessionToken string
	Region       string // empty → "us-east-1" for MinIO/R2 compatibility
	UseSSL       bool
	Prefix       string
	MaxBytes     int64
}

// NewS3ArtifactStore builds the client and ensures the bucket exists.
// Path-style addressing is used so it works with MinIO and single-hostname
// R2 endpoints alike.
func NewS3ArtifactStore(ctx context.Context, cfg S3Config) (*S3ArtifactStore, error) {
	if cfg.Endpoint == "" || cfg.Bucket == "" {
		return nil, fmt.Errorf("S3 endpoint và bucket đều bắt buộc")
	}
	region := cfg.Region
	if region == "" {
		region = "us-east-1"
	}
	client, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds:        credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, cfg.SessionToken),
		Secure:       cfg.UseSSL,
		Region:       region,
		BucketLookup: minio.BucketLookupPath,
	})
	if err != nil {
		return nil, fmt.Errorf("s3 client: %w", err)
	}
	exists, err := client.BucketExists(ctx, cfg.Bucket)
	if err != nil {
		return nil, fmt.Errorf("s3 bucket check: %w", err)
	}
	if !exists {
		if err := client.MakeBucket(ctx, cfg.Bucket,
			minio.MakeBucketOptions{Region: region}); err != nil {
			return nil, fmt.Errorf("s3 create bucket: %w", err)
		}
	}
	endpoint := *client.EndpointURL()
	return &S3ArtifactStore{
		Client: client, Bucket: cfg.Bucket,
		Prefix: strings.TrimPrefix(cfg.Prefix, "/"), MaxBytes: cfg.MaxBytes,
		endpoint: &endpoint, accessKey: cfg.AccessKey,
		secretKey: cfg.SecretKey, sessionToken: cfg.SessionToken,
		region: region, httpClient: http.DefaultClient,
	}, nil
}

func (s *S3ArtifactStore) objectName(key string) (string, error) {
	key, err := canonicalArtifactKey(key)
	if err != nil {
		return "", err
	}
	if s.Prefix == "" {
		return key, nil
	}
	return strings.TrimSuffix(s.Prefix, "/") + "/" + key, nil
}

// Put spools the stream to a temp file (enforcing MaxBytes while hashing),
// then uploads with the SHA-256 stored as object metadata. Spooling keeps
// RAM flat and gives S3 a known Content-Length — multipart-free and atomic.
func (s *S3ArtifactStore) Put(ctx context.Context, key string, r io.Reader) (ArtifactRef, error) {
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
	maxBytes := s.MaxBytes
	if maxBytes <= 0 {
		maxBytes = 512 << 20
	}
	tmp, err := os.CreateTemp("", ".artifact-s3-*")
	if err != nil {
		return ArtifactRef{}, err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h),
		io.LimitReader(contextReader{ctx: ctx, r: r}, maxBytes+1))
	if err != nil {
		tmp.Close()
		return ArtifactRef{}, fmt.Errorf("spool artifact: %w", err)
	}
	if n > maxBytes {
		tmp.Close()
		return ArtifactRef{}, fmt.Errorf("%w: %d bytes", ErrArtifactTooLarge, maxBytes)
	}
	if err := ctx.Err(); err != nil {
		tmp.Close()
		return ArtifactRef{}, err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		tmp.Close()
		return ArtifactRef{}, err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	ref := ArtifactRef{Key: key, Name: baseName(key), SHA256: sum, Size: n}
	name, err := s.objectName(key)
	if err != nil {
		tmp.Close()
		return ArtifactRef{}, err
	}
	// Serialize changes to this exact key in-process. The conditional PUT
	// below is the cross-process guard; this lock also covers S3-compatible
	// servers that do not implement If-None-Match on PUT.
	unlock := s.locks.lock(name)
	defer unlock()

	// Fast path: if the object already exists, only an identical upload is
	// accepted. This mirrors FileArtifactStore and avoids a needless PUT.
	if info, statErr := s.Client.StatObject(ctx, s.Bucket, name,
		minio.StatObjectOptions{}); statErr == nil {
		tmp.Close()
		if info.Size == n && strings.EqualFold(info.UserMetadata["Sha256"], sum) {
			return ref, nil
		}
		return ArtifactRef{}, fmt.Errorf("%w: %s", ErrArtifactImmutable, key)
	} else if mapped := mapS3Error(statErr); !errors.Is(mapped, os.ErrNotExist) {
		tmp.Close()
		return ArtifactRef{}, fmt.Errorf("s3 stat %s: %w", name, mapped)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		tmp.Close()
		return ArtifactRef{}, err
	}
	putErr := s.conditionalPut(ctx, name, tmp, n, sum)
	tmp.Close()
	if putErr == nil {
		return ref, nil
	}
	if errors.Is(putErr, ErrArtifactImmutable) {
		// Another writer won the race. An identical object is an idempotent
		// success; a different one is the immutable conflict.
		if info, statErr := s.Client.StatObject(ctx, s.Bucket, name,
			minio.StatObjectOptions{}); statErr == nil {
			if info.Size == n && strings.EqualFold(info.UserMetadata["Sha256"], sum) {
				return ref, nil
			}
			return ArtifactRef{}, fmt.Errorf("%w: %s", ErrArtifactImmutable, key)
		}
	}
	return ArtifactRef{}, putErr
}

// conditionalPut sends a SigV4-signed PUT with If-None-Match: * so the object
// is created only if the key does not already exist. minio-go's PutObject API
// quotes the value ("*") when SetMatchETagExcept is used, which is an ETag
// comparison rather than the wildcard create-only condition; signing the
// request directly avoids that ambiguity.
func (s *S3ArtifactStore) conditionalPut(ctx context.Context, name string, body io.Reader, size int64, sha string) error {
	u := *s.endpoint
	u.Path = strings.TrimRight(u.Path, "/") + "/" + s.Bucket + "/" + name
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.String(), body)
	if err != nil {
		return err
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("If-None-Match", "*")
	req.Header.Set("X-Amz-Meta-Sha256", sha)
	req.Header.Set("X-Amz-Content-Sha256", sha)
	signed := signer.SignV4(*req, s.accessKey, s.secretKey, s.sessionToken, s.region)
	resp, err := s.httpClient.Do(signed)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusPreconditionFailed,
		resp.StatusCode == http.StatusConflict:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return fmt.Errorf("%w: %s", ErrArtifactImmutable, name)
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return fmt.Errorf("s3 conditional put %s: HTTP %d: %s",
			name, resp.StatusCode, strings.TrimSpace(string(msg)))
	default:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil
	}
}

// Open streams the object; the returned ref carries size + sha256 metadata.
func (s *S3ArtifactStore) Open(ctx context.Context, key string) (io.ReadCloser, ArtifactRef, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	name, err := s.objectName(key)
	if err != nil {
		return nil, ArtifactRef{}, err
	}
	info, err := s.Client.StatObject(ctx, s.Bucket, name, minio.StatObjectOptions{})
	if err != nil {
		return nil, ArtifactRef{}, mapS3Error(err)
	}
	obj, err := s.Client.GetObject(ctx, s.Bucket, name, minio.GetObjectOptions{})
	if err != nil {
		return nil, ArtifactRef{}, mapS3Error(err)
	}
	ref := ArtifactRef{
		Key:    key,
		Name:   baseName(key),
		Size:   info.Size,
		SHA256: info.UserMetadata["Sha256"],
	}
	return obj, ref, nil
}

// Delete removes the object; missing keys map to os.ErrNotExist for protocol
// consistency with the file backend.
func (s *S3ArtifactStore) Delete(ctx context.Context, key string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	name, err := s.objectName(key)
	if err != nil {
		return err
	}
	unlock := s.locks.lock(name)
	defer unlock()
	if _, err := s.Client.StatObject(ctx, s.Bucket, name,
		minio.StatObjectOptions{}); err != nil {
		return mapS3Error(err)
	}
	return s.Client.RemoveObject(ctx, s.Bucket, name, minio.RemoveObjectOptions{})
}

// List returns committed keys under the prefix.
func (s *S3ArtifactStore) List(ctx context.Context) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var keys []string
	for obj := range s.Client.ListObjects(ctx, s.Bucket,
		minio.ListObjectsOptions{Prefix: s.Prefix, Recursive: true}) {
		if obj.Err != nil {
			return nil, obj.Err
		}
		keys = append(keys, strings.TrimPrefix(obj.Key, s.Prefix+"/"))
	}
	return keys, nil
}

// CleanupOlderThan removes objects last modified before cutoff.
func (s *S3ArtifactStore) CleanupOlderThan(ctx context.Context, cutoff time.Time) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var removed []string
	for obj := range s.Client.ListObjects(ctx, s.Bucket,
		minio.ListObjectsOptions{Prefix: s.Prefix, Recursive: true}) {
		if obj.Err != nil {
			return removed, obj.Err
		}
		if obj.LastModified.Before(cutoff) {
			unlock := s.locks.lock(obj.Key)
			err := s.Client.RemoveObject(ctx, s.Bucket, obj.Key, minio.RemoveObjectOptions{})
			unlock()
			if err != nil {
				return removed, err
			}
			removed = append(removed, strings.TrimPrefix(obj.Key, s.Prefix+"/"))
		}
	}
	return removed, nil
}

// Ping does a probe put+delete under the prefix.
func (s *S3ArtifactStore) Ping(ctx context.Context) error {
	const probe = ".readyz-probe"
	if _, err := s.Put(ctx, probe, strings.NewReader("ok")); err != nil {
		return err
	}
	return s.Delete(ctx, probe)
}

// keyedLocks serializes operations on one artifact key without serializing
// unrelated uploads. Entries are removed when the last holder unlocks.
type keyedLocks struct {
	mu    sync.Mutex
	locks map[string]*keyedLock
}

type keyedLock struct {
	mu   sync.Mutex
	refs int
}

func (k *keyedLocks) lock(key string) func() {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = map[string]*keyedLock{}
	}
	entry := k.locks[key]
	if entry == nil {
		entry = &keyedLock{}
		k.locks[key] = entry
	}
	entry.refs++
	k.mu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		k.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(k.locks, key)
		}
		k.mu.Unlock()
	}
}

func baseName(key string) string {
	if i := strings.LastIndex(key, "/"); i >= 0 {
		return key[i+1:]
	}
	return key
}

func mapS3Error(err error) error {
	if err == nil {
		return nil
	}
	if minio.ToErrorResponse(err).Code == "NoSuchKey" {
		return os.ErrNotExist
	}
	return err
}
