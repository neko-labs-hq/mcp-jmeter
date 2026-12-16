package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportTestPlanCurlAndPrepare(t *testing.T) {
	wd := prepareWorkdir(t)
	out := ImportTestPlan(map[string]any{
		"name": "orders-smoke",
		"source": `curl -X POST https://api.example.test/orders ` +
			`-H "Authorization: Bearer secret-xyz" ` +
			`-H "Content-Type: application/json" ` +
			`-d '{"id":1}'`,
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("ImportTestPlan failed: %v", out)
	}
	if ready, _ := out["ready"].(bool); !ready {
		t.Fatalf("ready=false: %v", out)
	}
	jmxPath, _ := out["jmx_file"].(string)
	if jmxPath == "" {
		t.Fatal("missing jmx_file")
	}
	xmlBytes, err := os.ReadFile(jmxPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(xmlBytes), "secret-xyz") {
		t.Fatal("raw secret leaked into generated JMX")
	}
	if !strings.Contains(string(xmlBytes), "${__P(auth_token,)}") {
		t.Fatal("expected redacted ${__P(auth_token,)} in generated JMX")
	}
	summary, _ := out["importSummary"].(map[string]any)
	if summary["format"] != "curl" {
		t.Fatalf("importSummary.format = %v", summary["format"])
	}
	if _, err := os.Stat(filepath.Join(wd, "orders-smoke.jmx")); err != nil {
		t.Fatalf("expected orders-smoke.jmx in workdir: %v", err)
	}
}

func TestImportTestPlanSandboxAndAllowList(t *testing.T) {
	wd := prepareWorkdir(t)

	// Reject source_file outside JMETER_MCP_WORKDIR.
	outside := filepath.Join(t.TempDir(), "escape.yaml")
	if err := os.WriteFile(outside, []byte("openapi: 3.0.0\npaths: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := ImportTestPlan(map[string]any{
		"name":        "escape-test",
		"source_file": outside,
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("expected sandbox error for outside source_file, got: %v", out)
	}

	// Reject disallowed host when JMETER_MCP_ALLOWED_HOSTS is set.
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", "allowed.example.test")
	specPath := filepath.Join(wd, "spec.yaml")
	if err := os.WriteFile(specPath, []byte(`
openapi: "3.0.0"
servers:
  - url: https://blocked.example.test
paths:
  /ping:
    get:
      responses:
        "200":
          description: ok
`), 0o600); err != nil {
		t.Fatal(err)
	}
	out = ImportTestPlan(map[string]any{
		"name":        "blocked-host",
		"source_file": "spec.yaml",
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("expected allowed_hosts error, got: %v", out)
	}
}
