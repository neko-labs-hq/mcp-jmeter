package server

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/neko-labs-hq/mcp-jmeter/internal/importer"
	"github.com/neko-labs-hq/mcp-jmeter/internal/policy"
)

// ImportTestPlan converts cURL, OpenAPI/Swagger, or HAR 1.2 input into a
// validated .jmx test plan via prepare_test_plan.
func ImportTestPlan(args map[string]any) map[string]any {
	out, err := importTestPlanImpl(args)
	if err != nil {
		return errDict(err)
	}
	return out
}

func importTestPlanImpl(a map[string]any) (map[string]any, error) {
	name := strings.TrimSpace(pyStr(mget(a, "name", "")))
	if name == "" {
		return nil, fmt.Errorf("name is required (plan/test name)")
	}

	sourceInline := pyStr(mget(a, "source", ""))
	sourceFile := strings.TrimSpace(pyStr(mget(a, "source_file", "")))
	hasInline := strings.TrimSpace(sourceInline) != ""
	hasFile := sourceFile != ""
	if hasInline == hasFile {
		return nil, fmt.Errorf("provide exactly one of source or source_file")
	}

	raw := sourceInline
	if hasFile {
		safePath, err := policy.Safe(sourceFile, true)
		if err != nil {
			return nil, err
		}
		f, err := os.Open(safePath)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, importer.MaxSourceBytes+1))
		if err != nil {
			return nil, err
		}
		if len(data) > importer.MaxSourceBytes {
			return nil, fmt.Errorf("source_file exceeds maximum size of %d bytes", importer.MaxSourceBytes)
		}
		raw = string(data)
	}

	opts := importer.DefaultOptions()
	if f := strings.TrimSpace(pyStr(mget(a, "format", ""))); f != "" {
		opts.Format = f
	}
	if bu := strings.TrimSpace(pyStr(mget(a, "base_url", ""))); bu != "" {
		opts.BaseURL = bu
	}
	if v, ok := a["redact_secrets"]; ok && v != nil {
		opts.RedactSecrets = pyBool(v)
	}
	if v, ok := a["exclude_static"]; ok && v != nil {
		opts.ExcludeStatic = pyBool(v)
	}
	if rawMax, ok := a["max_requests"]; ok && rawMax != nil {
		n, err := strictInt(rawMax, "max_requests")
		if err != nil {
			return nil, err
		}
		if n < 1 || n > importer.MaxRequestsCeiling {
			return nil, fmt.Errorf("max_requests must be between 1 and %d", importer.MaxRequestsCeiling)
		}
		opts.MaxRequests = int(n)
	}
	if rawPaths, ok := a["include_paths"].([]any); ok {
		for _, p := range rawPaths {
			if s := strings.TrimSpace(pyStr(p)); s != "" {
				opts.IncludePaths = append(opts.IncludePaths, s)
			}
		}
	}
	if rawMethods, ok := a["include_methods"].([]any); ok {
		for _, m := range rawMethods {
			if s := strings.TrimSpace(pyStr(m)); s != "" {
				opts.IncludeMethods = append(opts.IncludeMethods, s)
			}
		}
	}

	imported, err := importer.Import(raw, opts)
	if err != nil {
		return nil, err
	}

	reqList := make([]any, 0, len(imported.Requests))
	for _, r := range imported.Requests {
		reqList = append(reqList, r)
	}
	target := map[string]any{
		"base_url": imported.BaseURL,
		"requests": reqList,
	}
	if len(imported.UserVariables) > 0 {
		uv := make(map[string]any, len(imported.UserVariables))
		for k, v := range imported.UserVariables {
			uv[k] = v
		}
		target["user_variables"] = uv
	}
	if v, ok := a["overwrite"]; ok && v != nil {
		target["overwrite"] = pyBool(v)
	}

	workload := optObject(a, "workload")
	defaultedWorkload := false
	if workload == nil {
		workload = map[string]any{"mode": "smoke"}
		defaultedWorkload = true
	}

	prepArgs := map[string]any{
		"name":     name,
		"target":   target,
		"workload": workload,
	}
	if fn := a["file_name"]; fn != nil && pyStr(fn) != "" {
		prepArgs["file_name"] = fn
	}
	if acc, ok := a["acceptance"]; ok && acc != nil {
		prepArgs["acceptance"] = acc
	}

	out, err := prepareTestPlanImpl(prepArgs)
	if err != nil {
		return nil, err
	}

	if len(imported.Warnings) > 0 {
		existing, _ := out["warnings"].([]string)
		out["warnings"] = append(existing, imported.Warnings...)
	}
	if defaultedWorkload {
		existing, _ := out["assumptions"].([]string)
		out["assumptions"] = append(existing, "Defaulted workload to smoke (2 users, 15s) because no workload was provided.")
	}

	out["importSummary"] = map[string]any{
		"format":           imported.Format,
		"detectedBaseUrl":  imported.BaseURL,
		"importedRequests": len(imported.Requests),
		"skippedEntries":   imported.SkippedEntries,
		"skippedReasons":   nonNilStringSlice(imported.SkippedReasons),
		"redactedSecrets":  nonNilStringSlice(imported.RedactedSecrets),
	}
	return out, nil
}

func nonNilStringSlice(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}
