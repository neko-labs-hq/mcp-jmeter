// mcp-jmeter-coordinator runs the distributed job API.
//
// Production mode: set JMETER_COORDINATOR_DB to a SQLite path and
// JMETER_COORDINATOR_AUTH_FILE to a per-worker credentials file. Without a DB
// path it falls back to the in-memory development store; without an auth file
// it accepts the legacy shared JMETER_COORDINATOR_TOKEN, or nothing at all
// (loopback development).
package main

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/neko-labs-hq/mcp-jmeter/internal/distributed"
)

func envInt(name string, fallback int) int {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		log.Printf("%s=%q không hợp lệ, dùng %d", name, raw, fallback)
		return fallback
	}
	return n
}

func buildAuthenticator() distributed.Authenticator {
	if path := os.Getenv("JMETER_COORDINATOR_AUTH_FILE"); path != "" {
		return &distributed.FileAuthenticator{Path: path}
	}
	if tok := os.Getenv("JMETER_COORDINATOR_TOKEN"); tok != "" {
		log.Printf("warning: dùng shared JMETER_COORDINATOR_TOKEN (admin role) — " +
			"production nên đặt JMETER_COORDINATOR_AUTH_FILE cho per-worker credentials")
		return distributed.TokenAuthenticator{Token: tok}
	}
	log.Printf("warning: không có auth (JMETER_COORDINATOR_AUTH_FILE/" +
		"JMETER_COORDINATOR_TOKEN chưa đặt) — chỉ nên dùng trên loopback")
	return nil
}

// expireLeasesTick runs one pass to reclaim expired leases. Storage errors are
// logged and NOT counted in the metric — the counter only tracks actually
// processed jobs so metrics do not report expirations while the DB is failing.
func expireLeasesTick(store distributed.Store, metrics *distributed.Metrics, now time.Time) {
	expired, err := store.ExpireLeases(now)
	if err != nil {
		slog.Error("lease.expire", "error", err.Error())
		return
	}
	if expired > 0 {
		metrics.LeaseExpired(expired)
		slog.Info("lease.expired", "jobs", expired)
	}
}

func buildStore(lease time.Duration) (distributed.Store, func(), error) {
	if dbPath := os.Getenv("JMETER_COORDINATOR_DB"); dbPath != "" {
		s, err := distributed.OpenSQLiteStore(dbPath, lease)
		if err != nil {
			return nil, nil, err
		}
		return s, func() { s.Close() }, nil
	}
	log.Printf("JMETER_COORDINATOR_DB chưa đặt — dùng in-memory store " +
		"(restart mất queue; chỉ cho development)")
	return distributed.NewMemoryStore(lease), func() {}, nil
}

func main() {
	log.SetOutput(os.Stderr)
	slogger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	slog.SetDefault(slogger)

	addr := os.Getenv("JMETER_COORDINATOR_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8090"
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		log.Fatalf("JMETER_COORDINATOR_ADDR=%q không hợp lệ: %v", addr, err)
	}
	auth := buildAuthenticator()
	if auth == nil && !distributed.IsLoopbackAddr(addr) {
		allowInsecure := strings.EqualFold(strings.TrimSpace(
			os.Getenv("JMETER_COORDINATOR_ALLOW_INSECURE")), "1") ||
			strings.EqualFold(strings.TrimSpace(
				os.Getenv("JMETER_COORDINATOR_ALLOW_INSECURE")), "true")
		if !allowInsecure {
			log.Fatalf("từ chối bind %s mà không có auth: đặt "+
				"JMETER_COORDINATOR_AUTH_FILE (khuyến nghị) hoặc "+
				"JMETER_COORDINATOR_TOKEN, hoặc đặt "+
				"JMETER_COORDINATOR_ALLOW_INSECURE=1 để chấp nhận rủi ro", addr)
		}
		log.Printf("warning: bind %s KHÔNG có auth vì "+
			"JMETER_COORDINATOR_ALLOW_INSECURE=1 — không dùng cấu hình này "+
			"cho môi trường nhiều tenant", addr)
	}
	leaseDuration := time.Duration(envInt("JMETER_COORDINATOR_LEASE_SEC", 30)) * time.Second
	maxAttempts := envInt("JMETER_COORDINATOR_MAX_ATTEMPTS", 3)
	globalQuota := envInt("JMETER_COORDINATOR_GLOBAL_QUOTA", 0)
	submitterQuota := envInt("JMETER_COORDINATOR_SUBMITTER_QUOTA", 0)

	store, closeStore, err := buildStore(leaseDuration)
	if err != nil {
		log.Fatalf("store: %v", err)
	}
	defer closeStore()
	if ms, ok := store.(*distributed.MemoryStore); ok {
		ms.SetMaxAttempts(maxAttempts)
		ms.SetGlobalQuota(globalQuota)
		ms.SetSubmitterQuota(submitterQuota)
	} else if ss, ok := store.(*distributed.SQLiteStore); ok {
		ss.SetMaxAttempts(maxAttempts)
		ss.SetGlobalQuota(globalQuota)
		ss.SetSubmitterQuota(submitterQuota)
	}

	maxMB := envInt("JMETER_COORDINATOR_MAX_ARTIFACT_MB", 512)
	// Artifact backend: S3-compatible (shared, multi-worker) when
	// JMETER_COORDINATOR_S3_ENDPOINT is set; otherwise local filesystem.
	var artifacts distributed.AdminArtifactStore
	if s3Endpoint := os.Getenv("JMETER_COORDINATOR_S3_ENDPOINT"); s3Endpoint != "" {
		s3Store, err := distributed.NewS3ArtifactStore(context.Background(),
			distributed.S3Config{
				Endpoint:  s3Endpoint,
				Bucket:    os.Getenv("JMETER_COORDINATOR_S3_BUCKET"),
				AccessKey: os.Getenv("JMETER_COORDINATOR_S3_ACCESS_KEY"),
				SecretKey: os.Getenv("JMETER_COORDINATOR_S3_SECRET_KEY"),
				Region:    os.Getenv("JMETER_COORDINATOR_S3_REGION"),
				UseSSL:    os.Getenv("JMETER_COORDINATOR_S3_USE_SSL") != "false",
				Prefix:    os.Getenv("JMETER_COORDINATOR_S3_PREFIX"),
				MaxBytes:  int64(maxMB) << 20,
			})
		if err != nil {
			log.Fatalf("s3 artifact store: %v", err)
		}
		artifacts = s3Store
		slogger.Info("coordinator.artifacts", "backend", "s3",
			"endpoint", s3Endpoint, "bucket", os.Getenv("JMETER_COORDINATOR_S3_BUCKET"))
	} else {
		artifactRoot := os.Getenv("JMETER_COORDINATOR_ARTIFACT_ROOT")
		if artifactRoot == "" {
			artifactRoot = filepath.Join(".", "jmeter_artifacts")
		}
		fs, err := distributed.NewFileArtifactStore(artifactRoot, int64(maxMB)<<20)
		if err != nil {
			log.Fatalf("artifact store: %v", err)
		}
		artifacts = fs
		slogger.Info("coordinator.artifacts", "backend", "file", "root", artifactRoot)
	}

	coordinator := distributed.NewCoordinator(store)
	coordinator.Artifacts = artifacts
	coordinator.Authenticator = auth
	if rate := envInt("JMETER_COORDINATOR_SUBMIT_RATE", 0); rate > 0 {
		coordinator.SubmitRateLimiter = distributed.NewRateLimiter(rate)
		slogger.Info("coordinator.submit_rate", "per_minute", rate)
	}
	coordinator.Logger = func(event string, attrs ...any) {
		slogger.Info(event, attrs...)
	}

	server := &http.Server{
		Addr:              addr,
		Handler:           coordinator.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		// ReadTimeout/WriteTimeout are 0 because artifact bodies stream for
		// minutes. Coordinator.Handler applies per-chunk idle deadlines
		// (Coordinator.IdleTimeout, default 60s) instead of a total cap.
		ReadTimeout:  0,
		WriteTimeout: 0,
		IdleTimeout:  60 * time.Second,
	}
	// TLS + optional mTLS: cert/key enables TLS; adding CLIENT_CA enables
	// RequireAndVerifyClientCert — worker identity comes from the cert, not bearer token.
	certFile := os.Getenv("JMETER_COORDINATOR_TLS_CERT")
	keyFile := os.Getenv("JMETER_COORDINATOR_TLS_KEY")
	clientCA := os.Getenv("JMETER_COORDINATOR_TLS_CLIENT_CA")
	tlsOn := certFile != "" || keyFile != ""
	if tlsOn {
		cfg, err := distributed.ServerTLSConfig(certFile, keyFile, clientCA)
		if err != nil {
			log.Fatalf("TLS config: %v", err)
		}
		server.TLSConfig = cfg
		if clientCA != "" {
			slogger.Info("coordinator.mtls", "client_ca", clientCA)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		ticker := time.NewTicker(leaseDuration / 2)
		defer ticker.Stop()
		for {
			select {
			case now := <-ticker.C:
				expireLeasesTick(store, coordinator.Metrics, now)
			case <-ctx.Done():
				return
			}
		}
	}()

	// Artifact retention: 0 hours disables cleanup.
	if hours := envInt("JMETER_COORDINATOR_ARTIFACT_RETENTION_HOURS", 0); hours > 0 {
		go func() {
			ticker := time.NewTicker(time.Hour)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					cutoff := time.Now().Add(-time.Duration(hours) * time.Hour)
					removed, err := artifacts.CleanupOlderThan(context.Background(), cutoff)
					if err != nil {
						slogger.Error("artifact.cleanup", "error", err.Error())
					} else if len(removed) > 0 {
						slogger.Info("artifact.cleanup", "removed", len(removed))
					}
				case <-ctx.Done():
					return
				}
			}
		}()
	}

	errCh := make(chan error, 1)
	go func() {
		slogger.Info("coordinator.listening", "addr", addr, "tls", tlsOn,
			"store", storeType(store), "lease_sec", int(leaseDuration.Seconds()))
		if tlsOn {
			errCh <- server.ListenAndServeTLS("", "")
		} else {
			errCh <- server.ListenAndServe()
		}
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			slogger.Error("coordinator.shutdown", "error", err.Error())
		}
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("coordinator: %v", err)
		}
		stop()
	}
}

func storeType(s distributed.Store) string {
	switch s.(type) {
	case *distributed.SQLiteStore:
		return "sqlite"
	case *distributed.MemoryStore:
		return "memory"
	default:
		return "custom"
	}
}
