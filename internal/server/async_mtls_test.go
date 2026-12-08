package server

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neko-labs-hq/mcp-jmeter/internal/distributed"
)

type mcpTestPKI struct {
	caKey  *rsa.PrivateKey
	caCert *x509.Certificate
	caPath string
	dir    string
}

func newMCPTestPKI(t *testing.T) *mcpTestPKI {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "mcp-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	caPath := filepath.Join(dir, "ca.crt")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return &mcpTestPKI{caKey: key, caCert: cert, caPath: caPath, dir: dir}
}

func (p *mcpTestPKI) issue(t *testing.T, cn string, server bool, serial int64) (string, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	usage := x509.ExtKeyUsageClientAuth
	if server {
		usage = x509.ExtKeyUsageServerAuth
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{usage},
	}
	if server {
		tmpl.DNSNames = []string{"localhost"}
		tmpl.IPAddresses = []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, p.caCert, &key.PublicKey, p.caKey)
	if err != nil {
		t.Fatal(err)
	}
	certPath := filepath.Join(p.dir, cn+".crt")
	keyPath := filepath.Join(p.dir, cn+".key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func TestAsyncSubmitterMTLSFlowAndErrors(t *testing.T) {
	pki := newMCPTestPKI(t)
	srvCert, srvKey := pki.issue(t, "localhost", true, 2)
	subCert, subKey := pki.issue(t, "mcp-sub", false, 3)
	rogueCert, rogueKey := pki.issue(t, "rogue", false, 4)

	credsPath := filepath.Join(t.TempDir(), "creds.json")
	credsData, _ := json.Marshal(map[string]any{
		"principals": []map[string]any{
			{"id": "mcp-sub", "role": "submitter", "tls": true},
		},
	})
	if err := os.WriteFile(credsPath, credsData, 0o600); err != nil {
		t.Fatal(err)
	}

	artRoot := filepath.Join(t.TempDir(), "artifacts")
	artifacts, err := distributed.NewFileArtifactStore(artRoot, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	coord := distributed.NewCoordinator(distributed.NewMemoryStore(time.Minute))
	coord.Artifacts = artifacts
	coord.Authenticator = &distributed.FileAuthenticator{Path: credsPath}

	tlsCfg, err := distributed.ServerTLSConfig(srvCert, srvKey, pki.caPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(coord.Handler())
	srv.TLS = tlsCfg
	srv.StartTLS()
	defer srv.Close()

	workdir := t.TempDir()
	jmxPath := filepath.Join(workdir, "plan.jmx")
	if err := os.WriteFile(jmxPath, []byte(`<jmeterTestPlan version="1.2"/>`), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("JMETER_MCP_WORKDIR", workdir)
	t.Setenv("JMETER_COORDINATOR_URL", srv.URL)
	t.Setenv("JMETER_COORDINATOR_TOKEN", "")
	t.Setenv("JMETER_COORDINATOR_PRINCIPAL_ID", "")
	t.Setenv("JMETER_MCP_TLS_CA", pki.caPath)
	t.Setenv("JMETER_MCP_TLS_CERT", subCert)
	t.Setenv("JMETER_MCP_TLS_KEY", subKey)

	sub := SubmitTest(map[string]any{"jmx_file": "plan.jmx"})
	if ok, _ := sub["ok"].(bool); !ok {
		t.Fatalf("SubmitTest via mTLS failed: %v", sub)
	}
	jobID := fmt.Sprint(sub["job_id"])
	if jobID == "" {
		t.Fatalf("missing job_id: %v", sub)
	}
	rawArt, _ := json.Marshal(sub["artifact"])
	var art distributed.ArtifactRef
	if err := json.Unmarshal(rawArt, &art); err != nil {
		t.Fatal(err)
	}
	wantPrefix := "inputs/" + distributed.InputNamespace("mcp-sub") + "/"
	if !strings.HasPrefix(art.Key, wantPrefix) {
		t.Fatalf("artifact key = %q, want prefix %q", art.Key, wantPrefix)
	}

	st := GetStatus(map[string]any{"job_id": jobID})
	if ok, _ := st["ok"].(bool); !ok || fmt.Sprint(st["status"]) != "queued" {
		t.Fatalf("GetStatus via mTLS: %v", st)
	}
	can := CancelTest(map[string]any{"job_id": jobID})
	canJob, _ := can["job"].(*distributed.Job)
	if ok, _ := can["ok"].(bool); !ok || canJob == nil || canJob.Status != distributed.StatusCancelled {
		t.Fatalf("CancelTest via mTLS: %v", can)
	}

	// Unauthorized cert (valid CA, not listed in credentials.json) -> fail closed.
	t.Setenv("JMETER_MCP_TLS_CERT", rogueCert)
	t.Setenv("JMETER_MCP_TLS_KEY", rogueKey)
	if bad := SubmitTest(map[string]any{"jmx_file": "plan.jmx"}); bad["ok"] == true {
		t.Fatalf("unauthorized mTLS cert should fail: %v", bad)
	}

	// Fail-closed config checks: cert/key without CA, and cert without key.
	t.Setenv("JMETER_MCP_TLS_CA", "")
	t.Setenv("JMETER_MCP_TLS_CERT", subCert)
	t.Setenv("JMETER_MCP_TLS_KEY", subKey)
	if _, err := coordinatorClient(); err == nil {
		t.Fatal("expected error when JMETER_MCP_TLS_CA is missing")
	}

	t.Setenv("JMETER_MCP_TLS_CA", pki.caPath)
	t.Setenv("JMETER_MCP_TLS_KEY", "")
	if _, err := coordinatorClient(); err == nil {
		t.Fatal("expected error when JMETER_MCP_TLS_KEY is missing")
	}
}
