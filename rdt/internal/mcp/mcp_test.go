package mcp

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/infimium-ai/infimium-agent/rdt/internal/access"
	"github.com/infimium-ai/infimium-agent/rdt/internal/server"
	"github.com/infimium-ai/infimium-agent/rdt/internal/service"
)

func TestMCPStdioInitializeListAndCallTools(t *testing.T) {
	proj := t.TempDir()
	srcDir := filepath.Join(proj, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "rate_limiter.ts"), []byte("export function applyRateLimit(ip: string) { return ip; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	realProj, _ := filepath.EvalSymlinks(proj)
	if realProj == "" {
		realProj = proj
	}

	dataDir := t.TempDir()
	graphDB := filepath.Join(dataDir, "infimium.db")
	mapDB := filepath.Join(dataDir, "maps.db")

	db, err := sql.Open("sqlite", graphDB)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE symbol_locations(symbol_name TEXT, file_path TEXT, line_start INTEGER);
		CREATE TABLE file_imports(source_file TEXT, imported_file TEXT);
		INSERT INTO symbol_locations VALUES ('applyRateLimit', ?, 1);
	`, filepath.Join(realProj, "src", "rate_limiter.ts"))
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}

	ws, err := service.CreateWorkspaceService(service.WorkspaceOptions{
		Project:  realProj,
		GraphDB:  graphDB,
		MapDB:    mapDB,
		MemoryDB: graphDB,
		Access:   access.CreateAccess(access.Options{LocalDev: true}),
	})
	if err != nil {
		t.Fatalf("CreateWorkspaceService: %v", err)
	}
	backend := server.WorkspaceBackend{WS: ws}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"graph_engineering","arguments":{"task":"Add rate limiting to API endpoints"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"infimium_map","arguments":{"action":"create","task":"Add rate limiting to API endpoints"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"infimium_getmap","arguments":{"view":"overview"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"infimium_getmap","arguments":{"view":"task"}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := ServeStdio(context.Background(), backend, strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeStdio: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 6 {
		t.Fatalf("expected 6 JSON-RPC responses (notification skipped), got %d:\n%s", len(lines), out.String())
	}

	var listResp map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	tools := listResp["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 3 {
		t.Fatalf("expected 3 MCP tools, got %d", len(tools))
	}

	var getMapResp map[string]any
	if err := json.Unmarshal([]byte(lines[4]), &getMapResp); err != nil {
		t.Fatalf("unmarshal infimium_getmap: %v", err)
	}
	resObj := getMapResp["result"].(map[string]any)
	if isErr, _ := resObj["isError"].(bool); isErr {
		t.Fatalf("expected overview getmap to succeed, got %+v", resObj)
	}

	// id=6: view=task without taskId must return isError=true
	var badTaskResp map[string]any
	if err := json.Unmarshal([]byte(lines[5]), &badTaskResp); err != nil {
		t.Fatalf("unmarshal bad view=task: %v", err)
	}
	if isErr, _ := badTaskResp["result"].(map[string]any)["isError"].(bool); !isErr {
		t.Fatalf("expected isError=true for view=task without taskId, got %+v", badTaskResp)
	}
}
