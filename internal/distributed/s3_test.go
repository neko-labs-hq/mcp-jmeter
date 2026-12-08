package distributed

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeS3 is a minimal in-memory S3-compatible endpoint for tests: path-style
// PUT/GET/HEAD/DELETE + ListObjectsV2. It does not validate SigV4.
type fakeS3 struct {
	mu              sync.Mutex
	objects         map[string]*fakeObj
	conditionalPuts int
}

type fakeObj struct {
	body    []byte
	meta    map[string]string
	modtime time.Time
}

func newFakeS3() *fakeS3 { return &fakeS3{objects: map[string]*fakeObj{}} }

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/")
	// bucket op: list — path is "bucket" or "bucket/" (trailing slash).
	bucketOnly := !strings.Contains(path, "/") || strings.HasSuffix(path, "/") &&
		strings.Count(path, "/") == 1
	if bucketOnly {
		if r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2" {
			f.list(w, r)
			return
		}
		// bucket create/exists
		w.WriteHeader(http.StatusOK)
		return
	}
	key := path[strings.Index(path, "/")+1:]
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Method {
	case http.MethodPut:
		var body []byte
		if strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
			body, _ = dechunkAWS(r.Body)
		} else {
			body, _ = io.ReadAll(r.Body)
		}
		if r.Header.Get("If-None-Match") == "*" {
			f.conditionalPuts++
			if _, exists := f.objects[key]; exists {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
		}
		meta := map[string]string{}
		for k := range r.Header {
			lk := strings.ToLower(k)
			if strings.HasPrefix(lk, "x-amz-meta-") {
				meta[strings.TrimPrefix(lk, "x-amz-meta-")] = r.Header.Get(k)
			}
		}
		f.objects[key] = &fakeObj{body: body, meta: meta, modtime: time.Now()}
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		obj, ok := f.objects[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`<Error><Code>NoSuchKey</Code></Error>`))
			return
		}
		for k, v := range obj.meta {
			w.Header().Set("X-Amz-Meta-"+k, v)
		}
		w.Header().Set("Last-Modified", obj.modtime.UTC().Format(http.TimeFormat))
		w.Header().Set("Content-Length", itoa(len(obj.body)))
		w.Write(obj.body)
	case http.MethodHead:
		obj, ok := f.objects[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		for k, v := range obj.meta {
			w.Header().Set("X-Amz-Meta-"+k, v)
		}
		w.Header().Set("Last-Modified", obj.modtime.UTC().Format(http.TimeFormat))
		w.Header().Set("Content-Length", itoa(len(obj.body)))
		w.WriteHeader(http.StatusOK)
	case http.MethodDelete:
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *fakeS3) list(w http.ResponseWriter, r *http.Request) {
	prefix := r.URL.Query().Get("prefix")
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` +
		`<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
	f.mu.Lock()
	for k, o := range f.objects {
		if strings.HasPrefix(k, prefix) {
			b.WriteString(`<Contents><Key>` + k + `</Key><Size>` +
				itoa(len(o.body)) + `</Size><LastModified>` +
				o.modtime.UTC().Format(time.RFC3339) + `</LastModified></Contents>`)
		}
	}
	f.mu.Unlock()
	b.WriteString(`<IsTruncated>false</IsTruncated></ListBucketResult>`)
	w.Header().Set("Content-Type", "application/xml")
	w.Write([]byte(b.String()))
}

func itoa(n int) string { return strconv.Itoa(n) }

// dechunkAWS decodes aws-chunked streaming bodies:
// "<hexlen>;chunk-signature=...\r\n<data>\r\n" ... "0;chunk-signature=...\r\n\r\n".
func dechunkAWS(r io.Reader) ([]byte, error) {
	var out []byte
	br := bufioReader(r)
	for {
		header, err := br.ReadString('\n')
		if err != nil {
			return out, err
		}
		hexLen, _, _ := strings.Cut(strings.TrimSpace(header), ";")
		n, err := strconv.ParseInt(hexLen, 16, 64)
		if err != nil || n == 0 {
			return out, err
		}
		chunk := make([]byte, n)
		if _, err := io.ReadFull(br, chunk); err != nil {
			return out, err
		}
		out = append(out, chunk...)
		if _, err := br.ReadString('\n'); err != nil { // trailing CRLF
			return out, err
		}
	}
}

func bufioReader(r io.Reader) *bufio.Reader {
	if br, ok := r.(*bufio.Reader); ok {
		return br
	}
	return bufio.NewReader(r)
}

func TestS3ArtifactStoreConcurrentUploadIsImmutable(t *testing.T) {
	fake := newFakeS3()
	srv := httptest.NewServer(fake)
	defer srv.Close()
	store, err := NewS3ArtifactStore(context.Background(), S3Config{
		Endpoint: strings.TrimPrefix(srv.URL, "http://"), Bucket: "test-bucket",
		AccessKey: "ak", SecretKey: "sk", MaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	const key = "inputs/abc/plan.jmx"
	start := make(chan struct{})
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, body := range []string{"first", "second"} {
		wg.Add(1)
		go func(i int, body string) {
			defer wg.Done()
			<-start
			_, errs[i] = store.Put(context.Background(), key, strings.NewReader(body))
		}(i, body)
	}
	close(start)
	wg.Wait()
	successes, conflicts := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrArtifactImmutable):
			conflicts++
		default:
			t.Fatalf("unexpected put error: %v", err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("successes=%d conflicts=%d errs=%v", successes, conflicts, errs)
	}
	fake.mu.Lock()
	conditional := fake.conditionalPuts
	fake.mu.Unlock()
	if conditional == 0 {
		t.Fatal("conditional PUT header was not used")
	}
	body, _, err := store.Open(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	got, _ := io.ReadAll(body)
	if string(got) != "first" && string(got) != "second" {
		t.Fatalf("committed object=%q", got)
	}
}

func TestS3ArtifactStoreRoundTrip(t *testing.T) {
	fake := newFakeS3()
	srv := httptest.NewServer(fake)
	defer srv.Close()
	endpoint := strings.TrimPrefix(srv.URL, "http://")

	store, err := NewS3ArtifactStore(context.Background(), S3Config{
		Endpoint: endpoint, Bucket: "test-bucket",
		AccessKey: "ak", SecretKey: "sk", UseSSL: false, MaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	ref, err := store.Put(context.Background(), "jobs/j1/run.jtl", strings.NewReader("jtl-data"))
	if err != nil {
		t.Fatal(err)
	}
	if ref.SHA256 == "" || ref.Size != 8 {
		t.Fatalf("ref=%+v", ref)
	}
	body, got, err := store.Open(context.Background(), "jobs/j1/run.jtl")
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	data, _ := io.ReadAll(body)
	if string(data) != "jtl-data" || got.SHA256 != ref.SHA256 {
		t.Fatalf("roundtrip: %q sha=%q", data, got.SHA256)
	}
	if err := VerifyArtifact(got, strings.NewReader("jtl-data")); err != nil {
		t.Fatal(err)
	}
	if same, err := store.Put(context.Background(), ref.Key, strings.NewReader("jtl-data")); err != nil || same.SHA256 != ref.SHA256 {
		t.Fatalf("idempotent put: ref=%+v err=%v", same, err)
	}
	if _, err := store.Put(context.Background(), ref.Key, strings.NewReader("different")); !errors.Is(err, ErrArtifactImmutable) {
		t.Fatalf("overwrite err=%v, want ErrArtifactImmutable", err)
	}
	// Missing object → os.ErrNotExist.
	if _, _, err := store.Open(context.Background(), "nope.jtl"); !os.IsNotExist(err) {
		t.Fatalf("missing: %v", err)
	}
	// Oversize rejected before upload.
	if _, err := store.Put(context.Background(), "big", strings.NewReader(strings.Repeat("x", 2<<20))); err == nil {
		t.Fatal("oversize accepted")
	}
	// List + Delete.
	keys, err := store.List(context.Background())
	if err != nil || len(keys) != 1 {
		t.Fatalf("list=%v err=%v", keys, err)
	}
	if err := store.Delete(context.Background(), ref.Key); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Open(context.Background(), ref.Key); !os.IsNotExist(err) {
		t.Fatal("deleted object readable")
	}
	// Ping.
	if err := store.Ping(context.Background()); err != nil {
		t.Fatalf("ping: %v", err)
	}
}
