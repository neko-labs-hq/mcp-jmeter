package importer

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
)

func importCurl(raw string, opts Options) (*Result, error) {
	cmds, err := splitCurlCommands(raw)
	if err != nil {
		return nil, err
	}
	if len(cmds) == 0 {
		return nil, fmt.Errorf("no curl commands found in source")
	}

	res := &Result{
		Format:        "curl",
		UserVariables: map[string]string{},
	}

	var expectedOrigin string
	var expectedBasePath string
	if strings.TrimSpace(opts.BaseURL) != "" {
		o, bp, err := normalizeBaseURL(opts.BaseURL)
		if err != nil {
			return nil, err
		}
		expectedOrigin = o
		expectedBasePath = bp
		res.BaseURL = o + bp
	}

	for idx, argv := range cmds {
		parsed, err := parseCurlArgv(argv)
		if err != nil {
			return nil, fmt.Errorf("curl command %d: %w", idx+1, err)
		}
		if parsed.urlRaw == "" {
			res.SkippedEntries++
			appendUnique(&res.SkippedReasons, "curl command missing URL")
			continue
		}

		reqOrigin, reqPathWithQuery, err := parseCurlURL(parsed.urlRaw, expectedOrigin)
		if err != nil {
			return nil, fmt.Errorf("curl command %d: %w", idx+1, err)
		}
		if expectedOrigin == "" {
			expectedOrigin = reqOrigin
			res.BaseURL = reqOrigin
		} else if reqOrigin != "" && !strings.EqualFold(reqOrigin, expectedOrigin) {
			res.SkippedEntries++
			appendUnique(&res.SkippedReasons, fmt.Sprintf("different origin skipped (%s != %s)", reqOrigin, expectedOrigin))
			continue
		}

		if expectedBasePath != "" && strings.HasPrefix(reqPathWithQuery, expectedBasePath+"/") {
			reqPathWithQuery = strings.TrimPrefix(reqPathWithQuery, expectedBasePath)
		} else if expectedBasePath != "" && reqPathWithQuery == expectedBasePath {
			reqPathWithQuery = "/"
		}

		if !matchesFilters(parsed.method, reqPathWithQuery, opts) {
			res.SkippedEntries++
			appendUnique(&res.SkippedReasons, "filtered out by include_paths/include_methods")
			continue
		}

		if len(res.Requests) >= opts.MaxRequests {
			res.SkippedEntries++
			appendUnique(&res.SkippedReasons, fmt.Sprintf("truncated at max_requests=%d", opts.MaxRequests))
			continue
		}

		headers := redactSensitiveHeaders(parsed.headers, opts.RedactSecrets, &res.RedactedSecrets, &res.Warnings)
		pathOnly, _, _ := strings.Cut(reqPathWithQuery, "?")
		name := fmt.Sprintf("%s %s", parsed.method, sanitizeSingleLeadingSlash(pathOnly))
		res.Requests = append(res.Requests, buildRequestEntry(
			name,
			parsed.method,
			reqPathWithQuery,
			headers,
			parsed.body,
			200,
		))
	}

	if len(res.Requests) == 0 {
		return nil, fmt.Errorf("no HTTP requests matched after filtering curl input")
	}
	return res, nil
}

type parsedCurl struct {
	method  string
	urlRaw  string
	headers map[string]string
	body    string
}

func parseCurlURL(rawURL string, fallbackOrigin string) (origin string, pathWithQuery string, err error) {
	if strings.HasPrefix(rawURL, "/") && !strings.HasPrefix(rawURL, "//") {
		if fallbackOrigin == "" {
			return "", "", fmt.Errorf("relative path %q requires base_url", rawURL)
		}
		return fallbackOrigin, rawURL, nil
	}
	if !strings.Contains(rawURL, "://") {
		rawURL = "https://" + rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return "", "", fmt.Errorf("invalid URL %q", rawURL)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", "", fmt.Errorf("unsupported URL scheme %q", u.Scheme)
	}
	if u.User != nil {
		return "", "", fmt.Errorf("URL must not contain embedded userinfo credentials")
	}
	origin = scheme + "://" + strings.ToLower(u.Host)
	p := u.Path
	if p == "" {
		p = "/"
	}
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return origin, p, nil
}

func splitCurlCommands(raw string) ([][]string, error) {
	// Normalize Windows cmd line continuations (`^` at EOL) and POSIX `\` continuations.
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "^\n", " ")
	normalized = strings.ReplaceAll(normalized, "\\\n", " ")

	var cmds [][]string
	for _, line := range strings.Split(normalized, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		tokens, err := tokenizeShell(trimmed)
		if err != nil {
			return nil, err
		}
		if len(tokens) == 0 {
			continue
		}
		if tokens[0] != "curl" {
			return nil, fmt.Errorf("expected curl command, got %q", tokens[0])
		}
		cmds = append(cmds, tokens[1:])
	}
	return cmds, nil
}

func tokenizeShell(line string) ([]string, error) {
	var tokens []string
	var cur strings.Builder
	inToken := false
	inSingle := false
	inDouble := false

	for i := 0; i < len(line); i++ {
		c := line[i]
		if inSingle {
			if c == '\'' {
				inSingle = false
			} else {
				cur.WriteByte(c)
			}
			inToken = true
			continue
		}
		if inDouble {
			if c == '\\' && i+1 < len(line) {
				next := line[i+1]
				if next == '"' || next == '\\' || next == '$' || next == '`' {
					cur.WriteByte(next)
					i++
					inToken = true
					continue
				}
			}
			if c == '"' {
				inDouble = false
			} else {
				cur.WriteByte(c)
			}
			inToken = true
			continue
		}

		switch c {
		case ' ', '\t':
			if inToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				inToken = false
			}
		case '\'':
			inSingle = true
			inToken = true
		case '"':
			inDouble = true
			inToken = true
		case '\\':
			if i+1 < len(line) {
				cur.WriteByte(line[i+1])
				i++
				inToken = true
			}
		default:
			cur.WriteByte(c)
			inToken = true
		}
	}
	if inSingle || inDouble {
		return nil, fmt.Errorf("unterminated quote in curl command")
	}
	if inToken {
		tokens = append(tokens, cur.String())
	}
	return tokens, nil
}

func parseCurlArgv(args []string) (*parsedCurl, error) {
	p := &parsedCurl{
		headers: map[string]string{},
	}
	var dataParts []string
	forceGet := false
	hasJSON := false

	nextVal := func(i *int, flag string) (string, error) {
		if *i+1 >= len(args) {
			return "", fmt.Errorf("flag %s requires an argument", flag)
		}
		*i++
		return args[*i], nil
	}

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			continue
		}
		var inlineVal string
		flag := arg
		hasEq := false
		if strings.HasPrefix(arg, "--") {
			if eq := strings.IndexByte(arg, '='); eq > 0 {
				flag = arg[:eq]
				inlineVal = arg[eq+1:]
				hasEq = true
			}
		}

		getVal := func() (string, error) {
			if hasEq {
				return inlineVal, nil
			}
			return nextVal(&i, flag)
		}

		switch flag {
		case "-X", "--request":
			v, err := getVal()
			if err != nil {
				return nil, err
			}
			p.method = strings.ToUpper(strings.TrimSpace(v))
		case "-H", "--header":
			v, err := getVal()
			if err != nil {
				return nil, err
			}
			if k, val, ok := strings.Cut(v, ":"); ok {
				p.headers[strings.TrimSpace(k)] = strings.TrimSpace(val)
			}
		case "-d", "--data", "--data-raw", "--data-binary", "--data-ascii", "--data-urlencode":
			v, err := getVal()
			if err != nil {
				return nil, err
			}
			if strings.HasPrefix(v, "@") && flag != "--data-raw" {
				return nil, fmt.Errorf("file-backed %s %q is rejected for safety; inline the body instead", flag, v)
			}
			dataParts = append(dataParts, v)
		case "--json":
			v, err := getVal()
			if err != nil {
				return nil, err
			}
			if strings.HasPrefix(v, "@") {
				return nil, fmt.Errorf("file-backed --json %q is rejected for safety; inline the JSON instead", v)
			}
			hasJSON = true
			dataParts = append(dataParts, v)
		case "-F", "--form", "--form-string":
			return nil, fmt.Errorf("multipart form flag %s is not supported by HTTP body import", flag)
		case "-G", "--get":
			forceGet = true
		case "-I", "--head":
			p.method = "HEAD"
		case "-u", "--user":
			v, err := getVal()
			if err != nil {
				return nil, err
			}
			p.headers["Authorization"] = "Basic " + base64.StdEncoding.EncodeToString([]byte(v))
		case "-b", "--cookie":
			v, err := getVal()
			if err != nil {
				return nil, err
			}
			p.headers["Cookie"] = v
		case "-A", "--user-agent":
			v, err := getVal()
			if err != nil {
				return nil, err
			}
			p.headers["User-Agent"] = v
		case "--url":
			v, err := getVal()
			if err != nil {
				return nil, err
			}
			p.urlRaw = v
		case "-L", "--location", "-k", "--insecure", "-s", "--silent", "-S", "--show-error",
			"-v", "--verbose", "-i", "--include", "--compressed", "-f", "--fail", "--http1.1", "--http2":
			// Common boolean flags without argument.
		case "-m", "--max-time", "--connect-timeout", "-o", "--output", "-x", "--proxy", "--resolve", "--cacert":
			if !hasEq {
				if _, err := nextVal(&i, flag); err != nil {
					return nil, err
				}
			}
		default:
			if strings.HasPrefix(arg, "-") {
				// Ignore unknown short boolean flags, reject unknown flags only if URL missing later.
				continue
			}
			if p.urlRaw == "" {
				p.urlRaw = arg
			}
		}
	}

	if hasJSON {
		if _, ok := headerLookup(p.headers, "Content-Type"); !ok {
			p.headers["Content-Type"] = "application/json"
		}
		if _, ok := headerLookup(p.headers, "Accept"); !ok {
			p.headers["Accept"] = "application/json"
		}
	}

	joinedData := strings.Join(dataParts, "&")
	if forceGet {
		p.method = "GET"
		if joinedData != "" && p.urlRaw != "" {
			if strings.Contains(p.urlRaw, "?") {
				p.urlRaw += "&" + joinedData
			} else {
				p.urlRaw += "?" + joinedData
			}
		}
	} else {
		p.body = joinedData
		if p.method == "" {
			if p.body != "" {
				p.method = "POST"
			} else {
				p.method = "GET"
			}
		}
	}
	return p, nil
}

func headerLookup(h map[string]string, target string) (string, bool) {
	for k, v := range h {
		if strings.EqualFold(k, target) {
			return v, true
		}
	}
	return "", false
}
