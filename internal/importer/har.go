package importer

import (
	"encoding/json"
	"fmt"
	"net/url"
	pathpkg "path"
	"strings"
)

type harFile struct {
	Log struct {
		Entries []harEntry `json:"entries"`
	} `json:"log"`
}

type harEntry struct {
	Request struct {
		Method   string      `json:"method"`
		URL      string      `json:"url"`
		Headers  []harKV     `json:"headers"`
		PostData harPostData `json:"postData"`
	} `json:"request"`
	Response struct {
		Status  int `json:"status"`
		Content struct {
			MimeType string `json:"mimeType"`
		} `json:"content"`
	} `json:"response"`
}

type harKV struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type harPostData struct {
	MimeType string  `json:"mimeType"`
	Text     string  `json:"text"`
	Params   []harKV `json:"params"`
}

var staticExtensions = map[string]bool{
	".js": true, ".mjs": true, ".css": true, ".png": true, ".jpg": true,
	".jpeg": true, ".gif": true, ".svg": true, ".ico": true, ".webp": true,
	".woff": true, ".woff2": true, ".ttf": true, ".eot": true, ".map": true,
}

func importHAR(raw string, opts Options) (*Result, error) {
	var parsed harFile
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, fmt.Errorf("failed to parse HAR JSON: %w", err)
	}
	if len(parsed.Log.Entries) == 0 {
		return nil, fmt.Errorf("HAR file contains no log.entries")
	}

	res := &Result{
		Format:        "har",
		UserVariables: map[string]string{},
	}

	var targetOrigin string
	var basePathPrefix string
	if strings.TrimSpace(opts.BaseURL) != "" {
		o, bp, err := normalizeBaseURL(opts.BaseURL)
		if err != nil {
			return nil, err
		}
		targetOrigin = o
		basePathPrefix = bp
		res.BaseURL = o + bp
	} else {
		originCounts := map[string]int{}
		for _, entry := range parsed.Log.Entries {
			u, err := url.Parse(entry.Request.URL)
			if err != nil || u.Host == "" {
				continue
			}
			scheme := strings.ToLower(u.Scheme)
			if scheme != "http" && scheme != "https" {
				continue
			}
			if opts.ExcludeStatic && isStaticHAREntry(entry, u.Path) {
				continue
			}
			origin := scheme + "://" + strings.ToLower(u.Host)
			originCounts[origin]++
		}
		bestOrigin := ""
		bestCount := 0
		for origin, cnt := range originCounts {
			if cnt > bestCount || (cnt == bestCount && origin < bestOrigin) {
				bestOrigin = origin
				bestCount = cnt
			}
		}
		if bestOrigin == "" {
			return nil, fmt.Errorf("no usable HTTP(S) entries found in HAR file")
		}
		targetOrigin = bestOrigin
		res.BaseURL = bestOrigin
	}

	for _, entry := range parsed.Log.Entries {
		u, err := url.Parse(entry.Request.URL)
		if err != nil || u.Host == "" {
			res.SkippedEntries++
			appendUnique(&res.SkippedReasons, "invalid or empty URL")
			continue
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "http" && scheme != "https" {
			res.SkippedEntries++
			appendUnique(&res.SkippedReasons, "non-http(s) entry skipped")
			continue
		}
		if u.User != nil {
			res.SkippedEntries++
			appendUnique(&res.SkippedReasons, "entry with URL userinfo credentials skipped")
			continue
		}

		method := strings.ToUpper(strings.TrimSpace(entry.Request.Method))
		if method == "" {
			method = "GET"
		}
		if opts.ExcludeStatic && (method == "OPTIONS" || isStaticHAREntry(entry, u.Path)) {
			res.SkippedEntries++
			appendUnique(&res.SkippedReasons, "static asset or CORS preflight skipped")
			continue
		}

		origin := scheme + "://" + strings.ToLower(u.Host)
		if !strings.EqualFold(origin, targetOrigin) {
			res.SkippedEntries++
			appendUnique(&res.SkippedReasons, fmt.Sprintf("third-party origin skipped (%s)", origin))
			continue
		}

		reqPath := u.Path
		if reqPath == "" {
			reqPath = "/"
		}
		if basePathPrefix != "" && strings.HasPrefix(reqPath, basePathPrefix+"/") {
			reqPath = strings.TrimPrefix(reqPath, basePathPrefix)
		} else if basePathPrefix != "" && reqPath == basePathPrefix {
			reqPath = "/"
		}
		if u.RawQuery != "" {
			reqPath += "?" + u.RawQuery
		}

		if !matchesFilters(method, reqPath, opts) {
			res.SkippedEntries++
			appendUnique(&res.SkippedReasons, "filtered out by include_paths/include_methods")
			continue
		}
		if len(res.Requests) >= opts.MaxRequests {
			res.SkippedEntries++
			appendUnique(&res.SkippedReasons, fmt.Sprintf("truncated at max_requests=%d", opts.MaxRequests))
			continue
		}

		headers := extractHARHeaders(entry.Request.Headers)
		body := extractHARBody(entry.Request.PostData, headers)
		headers = redactSensitiveHeaders(headers, opts.RedactSecrets, &res.RedactedSecrets, &res.Warnings)

		expectedStatus := 200
		if entry.Response.Status >= 200 && entry.Response.Status <= 299 {
			expectedStatus = entry.Response.Status
		}

		pathOnly, _, _ := strings.Cut(reqPath, "?")
		name := fmt.Sprintf("%s %s", method, sanitizeSingleLeadingSlash(pathOnly))
		res.Requests = append(res.Requests, buildRequestEntry(
			name,
			method,
			reqPath,
			headers,
			body,
			expectedStatus,
		))
	}

	if len(res.Requests) == 0 {
		return nil, fmt.Errorf("no matching HTTP requests remained in HAR after filtering")
	}
	return res, nil
}

func isStaticHAREntry(entry harEntry, urlPath string) bool {
	ext := strings.ToLower(pathpkg.Ext(urlPath))
	if staticExtensions[ext] {
		return true
	}
	mime := strings.ToLower(strings.TrimSpace(entry.Response.Content.MimeType))
	if semi := strings.IndexByte(mime, ';'); semi >= 0 {
		mime = strings.TrimSpace(mime[:semi])
	}
	if mime == "" {
		return false
	}
	return strings.HasPrefix(mime, "image/") ||
		strings.HasPrefix(mime, "font/") ||
		mime == "text/css" ||
		mime == "application/javascript" ||
		mime == "text/javascript"
}

func extractHARHeaders(rawHeaders []harKV) map[string]string {
	out := map[string]string{}
	for _, h := range rawHeaders {
		k := strings.TrimSpace(h.Name)
		if k == "" || strings.HasPrefix(k, ":") {
			continue
		}
		lk := strings.ToLower(k)
		switch lk {
		case "host", "content-length", "connection", "accept-encoding",
			"upgrade-insecure-requests", "priority", "pragma", "cache-control",
			"origin", "referer":
			continue
		}
		if strings.HasPrefix(lk, "sec-") {
			continue
		}
		out[k] = h.Value
	}
	return out
}

func extractHARBody(pd harPostData, headers map[string]string) string {
	if pd.Text != "" {
		if pd.MimeType != "" {
			if _, ok := headerLookup(headers, "Content-Type"); !ok {
				headers["Content-Type"] = pd.MimeType
			}
		}
		return pd.Text
	}
	if len(pd.Params) > 0 {
		vals := url.Values{}
		for _, p := range pd.Params {
			vals.Add(p.Name, p.Value)
		}
		if _, ok := headerLookup(headers, "Content-Type"); !ok {
			headers["Content-Type"] = "application/x-www-form-urlencoded"
		}
		return vals.Encode()
	}
	return ""
}
