package distributed

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	pathpkg "path"
	"strings"
	"sync"
)

// Role classifies what an authenticated principal may call.
type Role string

const (
	// RoleWorker may register itself, claim jobs, heartbeat and complete its
	// own jobs, and read/write artifacts. It cannot submit or cancel jobs.
	RoleWorker Role = "worker"
	// RoleSubmitter may submit/cancel/inspect jobs and use artifacts — the
	// role the MCP server authenticates as.
	RoleSubmitter Role = "submitter"
	// RoleAdmin may call every endpoint, including acting as any worker. It
	// exists only for the legacy shared-token mode and local tooling.
	RoleAdmin Role = "admin"
)

// Principal is the authenticated identity attached to a request.
type Principal struct {
	ID   string `json:"id"`
	Role Role   `json:"role"`
}

type principalKey struct{}

func withPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

func principalOf(ctx context.Context) *Principal {
	p, _ := ctx.Value(principalKey{}).(*Principal)
	return p
}

// ErrUnauthorized is returned for missing or invalid credentials.
var ErrUnauthorized = unauthorizedError{}

type unauthorizedError struct{}

func (unauthorizedError) Error() string { return "unauthorized" }

// ErrForbidden is returned when a valid principal lacks the role or identity
// the endpoint requires.
var ErrForbidden = forbiddenError{}

type forbiddenError struct{}

func (forbiddenError) Error() string { return "forbidden" }

// Authenticator maps an HTTP request to a Principal. It deliberately takes the
// full request so an mTLS implementation can read r.TLS peer certificates later
// without changing the job protocol or the middleware.
type Authenticator interface {
	Authenticate(r *http.Request) (*Principal, error)
}

// NoAuth accepts every request. Development only.
type NoAuth struct{}

// Authenticate implements Authenticator.
func (NoAuth) Authenticate(*http.Request) (*Principal, error) {
	return &Principal{ID: "anonymous", Role: RoleAdmin}, nil
}

// TokenAuthenticator is the legacy shared Bearer token. It authenticates as an
// admin principal — a bootstrap boundary for trusted networks. Prefer
// FileAuthenticator with per-worker credentials for anything reachable.
type TokenAuthenticator struct {
	Token string
}

// Authenticate implements Authenticator.
func (a TokenAuthenticator) Authenticate(r *http.Request) (*Principal, error) {
	secret, err := bearerSecret(r)
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare([]byte(secret), []byte(a.Token)) != 1 {
		return nil, ErrUnauthorized
	}
	return &Principal{ID: "shared", Role: RoleAdmin}, nil
}

// bearerSecret returns the raw bearer credential, either "<id>:<secret>" or
// "<secret>" for legacy single-token mode.
func bearerSecret(r *http.Request) (string, error) {
	const prefix = "Bearer "
	value := r.Header.Get("Authorization")
	if len(value) < len(prefix) || !strings.EqualFold(value[:len(prefix)], prefix) {
		return "", ErrUnauthorized
	}
	secret := strings.TrimSpace(value[len(prefix):])
	if secret == "" {
		return "", ErrUnauthorized
	}
	return secret, nil
}

// credentialEntry is one principal record in the credentials file.
type credentialEntry struct {
	// ID may be an exact principal ID or a path.Match-style pattern such as
	// "worker-*" for ephemeral container replicas. Patterns are bearer-only
	// and should be replaced with mTLS for stronger per-instance identity.
	ID     string `json:"id"`
	Role   Role   `json:"role"`
	Secret string `json:"secret"`
	// SHA256 may replace Secret so the file does not carry plaintext.
	SHA256 string `json:"sha256,omitempty"`
	// TLS allows this principal to authenticate via a verified client
	// certificate whose CN (or URI SAN) equals ID. Exactly one of
	// secret/sha256/tls must be set.
	TLS bool `json:"tls,omitempty"`
}

// FileAuthenticator authenticates `Authorization: Bearer <id>:<secret>`
// against a JSON credentials file. The file content is fingerprinted on each
// authentication, so rotation and revocation work even when the filesystem
// preserves mtime. Secrets are never logged.
//
// File format:
//
//	{"principals": [
//	  {"id":"worker-1","role":"worker","secret":"s3cr3t"},
//	  {"id":"mcp","role":"submitter","secret":"..."}
//	]}
type FileAuthenticator struct {
	Path string

	mu          sync.Mutex
	creds       map[string]credentialEntry
	contentHash [sha256.Size]byte
	hasHash     bool
}

// Authenticate implements Authenticator. When the connection carries a
// verified client certificate (TLS with RequireAndVerifyClientCert), the cert
// CN/URI-SAN is the principal identity and the entry must have tls:true —
// bearer secrets are ignored on mTLS connections. Otherwise the bearer
// <id>:<secret> path applies.
func (a *FileAuthenticator) Authenticate(r *http.Request) (*Principal, error) {
	if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
		return a.authenticateCert(r.TLS.PeerCertificates[0])
	}
	return a.authenticateBearer(r)
}

func (a *FileAuthenticator) authenticateCert(cert *x509.Certificate) (*Principal, error) {
	id := CertIdentity(cert)
	if id == "" {
		return nil, ErrUnauthorized
	}
	creds, err := a.credentials()
	if err != nil {
		return nil, err
	}
	entry, ok := creds[id]
	if !ok || !entry.TLS {
		return nil, ErrUnauthorized
	}
	return &Principal{ID: id, Role: entry.Role}, nil
}

// CertIdentity prefers the last URI-SAN path segment (spiffe-style
// "spiffe://domain/worker/w1" -> "w1"), falls back to CN, then DNS SAN.
func CertIdentity(cert *x509.Certificate) string {
	for _, u := range cert.URIs {
		if seg := u.Path[strings.LastIndex(u.Path, "/")+1:]; seg != "" {
			return seg
		}
	}
	if cert.Subject.CommonName != "" {
		return cert.Subject.CommonName
	}
	if len(cert.DNSNames) > 0 {
		return cert.DNSNames[0]
	}
	return ""
}

func (a *FileAuthenticator) authenticateBearer(r *http.Request) (*Principal, error) {
	secret, err := bearerSecret(r)
	if err != nil {
		return nil, err
	}
	id, token, found := strings.Cut(secret, ":")
	if !found || id == "" || token == "" {
		return nil, fmt.Errorf("%w: credential phải có dạng <id>:<secret>", ErrUnauthorized)
	}
	creds, err := a.credentials()
	if err != nil {
		return nil, err
	}
	entry, ok := creds[id]
	if !ok {
		var matched credentialEntry
		matches := 0
		for pattern, candidate := range creds {
			if !strings.ContainsAny(pattern, "*?[") {
				continue
			}
			if matchedPattern, matchErr := pathpkg.Match(pattern, id); matchErr == nil && matchedPattern {
				matched = candidate
				matches++
			}
		}
		if matches != 1 {
			return nil, ErrUnauthorized
		}
		entry = matched
	}
	if !secretMatches(entry, token) {
		return nil, ErrUnauthorized
	}
	role := entry.Role
	if role != RoleWorker && role != RoleSubmitter && role != RoleAdmin {
		return nil, ErrUnauthorized
	}
	return &Principal{ID: id, Role: role}, nil
}

func secretMatches(entry credentialEntry, token string) bool {
	if entry.SHA256 != "" {
		sum := sha256.Sum256([]byte(token))
		got := make([]byte, sha256.Size*2)
		hexEncode(got, sum[:])
		return subtle.ConstantTimeCompare(got, []byte(strings.ToLower(entry.SHA256))) == 1
	}
	return subtle.ConstantTimeCompare([]byte(entry.Secret), []byte(token)) == 1
}

const hexDigits = "0123456789abcdef"

func hexEncode(dst, src []byte) {
	for i, b := range src {
		dst[i*2] = hexDigits[b>>4]
		dst[i*2+1] = hexDigits[b&0x0f]
	}
}

func (a *FileAuthenticator) credentials() (map[string]credentialEntry, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	data, err := os.ReadFile(a.Path)
	if err != nil {
		return nil, fmt.Errorf("auth file: %w", err)
	}
	digest := sha256.Sum256(data)
	if a.creds != nil && a.hasHash && subtle.ConstantTimeCompare(digest[:], a.contentHash[:]) == 1 {
		return a.creds, nil
	}
	var doc struct {
		Principals []credentialEntry `json:"principals"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse auth file: %w", err)
	}
	creds := make(map[string]credentialEntry, len(doc.Principals))
	for _, e := range doc.Principals {
		if e.ID == "" {
			return nil, errors.New("auth file: principal id is required")
		}
		if e.Role != RoleWorker && e.Role != RoleSubmitter && e.Role != RoleAdmin {
			return nil, fmt.Errorf("auth file: principal %q has invalid role %q", e.ID, e.Role)
		}
		if strings.ContainsAny(e.ID, "*?[") {
			if e.Role != RoleWorker || e.TLS {
				return nil, fmt.Errorf("auth file: wildcard principal %q must be a bearer worker", e.ID)
			}
			if _, err := pathpkg.Match(e.ID, "worker-probe"); err != nil {
				return nil, fmt.Errorf("auth file: principal %q has invalid pattern", e.ID)
			}
		}
		methods := 0
		if e.Secret != "" {
			methods++
		}
		if e.SHA256 != "" {
			methods++
		}
		if e.TLS {
			methods++
		}
		if methods != 1 {
			return nil, fmt.Errorf("auth file: principal %q must set exactly one of secret, sha256, or tls", e.ID)
		}
		if e.SHA256 != "" {
			decoded, err := hex.DecodeString(e.SHA256)
			if err != nil || len(decoded) != sha256.Size {
				return nil, fmt.Errorf("auth file: principal %q has invalid sha256", e.ID)
			}
		}
		if _, exists := creds[e.ID]; exists {
			return nil, fmt.Errorf("auth file: duplicate principal %q", e.ID)
		}
		creds[e.ID] = e
	}
	a.creds = creds
	a.contentHash = digest
	a.hasHash = true
	return creds, nil
}

// hasRole reports whether p may act as one of the allowed roles.
func hasRole(p *Principal, allowed ...Role) bool {
	if p == nil {
		return true // no authenticator configured → development mode
	}
	for _, role := range allowed {
		if p.Role == role || p.Role == RoleAdmin {
			return true
		}
	}
	return false
}

// canActAsWorker reports whether p may operate on worker identity id.
// A worker principal can only touch its own record; admin is unrestricted
// (legacy shared-token compatibility).
func canActAsWorker(p *Principal, id string) bool {
	if p == nil {
		return true
	}
	if p.Role == RoleAdmin {
		return true
	}
	return p.Role == RoleWorker && p.ID == id
}

// authorizeJob reports whether p may inspect or mutate job. Submitters are
// confined to jobs they created; admin keeps the legacy shared-token
// behaviour. A nil principal means no authenticator is configured and the
// coordinator is in loopback development mode.
func authorizeJob(p *Principal, job *Job) bool {
	if p == nil || p.Role == RoleAdmin {
		return true
	}
	return p.Role == RoleSubmitter && job != nil && job.Submitter == p.ID
}

// authorizeInputUpload reports whether p may submit a job that references
// key. A submitter may only schedule its own tenant-prefixed inputs, so it
// cannot make a worker execute another tenant's JMX.
func authorizeInputUpload(p *Principal, key string) bool {
	if p == nil || p.Role == RoleAdmin {
		return true
	}
	return p.Role == RoleSubmitter && isInputKeyFor(key, p.ID)
}
