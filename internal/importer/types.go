// Package importer converts cURL, OpenAPI/Swagger, and HAR 1.2 inputs into
// normalized prepare_test_plan request specifications.
package importer

import (
	"encoding/json"
	"fmt"
	"net/url"
	pathpkg "path"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// MaxSourceBytes caps imported specification size to prevent memory exhaustion.
const MaxSourceBytes = 10 * 1024 * 1024

// DefaultMaxRequests and MaxRequestsCeiling bound imported request counts.
const (
	DefaultMaxRequests = 25
	MaxRequestsCeiling = 100
)

// Options configures how Import parses and filters source definitions.
type Options struct {
	Format         string
	BaseURL        string
	RedactSecrets  bool
	ExcludeStatic  bool
	IncludePaths   []string
	IncludeMethods []string
	MaxRequests    int
}

// DefaultOptions returns safe defaults matching the MCP tool schema.
func DefaultOptions() Options {
	return Options{
		Format:        "auto",
		RedactSecrets: true,
		ExcludeStatic: true,
		MaxRequests:   DefaultMaxRequests,
	}
}

// Result is the normalized output passed into prepare_test_plan.
type Result struct {
	Format          string
	BaseURL         string
	Requests        []map[string]any
	UserVariables   map[string]string
	Warnings        []string
	RedactedSecrets []string
	SkippedEntries  int
	SkippedReasons  []string
}

// Import parses raw text (cURL, OpenAPI/Swagger, or HAR 1.2) and returns normalized requests.
func Import(raw string, opts Options) (*Result, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("source must not be empty")
	}
	if len(raw) > MaxSourceBytes {
		return nil, fmt.Errorf("source exceeds maximum size of %d bytes", MaxSourceBytes)
	}

	if opts.MaxRequests <= 0 {
		opts.MaxRequests = DefaultMaxRequests
	}
	if opts.MaxRequests > MaxRequestsCeiling {
		opts.MaxRequests = MaxRequestsCeiling
	}

	format := strings.ToLower(strings.TrimSpace(opts.Format))
	if format == "" || format == "auto" {
		detected, err := detectFormat(raw)
		if err != nil {
			return nil, err
		}
		format = detected
	}

	switch format {
	case "curl":
		return importCurl(raw, opts)
	case "openapi":
		return importOpenAPI(raw, opts)
	case "har":
		return importHAR(raw, opts)
	default:
		return nil, fmt.Errorf("unsupported import format %q: expected auto, curl, openapi, or har", opts.Format)
	}
}

func detectFormat(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "{") {
		var doc map[string]any
		if err := json.Unmarshal([]byte(trimmed), &doc); err == nil {
			if logObj, ok := doc["log"].(map[string]any); ok {
				if _, ok := logObj["entries"]; ok {
					return "har", nil
				}
			}
			if hasOpenAPIShape(doc) {
				return "openapi", nil
			}
		}
	}

	for _, line := range strings.Split(trimmed, "\n") {
		l := strings.TrimSpace(line)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		if l == "curl" || strings.HasPrefix(l, "curl ") || strings.HasPrefix(l, "curl\t") {
			return "curl", nil
		}
		break
	}

	var ydoc map[string]any
	if err := yaml.Unmarshal([]byte(trimmed), &ydoc); err == nil && hasOpenAPIShape(ydoc) {
		return "openapi", nil
	}

	return "", fmt.Errorf("could not detect source format; specify format explicitly (curl, openapi, or har)")
}

func hasOpenAPIShape(doc map[string]any) bool {
	if doc == nil {
		return false
	}
	_, hasOpenAPI := doc["openapi"]
	_, hasSwagger := doc["swagger"]
	_, hasPaths := doc["paths"]
	return (hasOpenAPI || hasSwagger) && hasPaths
}

func normalizeBaseURL(raw string) (origin string, basePath string, err error) {
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return "", "", fmt.Errorf("invalid base_url %q", raw)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", "", fmt.Errorf("base_url scheme must be http or https, got %q", u.Scheme)
	}
	if u.User != nil {
		return "", "", fmt.Errorf("base_url must not contain userinfo credentials")
	}
	host := strings.ToLower(u.Host)
	origin = scheme + "://" + host
	basePath = strings.TrimRight(u.Path, "/")
	return origin, basePath, nil
}

var sensitiveHeaderNames = map[string]bool{
	"authorization":       true,
	"proxy-authorization": true,
	"cookie":              true,
	"x-api-key":           true,
	"api-key":             true,
	"apikey":              true,
	"x-auth-token":        true,
	"x-access-token":      true,
	"x-csrf-token":        true,
	"x-xsrf-token":        true,
}

func sanitizePropName(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return "secret"
	}
	return out
}

func appendUnique(dst *[]string, val string) {
	for _, existing := range *dst {
		if existing == val {
			return
		}
	}
	*dst = append(*dst, val)
}

func redactSensitiveHeaders(headers map[string]string, redact bool, redacted *[]string, warnings *[]string) map[string]string {
	if len(headers) == 0 {
		return nil
	}
	keys := make([]string, 0, len(headers))
	for k := range headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make(map[string]string, len(headers))
	for _, k := range keys {
		v := headers[k]
		lower := strings.ToLower(strings.TrimSpace(k))
		if !sensitiveHeaderNames[lower] {
			out[k] = v
			continue
		}
		if !redact {
			out[k] = v
			appendUnique(warnings, fmt.Sprintf("Header %q contains a literal credential; prefer ${__P(...)} placeholders for shared plans.", k))
			continue
		}
		appendUnique(redacted, k)
		appendUnique(warnings, fmt.Sprintf("Redacted sensitive header %q using a JMeter ${__P(...)} placeholder.", k))

		if lower == "authorization" || lower == "proxy-authorization" {
			lv := strings.ToLower(strings.TrimSpace(v))
			switch {
			case strings.HasPrefix(lv, "bearer "):
				out[k] = "Bearer ${__P(auth_token,)}"
			case strings.HasPrefix(lv, "basic "):
				out[k] = "Basic ${__P(basic_auth,)}"
			default:
				out[k] = "${__P(auth_token,)}"
			}
			continue
		}
		out[k] = "${__P(" + sanitizePropName(lower) + ",)}"
	}
	return out
}

func matchesFilters(method, reqPath string, opts Options) bool {
	if len(opts.IncludeMethods) > 0 {
		ok := false
		for _, m := range opts.IncludeMethods {
			if strings.EqualFold(strings.TrimSpace(m), method) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	if len(opts.IncludePaths) > 0 {
		pathOnly, _, _ := strings.Cut(reqPath, "?")
		ok := false
		for _, p := range opts.IncludePaths {
			pat := strings.TrimSpace(p)
			if pat == "" {
				continue
			}
			if strings.HasPrefix(pathOnly, pat) {
				ok = true
				break
			}
			if matched, err := pathpkg.Match(pat, pathOnly); err == nil && matched {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

func sanitizeSingleLeadingSlash(p string) string {
	trimmed := strings.TrimLeft(p, "/")
	if trimmed == "" {
		return "/"
	}
	return "/" + trimmed
}

func buildRequestEntry(name, method, pathWithQuery string, headers map[string]string, body string, expectedStatus int) map[string]any {
	rawPath, rawQuery, hasQuery := strings.Cut(pathWithQuery, "?")
	cleanPath := sanitizeSingleLeadingSlash(rawPath)
	fullPath := cleanPath
	if hasQuery && rawQuery != "" {
		fullPath = cleanPath + "?" + rawQuery
	}

	req := map[string]any{
		"name":   name,
		"method": strings.ToUpper(strings.TrimSpace(method)),
		"path":   fullPath,
	}

	if body == "" && hasQuery && rawQuery != "" {
		if values, err := url.ParseQuery(rawQuery); err == nil && len(values) > 0 {
			simple := true
			params := make(map[string]any, len(values))
			for k, vals := range values {
				if len(vals) != 1 {
					simple = false
					break
				}
				params[k] = vals[0]
			}
			if simple {
				req["path"] = cleanPath
				req["params"] = params
			}
		}
	}

	if len(headers) > 0 {
		hmap := make(map[string]any, len(headers))
		for k, v := range headers {
			hmap[k] = v
		}
		req["headers"] = hmap
	}
	if body != "" {
		req["body"] = body
	}
	if expectedStatus >= 100 && expectedStatus <= 599 {
		req["expected_status"] = expectedStatus
	}
	return req
}
