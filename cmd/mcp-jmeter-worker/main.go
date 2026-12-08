// mcp-jmeter-worker runs a polling worker against a coordinator.
//
// Identity: JMETER_WORKER_ID + JMETER_WORKER_SECRET (per-worker credential,
// sent as "Bearer <id>:<secret>"). JMETER_COORDINATOR_TOKEN still works with a
// legacy shared-token coordinator but is deprecated.
package main

import (
	"context"
	"encoding/json"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/neko-labs-hq/mcp-jmeter/internal/distributed"
)

func envInt(name string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(name)))
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func main() {
	log.SetOutput(os.Stderr)
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	baseURL := os.Getenv("JMETER_COORDINATOR_URL")
	if baseURL == "" {
		log.Fatal("JMETER_COORDINATOR_URL chưa được đặt")
	}
	workerID := os.Getenv("JMETER_WORKER_ID")
	if workerID == "" {
		hostname, _ := os.Hostname()
		workerID = os.Getenv("JMETER_WORKER_ID_PREFIX") + hostname
	}
	// Per-worker credential: Bearer "<id>:<secret>". Never logged.
	token := os.Getenv("JMETER_COORDINATOR_TOKEN")
	if secret := os.Getenv("JMETER_WORKER_SECRET"); secret != "" {
		token = workerID + ":" + secret
	}
	slots := envInt("JMETER_WORKER_SLOTS", 1)
	client := &distributed.Client{BaseURL: baseURL, Token: token}
	// mTLS: client cert proves worker identity; CA bundle verifies the
	// coordinator. When TLS_* is set, a bearer token is no longer required.
	if caFile := os.Getenv("JMETER_WORKER_TLS_CA"); caFile != "" {
		hc, err := distributed.NewMTLSHTTPClient(
			os.Getenv("JMETER_WORKER_TLS_CERT"), os.Getenv("JMETER_WORKER_TLS_KEY"), caFile)
		if err != nil {
			log.Fatalf("worker TLS: %v", err)
		}
		client.HTTPClient = hc
	}
	artifactTimeout := time.Duration(envInt("JMETER_WORKER_ARTIFACT_TIMEOUT_SEC", 300)) * time.Second
	artifacts := &distributed.HTTPArtifactStore{Client: client, Timeout: artifactTimeout}
	allowUnsafe := strings.EqualFold(strings.TrimSpace(os.Getenv("JMETER_WORKER_ALLOW_UNSAFE_JMX")), "1") ||
		strings.EqualFold(strings.TrimSpace(os.Getenv("JMETER_WORKER_ALLOW_UNSAFE_JMX")), "true")
	executor := &distributed.JMeterExecutor{
		Artifacts:   artifacts,
		WorkRoot:    os.Getenv("JMETER_WORKER_WORKDIR"),
		JMeterBin:   os.Getenv("JMETER_BIN"),
		MaxBytes:    int64(envInt("JMETER_WORKER_MAX_ARTIFACT_MB", 512)) << 20,
		AllowUnsafe: allowUnsafe,
	}
	if allowUnsafe {
		slog.Warn("worker.unsafe_jmx", "message",
			"JMETER_WORKER_ALLOW_UNSAFE_JMX bật: worker sẽ chạy JSR223/BeanShell/SystemSampler. "+
				"Chỉ dùng khi mọi submitter đều tin cậy.")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	stats := &distributed.WorkerStats{}
	// Optional worker-side metrics/health listener (Prometheus scrape target).
	if metricsAddr := os.Getenv("JMETER_WORKER_METRICS_ADDR"); metricsAddr != "" {
		mux := http.NewServeMux()
		mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		})
		mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; version=0.0.4")
			stats.WritePrometheus(w)
		})
		metricsServer := &http.Server{Addr: metricsAddr, Handler: mux,
			ReadHeaderTimeout: 5 * time.Second}
		ln, err := net.Listen("tcp", metricsAddr)
		if err != nil {
			log.Fatalf("worker metrics listener %q: %v", metricsAddr, err)
		}
		go func() {
			<-ctx.Done()
			_ = metricsServer.Close()
		}()
		go func() {
			slog.Info("worker.metrics", "addr", metricsAddr)
			if err := metricsServer.Serve(ln); err != nil &&
				err != http.ErrServerClosed {
				slog.Error("worker.metrics", "error", err.Error())
			}
		}()
	}
	err := (&distributed.Agent{
		Client: client,
		Stats:  stats,
		Registration: distributed.RegisterWorkerRequest{ID: workerID, Capabilities: distributed.WorkerCapabilities{
			OS: runtime.GOOS, Arch: runtime.GOARCH, Slots: slots,
			JMeterVersion: os.Getenv("JMETER_WORKER_VERSION"),
			Plugins:       strings.Split(os.Getenv("JMETER_WORKER_PLUGINS"), ","),
		}},
		Execute:           executor.Execute,
		PollInterval:      time.Duration(envInt("JMETER_WORKER_POLL_SEC", 2)) * time.Second,
		HeartbeatInterval: time.Duration(envInt("JMETER_WORKER_HEARTBEAT_SEC", 5)) * time.Second,
		Logger: func(event string, attrs ...any) {
			slog.Info(event, attrs...)
		},
	}).Run(ctx)
	if err != nil && ctx.Err() == nil {
		log.Fatalf("worker: %v", err)
	}
}
