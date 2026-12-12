package contracts

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
)

func TestCompareOpenAPIAndJSONSchemaContracts(t *testing.T) {
	beforeOpenAPI := map[string]any{
		"openapi": "3.0.3",
		"paths": map[string]any{
			"/orders": map[string]any{
				"get": map[string]any{
					"responses": map[string]any{
						"200": map[string]any{
							"content": map[string]any{
								"application/json": map[string]any{
									"schema": map[string]any{
										"type":     "object",
										"required": []any{"id"},
										"properties": map[string]any{
											"id":     map[string]any{"type": "string"},
											"status": map[string]any{"type": "string"},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}

	afterBreaking := map[string]any{
		"openapi": "3.0.3",
		"paths": map[string]any{
			"/orders": map[string]any{
				"get": map[string]any{
					"responses": map[string]any{
						"200": map[string]any{
							"content": map[string]any{
								"application/json": map[string]any{
									"schema": map[string]any{
										"type":     "object",
										"required": []any{"id"},
										"properties": map[string]any{
											"id": map[string]any{"type": "integer"},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}

	findings := CompareContract(beforeOpenAPI, afterBreaking, "openapi")
	if len(findings) == 0 {
		t.Fatal("expected breaking OpenAPI contract findings")
	}
	hasBreaking := false
	for _, f := range findings {
		if f.Severity == "breaking" {
			hasBreaking = true
		}
	}
	if !hasBreaking {
		t.Fatalf("expected breaking severity finding, got %+v", findings)
	}

	// Unchanged JSON schema produces 0 findings
	schema := map[string]any{
		"type":     "object",
		"required": []any{"id"},
		"properties": map[string]any{
			"id": map[string]any{"type": "string"},
		},
	}
	if got := CompareContract(schema, schema, "json-schema"); len(got) != 0 {
		t.Fatalf("expected identical schema to have 0 findings, got %+v", got)
	}
}

func TestCaptureAndInspectContracts(t *testing.T) {
	rawProj := t.TempDir()
	proj, err := filepath.EvalSymlinks(rawProj)
	if err != nil {
		proj = rawProj
	}
	apiPath := filepath.Join(proj, "openapi.json")
	if err := os.WriteFile(apiPath, []byte(`{"openapi":"3.0.0","paths":{"/ping":{"get":{"responses":{"200":{"description":"ok"}}}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	m := &model.Map{
		Project: proj,
		VerificationContract: &model.VerificationContract{
			Files: []string{"openapi.json"},
			APIs:  []model.ContractAPI{{Path: "openapi.json", Kind: "openapi"}},
		},
	}
	baseline, err := CaptureContracts(m, []string{proj})
	if err != nil {
		t.Fatalf("CaptureContracts: %v", err)
	}
	m.ContractBaseline = baseline
	insp := InspectContracts(m)
	if insp.State != "compatible-with-supported-rules" {
		t.Fatalf("expected compatible-with-supported-rules state, got %+v", insp)
	}

	// Remove /ping path -> breaking
	if err := os.WriteFile(apiPath, []byte(`{"openapi":"3.0.0","paths":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	insp2 := InspectContracts(m)
	if insp2.State != "breaking" {
		t.Fatalf("expected breaking state after path removal, got %+v", insp2)
	}
}
