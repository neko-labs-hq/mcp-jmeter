package importer

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

var pathParamBraceRe = regexp.MustCompile(`\{([A-Za-z0-9_.\-]+)\}`)

var openAPIMethodOrder = []string{"get", "post", "put", "patch", "delete", "head", "options"}

func importOpenAPI(raw string, opts Options) (*Result, error) {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		return nil, fmt.Errorf("failed to parse OpenAPI/Swagger document: %w", err)
	}
	if doc == nil {
		return nil, fmt.Errorf("empty OpenAPI/Swagger document")
	}

	res := &Result{
		Format:        "openapi",
		UserVariables: map[string]string{},
	}

	specOrigin, specBasePath := extractOpenAPIServer(doc)
	var basePathPrefix string
	if strings.TrimSpace(opts.BaseURL) != "" {
		o, bp, err := normalizeBaseURL(opts.BaseURL)
		if err != nil {
			return nil, err
		}
		res.BaseURL = o + bp
		// Use specBasePath only if user base_url has no explicit path.
		if bp == "" && specBasePath != "" {
			basePathPrefix = specBasePath
		}
	} else if specOrigin != "" {
		res.BaseURL = specOrigin + specBasePath
	} else {
		return nil, fmt.Errorf("OpenAPI spec has no concrete server URL; provide base_url")
	}

	pathsObj, ok := asStringMap(doc["paths"])
	if !ok || len(pathsObj) == 0 {
		return nil, fmt.Errorf("OpenAPI document has no paths")
	}

	pathKeys := make([]string, 0, len(pathsObj))
	for p := range pathsObj {
		pathKeys = append(pathKeys, p)
	}
	sort.Strings(pathKeys)

	for _, rawPath := range pathKeys {
		pathItem, ok := asStringMap(pathsObj[rawPath])
		if !ok {
			continue
		}
		pathParams := extractParameters(doc, pathItem["parameters"])

		for _, m := range openAPIMethodOrder {
			opObj, ok := asStringMap(pathItem[m])
			if !ok {
				continue
			}
			method := strings.ToUpper(m)

			opParams := extractParameters(doc, opObj["parameters"])
			mergedParams := mergeParameters(pathParams, opParams)

			resolvedPath := rawPath
			if basePathPrefix != "" {
				resolvedPath = strings.TrimRight(basePathPrefix, "/") + sanitizeSingleLeadingSlash(rawPath)
			}
			resolvedPath = rewriteOpenAPIPathParams(doc, resolvedPath, mergedParams, res.UserVariables)

			queryStr := buildOpenAPIQueryString(doc, mergedParams)
			fullPath := resolvedPath
			if queryStr != "" {
				fullPath += "?" + queryStr
			}

			if !matchesFilters(method, fullPath, opts) {
				res.SkippedEntries++
				appendUnique(&res.SkippedReasons, "filtered out by include_paths/include_methods")
				continue
			}
			if len(res.Requests) >= opts.MaxRequests {
				res.SkippedEntries++
				appendUnique(&res.SkippedReasons, fmt.Sprintf("truncated at max_requests=%d", opts.MaxRequests))
				continue
			}

			headers := map[string]string{}
			for _, param := range mergedParams {
				if strings.EqualFold(strVal(param["in"]), "header") {
					pname := strVal(param["name"])
					if pname != "" {
						headers[pname] = openAPIParamSample(doc, param)
					}
				}
			}

			body := ""
			if rb, ok := resolveRefMap(doc, opObj["requestBody"], 0); ok {
				body, headers = extractOpenAPIRequestBody(doc, rb, headers)
			} else {
				// Swagger 2.0 body parameter fallback.
				for _, param := range mergedParams {
					if strings.EqualFold(strVal(param["in"]), "body") {
						if schema, ok := resolveRefMap(doc, param["schema"], 0); ok {
							if synthesized, ok := synthesizeJSONExample(doc, schema, 0); ok {
								if b, err := json.Marshal(synthesized); err == nil {
									body = string(b)
									if _, ok := headerLookup(headers, "Content-Type"); !ok {
										headers["Content-Type"] = "application/json"
									}
								}
							}
						}
						break
					}
				}
			}

			expectedStatus := lowest2xxStatus(opObj["responses"])
			headers = redactSensitiveHeaders(headers, opts.RedactSecrets, &res.RedactedSecrets, &res.Warnings)

			opName := strings.TrimSpace(strVal(opObj["operationId"]))
			if opName == "" {
				opName = fmt.Sprintf("%s %s", method, sanitizeSingleLeadingSlash(resolvedPath))
			}

			res.Requests = append(res.Requests, buildRequestEntry(
				opName,
				method,
				fullPath,
				headers,
				body,
				expectedStatus,
			))
		}
	}

	if len(res.Requests) == 0 {
		return nil, fmt.Errorf("no operations matched in OpenAPI document")
	}
	return res, nil
}

func extractOpenAPIServer(doc map[string]any) (origin string, basePath string) {
	if servers, ok := doc["servers"].([]any); ok {
		for _, item := range servers {
			sm, ok := asStringMap(item)
			if !ok {
				continue
			}
			rawURL := strings.TrimSpace(strVal(sm["url"]))
			if vars, ok := asStringMap(sm["variables"]); ok {
				for k, v := range vars {
					if vm, ok := asStringMap(v); ok {
						if def := strVal(vm["default"]); def != "" {
							rawURL = strings.ReplaceAll(rawURL, "{"+k+"}", def)
						}
					}
				}
			}
			if o, bp, err := normalizeBaseURL(rawURL); err == nil {
				return o, bp
			}
		}
	}

	// Swagger 2.0 fallback: host + schemes + basePath.
	host := strings.TrimSpace(strVal(doc["host"]))
	if host != "" {
		scheme := "https"
		if schemes, ok := doc["schemes"].([]any); ok && len(schemes) > 0 {
			for _, s := range schemes {
				ss := strings.ToLower(strings.TrimSpace(strVal(s)))
				if ss == "https" || ss == "http" {
					scheme = ss
					break
				}
			}
		}
		bp := strings.TrimRight(strings.TrimSpace(strVal(doc["basePath"])), "/")
		if o, _, err := normalizeBaseURL(scheme + "://" + host + bp); err == nil {
			return o, bp
		}
	}
	return "", ""
}

func asStringMap(v any) (map[string]any, bool) {
	switch m := v.(type) {
	case map[string]any:
		return m, true
	case map[any]any:
		out := make(map[string]any, len(m))
		for k, val := range m {
			out[fmt.Sprint(k)] = val
		}
		return out, true
	default:
		return nil, false
	}
}

func strVal(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func resolveRefMap(doc map[string]any, raw any, depth int) (map[string]any, bool) {
	if depth > 8 {
		return nil, false
	}
	m, ok := asStringMap(raw)
	if !ok {
		return nil, false
	}
	ref := strVal(m["$ref"])
	if ref == "" {
		return m, true
	}
	if !strings.HasPrefix(ref, "#/") {
		return nil, false
	}
	parts := strings.Split(strings.TrimPrefix(ref, "#/"), "/")
	var cur any = doc
	for _, p := range parts {
		unescaped := strings.ReplaceAll(strings.ReplaceAll(p, "~1", "/"), "~0", "~")
		cm, ok := asStringMap(cur)
		if !ok {
			return nil, false
		}
		cur = cm[unescaped]
	}
	return resolveRefMap(doc, cur, depth+1)
}

func extractParameters(doc map[string]any, raw any) []map[string]any {
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	var out []map[string]any
	for _, it := range items {
		if pm, ok := resolveRefMap(doc, it, 0); ok {
			out = append(out, pm)
		}
	}
	return out
}

func mergeParameters(base, override []map[string]any) []map[string]any {
	idx := map[string]int{}
	out := make([]map[string]any, 0, len(base)+len(override))
	for _, p := range base {
		key := strings.ToLower(strVal(p["in"])) + ":" + strVal(p["name"])
		idx[key] = len(out)
		out = append(out, p)
	}
	for _, p := range override {
		key := strings.ToLower(strVal(p["in"])) + ":" + strVal(p["name"])
		if pos, ok := idx[key]; ok {
			out[pos] = p
		} else {
			idx[key] = len(out)
			out = append(out, p)
		}
	}
	return out
}

func openAPIParamSample(doc map[string]any, param map[string]any) string {
	if ex, ok := param["example"]; ok && ex != nil {
		return fmt.Sprint(ex)
	}
	if def, ok := param["default"]; ok && def != nil {
		return fmt.Sprint(def)
	}
	if schema, ok := resolveRefMap(doc, param["schema"], 0); ok {
		if v, ok := synthesizeJSONExample(doc, schema, 0); ok && v != nil {
			switch t := v.(type) {
			case string:
				return t
			case int, int64, float64, bool:
				return fmt.Sprint(t)
			}
		}
	}
	typ := strings.ToLower(strVal(param["type"]))
	switch typ {
	case "integer", "number":
		return "1"
	case "boolean":
		return "true"
	default:
		return "sample"
	}
}

func rewriteOpenAPIPathParams(doc map[string]any, rawPath string, params []map[string]any, userVars map[string]string) string {
	paramByName := map[string]map[string]any{}
	for _, p := range params {
		if strings.EqualFold(strVal(p["in"]), "path") {
			paramByName[strVal(p["name"])] = p
		}
	}
	return pathParamBraceRe.ReplaceAllStringFunc(rawPath, func(m string) string {
		name := strings.TrimSuffix(strings.TrimPrefix(m, "{"), "}")
		if _, exists := userVars[name]; !exists {
			if p, ok := paramByName[name]; ok {
				userVars[name] = openAPIParamSample(doc, p)
			} else {
				userVars[name] = "1"
			}
		}
		return "${" + name + "}"
	})
}

func buildOpenAPIQueryString(doc map[string]any, params []map[string]any) string {
	var parts []string
	for _, p := range params {
		if !strings.EqualFold(strVal(p["in"]), "query") {
			continue
		}
		req, _ := p["required"].(bool)
		if !req {
			continue
		}
		name := strVal(p["name"])
		if name == "" {
			continue
		}
		parts = append(parts, name+"="+openAPIParamSample(doc, p))
	}
	return strings.Join(parts, "&")
}

func extractOpenAPIRequestBody(doc map[string]any, rb map[string]any, headers map[string]string) (string, map[string]string) {
	content, ok := asStringMap(rb["content"])
	if !ok {
		return "", headers
	}
	var jsonCT string
	var jsonMedia map[string]any
	for ct, raw := range content {
		if strings.Contains(strings.ToLower(ct), "json") {
			if m, ok := asStringMap(raw); ok {
				jsonCT = ct
				jsonMedia = m
				break
			}
		}
	}
	if jsonMedia == nil {
		return "", headers
	}
	var sample any
	if ex, ok := jsonMedia["example"]; ok && ex != nil {
		sample = ex
	} else if schema, ok := resolveRefMap(doc, jsonMedia["schema"], 0); ok {
		sample, _ = synthesizeJSONExample(doc, schema, 0)
	}
	if sample == nil {
		return "", headers
	}
	b, err := json.Marshal(sample)
	if err != nil {
		return "", headers
	}
	if _, ok := headerLookup(headers, "Content-Type"); !ok {
		if jsonCT != "" {
			headers["Content-Type"] = jsonCT
		} else {
			headers["Content-Type"] = "application/json"
		}
	}
	return string(b), headers
}

func synthesizeJSONExample(doc map[string]any, schema map[string]any, depth int) (any, bool) {
	if depth > 4 || schema == nil {
		return nil, false
	}
	resolved, ok := resolveRefMap(doc, schema, depth)
	if !ok {
		return nil, false
	}
	if ex, ok := resolved["example"]; ok && ex != nil {
		return ex, true
	}
	if def, ok := resolved["default"]; ok && def != nil {
		return def, true
	}
	if enumVals, ok := resolved["enum"].([]any); ok && len(enumVals) > 0 {
		return enumVals[0], true
	}
	if allOf, ok := resolved["allOf"].([]any); ok && len(allOf) > 0 {
		merged := map[string]any{}
		for _, sub := range allOf {
			if sm, ok := resolveRefMap(doc, sub, depth+1); ok {
				if v, ok := synthesizeJSONExample(doc, sm, depth+1); ok {
					if vm, ok := v.(map[string]any); ok {
						for k, val := range vm {
							merged[k] = val
						}
					}
				}
			}
		}
		if len(merged) > 0 {
			return merged, true
		}
	}

	typ := strings.ToLower(strVal(resolved["type"]))
	if typ == "" && resolved["properties"] != nil {
		typ = "object"
	}
	switch typ {
	case "object":
		props, _ := asStringMap(resolved["properties"])
		obj := make(map[string]any, len(props))
		keys := make([]string, 0, len(props))
		for k := range props {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if pm, ok := asStringMap(props[k]); ok {
				if val, ok := synthesizeJSONExample(doc, pm, depth+1); ok {
					obj[k] = val
				}
			}
		}
		return obj, true
	case "array":
		if items, ok := asStringMap(resolved["items"]); ok {
			if val, ok := synthesizeJSONExample(doc, items, depth+1); ok {
				return []any{val}, true
			}
		}
		return []any{}, true
	case "integer":
		return 1, true
	case "number":
		return 1.0, true
	case "boolean":
		return true, true
	case "string":
		switch strings.ToLower(strVal(resolved["format"])) {
		case "email":
			return "user@example.com", true
		case "uuid":
			return "00000000-0000-0000-0000-000000000001", true
		case "date-time":
			return "2026-01-01T00:00:00Z", true
		default:
			return "sample", true
		}
	default:
		return map[string]any{}, true
	}
}

func lowest2xxStatus(raw any) int {
	responses, ok := asStringMap(raw)
	if !ok {
		return 200
	}
	best := 0
	for code := range responses {
		n, err := strconv.Atoi(strings.TrimSpace(code))
		if err != nil || n < 200 || n > 299 {
			continue
		}
		if best == 0 || n < best {
			best = n
		}
	}
	if best == 0 {
		return 200
	}
	return best
}
