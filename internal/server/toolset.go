package server

import (
	"fmt"
	"strings"
)

// Toolset profile constants. Full is the backward-compatible default.
const (
	ToolsetFull     = "full"
	ToolsetCore     = "core"
	ToolsetMinimal  = "minimal"
	ToolsetAnalysis = "analysis"
)

var toolsetMinimal = map[string]bool{
	"jmeter_info":       true,
	"prepare_test_plan": true,
	"run_test_suite":    true,
}

var toolsetCore = map[string]bool{
	"jmeter_info":         true,
	"prepare_test_plan":   true,
	"import_test_plan":    true,
	"run_test_suite":      true,
	"list_failed_samples": true,
	"compare_runs":        true,
}

var toolsetAnalysis = map[string]bool{
	"jmeter_info":              true,
	"analyze_test_plan":        true,
	"analyze_results":          true,
	"check_slo":                true,
	"list_failed_samples":      true,
	"compare_runs":             true,
	"results_over_time":        true,
	"check_throughput_profile": true,
	"analyze_jmeter_log":       true,
}

// NormalizeToolset canonicalizes a toolset name, defaulting "" to ToolsetFull.
func NormalizeToolset(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", ToolsetFull:
		return ToolsetFull, nil
	case ToolsetCore, ToolsetMinimal, ToolsetAnalysis:
		return v, nil
	default:
		return "", fmt.Errorf("unknown toolset %q: expected one of full, core, minimal, analysis", raw)
	}
}

// ToolsetAllows reports whether toolName should be registered under toolset.
func ToolsetAllows(toolset, toolName string) bool {
	switch toolset {
	case "", ToolsetFull:
		return true
	case ToolsetMinimal:
		return toolsetMinimal[toolName]
	case ToolsetCore:
		return toolsetCore[toolName]
	case ToolsetAnalysis:
		return toolsetAnalysis[toolName]
	default:
		return false
	}
}
