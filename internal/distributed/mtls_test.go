package distributed

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type testPKI struct {
	caKey  *rsa.PrivateKey
	caCert *x509.Certificate
	caPEM  []byte
	dir    string
}

func newTestPKI(t *testing.T) *testPKI {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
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
	cert, _ := x509.ParseCertificate(der)
	p := &testPKI{caKey: key, caCert: cert, dir: t.TempDir()}
	p.caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return p
}

// issue creates a keypair and CA-signed cert; server toggles ExtKeyUsage.
func (p *testPKI) issue(t *testing.T, cn string, server bool, serial int64) (certPath, keyPath string) {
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
	certPath = filepath.Join(p.dir, cn+".crt")
	keyPath = filepath.Join(p.dir, cn+".key")
	certOut, _ := os.Create(certPath)
	pem.Encode(certOut, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	certOut.Close()
	keyOut, _ := os.OpenFile(keyPath, os.O_WRONLY|os.O_CREATE, 0o600)
	pem.Encode(keyOut, &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	keyOut.Close()
	return certPath, keyPath
}

func (p *testPKI) writeCA(t *testing.T) string {
	t.Helper()
	path := filepath.Join(p.dir, "ca.crt")
	if err := os.WriteFile(path, p.caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func mtlsCreds(t *testing.T, entries ...credentialEntry) *FileAuthenticator {
	t.Helper()
	doc := map[string]any{"principals": entries}
	data, _ := json.Marshal(doc)
	path := filepath.Join(t.TempDir(), "creds.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return &FileAuthenticator{Path: path}
}

func TestMTLSWorkerIdentity(t *testing.T) {
	pki := newTestPKI(t)
	caPath := pki.writeCA(t)
	srvCert, srvKey := pki.issue(t, "localhost", true, 2)
	w1Cert, w1Key := pki.issue(t, "w1", false, 3)
	evilCert, evilKey := pki.issue(t, "rogue", false, 4)

	auth := mtlsCreds(t,
		credentialEntry{ID: "w1", Role: RoleWorker, TLS: true},
		credentialEntry{ID: "mcp", Role: RoleSubmitter, Secret: "sub"},
		credentialEntry{ID: "w2", Role: RoleWorker, TLS: true},
	)
	c := NewCoordinator(nil)
	c.Authenticator = auth
	server := httptest.NewUnstartedServer(c.Handler())
	tlsCfg, err := ServerTLSConfig(srvCert, srvKey, caPath)
	if err != nil {
		t.Fatal(err)
	}
	server.TLS = tlsCfg
	server.StartTLS()
	defer server.Close()

	// w1 cert registers and claims using identity from CN without a bearer token.
	w1HTTP, err := NewMTLSHTTPClient(w1Cert, w1Key, caPath)
	if err != nil {
		t.Fatal(err)
	}
	w1 := &Client{BaseURL: server.URL, HTTPClient: w1HTTP}
	worker, err := w1.Register(t.Context(), RegisterWorkerRequest{
		Capabilities: WorkerCapabilities{Slots: 1},
	})
	if err != nil {
		t.Fatalf("w1 register over mTLS: %v", err)
	}
	if worker.ID != "w1" {
		t.Fatalf("worker id=%q — identity phải lấy từ cert CN", worker.ID)
	}
	// Worker with a valid cert but no credential entry gets 401.
	evilHTTP, err := NewMTLSHTTPClient(evilCert, evilKey, caPath)
	if err != nil {
		t.Fatal(err)
	}
	evil := &Client{BaseURL: server.URL, HTTPClient: evilHTTP}
	if _, err := evil.Register(t.Context(), RegisterWorkerRequest{}); HTTPStatus(err) != http.StatusUnauthorized {
		t.Fatalf("rogue cert register: %v", err)
	}
	// w1 cert cannot impersonate w2; claiming under w2's path returns 403.
	if _, err := w1.Claim(t.Context(), "w2"); HTTPStatus(err) != http.StatusForbidden {
		t.Fatalf("w1 claim as w2: %v", err)
	}
	// Missing client cert causes the server to reject the TLS handshake.
	plainHTTP, err := NewMTLSHTTPClient("", "", caPath)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := plainHTTP.Get(server.URL + "/healthz")
	if err == nil {
		resp.Body.Close()
		t.Fatalf("no-cert request phải fail handshake, got status=%d", resp.StatusCode)
	}
}

func TestMTLSRevocationViaCredsFile(t *testing.T) {
	pki := newTestPKI(t)
	caPath := pki.writeCA(t)
	srvCert, srvKey := pki.issue(t, "localhost", true, 10)
	w1Cert, w1Key := pki.issue(t, "w1", false, 11)

	dir := t.TempDir()
	credsPath := filepath.Join(dir, "creds.json")
	writeEntries := func(entries ...credentialEntry) {
		data, _ := json.Marshal(map[string]any{"principals": entries})
		if err := os.WriteFile(credsPath, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeEntries(credentialEntry{ID: "w1", Role: RoleWorker, TLS: true})

	c := NewCoordinator(nil)
	c.Authenticator = &FileAuthenticator{Path: credsPath}
	server := httptest.NewUnstartedServer(c.Handler())
	tlsCfg, _ := ServerTLSConfig(srvCert, srvKey, caPath)
	server.TLS = tlsCfg
	server.StartTLS()
	defer server.Close()

	w1HTTP, _ := NewMTLSHTTPClient(w1Cert, w1Key, caPath)
	w1 := &Client{BaseURL: server.URL, HTTPClient: w1HTTP}
	if _, err := w1.Register(t.Context(), RegisterWorkerRequest{}); err != nil {
		t.Fatalf("register trước revoke: %v", err)
	}
	// Revoke by removing the entry; fingerprint reload detects it even if mtime is unchanged.
	writeEntries()
	if _, err := w1.Claim(t.Context(), "w1"); HTTPStatus(err) != http.StatusUnauthorized {
		t.Fatalf("revoked cert claim: %v", err)
	}
}
