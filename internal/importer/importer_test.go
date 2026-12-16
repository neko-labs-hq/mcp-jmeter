package importer

import (
	"strings"
	"testing"
)

func TestImportCurlAndRedactSecrets(t *testing.T) {
	raw := `
# Create item
curl -X POST https://api.example.test/v1/orders?dry_run=true \
  -H "Authorization: Bearer super-secret-token" \
  -H "X-Api-Key: key-123" \
  -H "Content-Type: application/json" \
  -d '{"item":"book","qty":2}'
`
	res, err := Import(raw, DefaultOptions())
	if err != nil {
		t.Fatalf("Import failed: %v", err)
	}
	if res.Format != "curl" {
		t.Fatalf("Format = %q, want curl", res.Format)
	}
	if res.BaseURL != "https://api.example.test" {
		t.Fatalf("BaseURL = %q", res.BaseURL)
	}
	if len(res.Requests) != 1 {
		t.Fatalf("Requests = %d, want 1", len(res.Requests))
	}
	req := res.Requests[0]
	if req["method"] != "POST" {
		t.Fatalf("method = %v, want POST", req["method"])
	}
	// Body + query string: query must stay on path without setting params.
	if req["path"] != "/v1/orders?dry_run=true" {
		t.Fatalf("path = %v", req["path"])
	}
	if _, hasParams := req["params"]; hasParams {
		t.Fatalf("unexpected params when body is present: %v", req["params"])
	}
	hdrs := req["headers"].(map[string]any)
	if hdrs["Authorization"] != "Bearer ${__P(auth_token,)}" {
		t.Fatalf("Authorization = %v", hdrs["Authorization"])
	}
	if hdrs["X-Api-Key"] != "${__P(x_api_key,)}" {
		t.Fatalf("X-Api-Key = %v", hdrs["X-Api-Key"])
	}
	if len(res.RedactedSecrets) != 2 {
		t.Fatalf("RedactedSecrets = %v, want 2 entries", res.RedactedSecrets)
	}
}

func TestImportCurlRejectsFileReference(t *testing.T) {
	_, err := Import("curl -X POST https://api.example.test/upload -d @/etc/passwd", DefaultOptions())
	if err == nil || !strings.Contains(err.Error(), "file-backed") {
		t.Fatalf("expected file-backed rejection, got: %v", err)
	}
}

func TestImportOpenAPIYAMLAndCycleGuard(t *testing.T) {
	spec := `
openapi: "3.0.3"
servers:
  - url: https://petstore.example.test/api
paths:
  /pets/{petId}:
    get:
      operationId: getPet
      parameters:
        - name: petId
          in: path
          required: true
          schema:
            type: integer
            example: 42
        - name: verbose
          in: query
          required: true
          schema:
            type: boolean
      responses:
        "200":
          description: ok
  /nodes:
    post:
      requestBody:
        content:
          application/json:
            schema:
              $ref: "#/components/schemas/Node"
      responses:
        "201":
          description: created
components:
  schemas:
    Node:
      type: object
      properties:
        name:
          type: string
        next:
          $ref: "#/components/schemas/Node"
`
	res, err := Import(spec, DefaultOptions())
	if err != nil {
		t.Fatalf("Import failed: %v", err)
	}
	if res.Format != "openapi" {
		t.Fatalf("Format = %q, want openapi", res.Format)
	}
	if res.BaseURL != "https://petstore.example.test/api" {
		t.Fatalf("BaseURL = %q", res.BaseURL)
	}
	if res.UserVariables["petId"] != "42" {
		t.Fatalf("UserVariables[petId] = %q, want 42", res.UserVariables["petId"])
	}
	if len(res.Requests) != 2 {
		t.Fatalf("Requests = %d, want 2", len(res.Requests))
	}
	// Paths sorted alphabetically: /nodes then /pets/${petId}
	if res.Requests[0]["path"] != "/nodes" || res.Requests[0]["expected_status"] != 201 {
		t.Fatalf("first req = %v", res.Requests[0])
	}
	if res.Requests[1]["path"] != "/pets/${petId}" {
		t.Fatalf("second req path = %v", res.Requests[1]["path"])
	}
	params := res.Requests[1]["params"].(map[string]any)
	if params["verbose"] != "true" {
		t.Fatalf("verbose query param = %v", params["verbose"])
	}
}

func TestImportHARFiltering(t *testing.T) {
	har := `{
  "log": {
    "version": "1.2",
    "entries": [
      {
        "request": {
          "method": "GET",
          "url": "https://app.example.test/assets/app.js",
          "headers": []
        },
        "response": {"status": 200, "content": {"mimeType": "application/javascript"}}
      },
      {
        "request": {
          "method": "GET",
          "url": "https://analytics.other.test/track",
          "headers": []
        },
        "response": {"status": 204, "content": {"mimeType": "text/plain"}}
      },
      {
        "request": {
          "method": "GET",
          "url": "https://app.example.test/api/v1/profile?expand=roles",
          "headers": [
            {"name": ":method", "value": "GET"},
            {"name": "Cookie", "value": "sid=abc123"}
          ]
        },
        "response": {"status": 200, "content": {"mimeType": "application/json"}}
      },
      {
        "request": {
          "method": "GET",
          "url": "https://app.example.test/api/v1/items",
          "headers": []
        },
        "response": {"status": 200, "content": {"mimeType": "application/json"}}
      }
    ]
  }
}`
	res, err := Import(har, DefaultOptions())
	if err != nil {
		t.Fatalf("Import HAR failed: %v", err)
	}
	if res.Format != "har" {
		t.Fatalf("Format = %q, want har", res.Format)
	}
	if res.BaseURL != "https://app.example.test" {
		t.Fatalf("BaseURL = %q", res.BaseURL)
	}
	if len(res.Requests) != 2 {
		t.Fatalf("Requests = %d, want 2", len(res.Requests))
	}
	if res.SkippedEntries != 2 {
		t.Fatalf("SkippedEntries = %d, want 2", res.SkippedEntries)
	}
	hdrs := res.Requests[0]["headers"].(map[string]any)
	if hdrs["Cookie"] != "${__P(cookie,)}" {
		t.Fatalf("Cookie header = %v", hdrs["Cookie"])
	}
	if _, hasPseudo := hdrs[":method"]; hasPseudo {
		t.Fatalf("pseudo-header :method was not stripped")
	}
}
