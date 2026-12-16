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

func TestImportSwagger2BodyAndBasePath(t *testing.T) {
	spec := `{
  "swagger": "2.0",
  "schemes": ["https"],
  "host": "legacy.example.test:8443",
  "basePath": "/v2",
  "paths": {
    "/users/{userId}": {
      "post": {
        "operationId": "updateUser",
        "parameters": [
          {"name": "userId", "in": "path", "required": true, "type": "integer"},
          {"name": "body", "in": "body", "schema": {"$ref": "#/definitions/UserInput"}}
        ],
        "responses": {
          "202": {"description": "accepted"}
        }
      }
    }
  },
  "definitions": {
    "UserInput": {
      "type": "object",
      "properties": {
        "email": {"type": "string", "format": "email"},
        "active": {"type": "boolean"}
      }
    }
  }
}`
	res, err := Import(spec, DefaultOptions())
	if err != nil {
		t.Fatalf("Import Swagger 2 failed: %v", err)
	}
	if res.Format != "openapi" {
		t.Fatalf("Format = %q, want openapi", res.Format)
	}
	if res.BaseURL != "https://legacy.example.test:8443/v2" {
		t.Fatalf("BaseURL = %q", res.BaseURL)
	}
	if res.UserVariables["userId"] != "1" {
		t.Fatalf("UserVariables[userId] = %q, want 1", res.UserVariables["userId"])
	}
	if len(res.Requests) != 1 {
		t.Fatalf("Requests = %d, want 1", len(res.Requests))
	}
	req := res.Requests[0]
	if req["path"] != "/users/${userId}" || req["expected_status"] != 202 {
		t.Fatalf("req = %v", req)
	}
	body, _ := req["body"].(string)
	if !strings.Contains(body, `"user@example.com"`) {
		t.Fatalf("synthesized body = %q", body)
	}
}

func TestImportCurlMultiCommandFlagsAndWindowsContinuation(t *testing.T) {
	raw := "curl -G https://api.example.test/search ^\n" +
		"  -d q=jmeter -d limit=10\n" +
		"curl --json '{\"sku\":\"A1\"}' -u alice:s3cr3t https://api.example.test/items\n" +
		"curl https://other.example.test/ignored\n"

	opts := DefaultOptions()
	res, err := Import(raw, opts)
	if err != nil {
		t.Fatalf("Import failed: %v", err)
	}
	if len(res.Requests) != 2 {
		t.Fatalf("Requests = %d, want 2 (skipped %d)", len(res.Requests), res.SkippedEntries)
	}
	if res.SkippedEntries != 1 {
		t.Fatalf("SkippedEntries = %d, want 1", res.SkippedEntries)
	}
	getReq := res.Requests[0]
	if getReq["method"] != "GET" || getReq["path"] != "/search" {
		t.Fatalf("getReq = %v", getReq)
	}
	params := getReq["params"].(map[string]any)
	if params["q"] != "jmeter" || params["limit"] != "10" {
		t.Fatalf("params = %v", params)
	}

	postReq := res.Requests[1]
	if postReq["method"] != "POST" || postReq["body"] != `{"sku":"A1"}` {
		t.Fatalf("postReq = %v", postReq)
	}
	hdrs := postReq["headers"].(map[string]any)
	if hdrs["Authorization"] != "Basic ${__P(basic_auth,)}" {
		t.Fatalf("Authorization = %v", hdrs["Authorization"])
	}
	if hdrs["Content-Type"] != "application/json" || hdrs["Accept"] != "application/json" {
		t.Fatalf("json headers = %v", hdrs)
	}

	// Verify RedactSecrets=false preserves literal Authorization header with warning.
	optsNoRedact := DefaultOptions()
	optsNoRedact.RedactSecrets = false
	resLit, err := Import("curl -H 'Authorization: Bearer raw-tok' https://api.example.test/me", optsNoRedact)
	if err != nil {
		t.Fatalf("Import no-redact failed: %v", err)
	}
	if got := resLit.Requests[0]["headers"].(map[string]any)["Authorization"]; got != "Bearer raw-tok" {
		t.Fatalf("expected literal Authorization when RedactSecrets=false, got %v", got)
	}
	if len(resLit.Warnings) == 0 {
		t.Fatal("expected warning for literal Authorization header")
	}
}

func TestImportOpenAPIFiltersAndMaxRequests(t *testing.T) {
	spec := `
openapi: "3.0.0"
servers:
  - url: https://api.example.test
paths:
  /a:
    get: { responses: { "200": { description: ok } } }
    post: { responses: { "201": { description: created } } }
  /b:
    get: { responses: { "200": { description: ok } } }
  /admin/stats:
    get: { responses: { "200": { description: ok } } }
`
	opts := DefaultOptions()
	opts.IncludeMethods = []string{"GET"}
	opts.IncludePaths = []string{"/a", "/b"}
	opts.MaxRequests = 1

	res, err := Import(spec, opts)
	if err != nil {
		t.Fatalf("Import filtered failed: %v", err)
	}
	if len(res.Requests) != 1 || res.Requests[0]["path"] != "/a" {
		t.Fatalf("Requests = %v", res.Requests)
	}
	if res.SkippedEntries != 3 {
		t.Fatalf("SkippedEntries = %d, want 3", res.SkippedEntries)
	}
}

func TestImportHARPostTextAndParams(t *testing.T) {
	har := `{
  "log": {
    "version": "1.2",
    "entries": [
      {
        "request": {
          "method": "GET",
          "url": "https://app.example.test/app.js",
          "headers": []
        },
        "response": {"status": 200, "content": {"mimeType": "application/javascript"}}
      },
      {
        "request": {
          "method": "POST",
          "url": "https://app.example.test/api/json",
          "headers": [],
          "postData": {"mimeType": "application/json", "text": "{\"a\":1}"}
        },
        "response": {"status": 201, "content": {"mimeType": "application/json"}}
      },
      {
        "request": {
          "method": "POST",
          "url": "https://app.example.test/api/form",
          "headers": [],
          "postData": {
            "mimeType": "application/x-www-form-urlencoded",
            "params": [{"name": "u", "value": "bob"}]
          }
        },
        "response": {"status": 200, "content": {"mimeType": "application/json"}}
      }
    ]
  }
}`
	opts := DefaultOptions()
	opts.ExcludeStatic = false
	res, err := Import(har, opts)
	if err != nil {
		t.Fatalf("Import HAR POST failed: %v", err)
	}
	if len(res.Requests) != 3 {
		t.Fatalf("Requests = %d, want 3 (ExcludeStatic=false)", len(res.Requests))
	}
	if res.Requests[1]["body"] != `{"a":1}` || res.Requests[1]["expected_status"] != 201 {
		t.Fatalf("json entry = %v", res.Requests[1])
	}
	if res.Requests[2]["body"] != "u=bob" {
		t.Fatalf("form entry = %v", res.Requests[2])
	}
}
