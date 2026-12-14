package server

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	_ "modernc.org/sqlite"

	"github.com/infimium-ai/infimium-agent/rdt/internal/access"
	"github.com/infimium-ai/infimium-agent/rdt/internal/service"
)

func setupTestWorkspaceBackend(t *testing.T) (WorkspaceBackend, string) {
	t.Helper()
	proj := t.TempDir()
	srcDir := filepath.Join(proj, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(srcDir, "rate_limiter.ts")
	if err := os.WriteFile(filePath, []byte("export function applyRateLimit(ip: string) { return ip; }\n"), 0o644); err != nil {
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
	t.Cleanup(func() { ws.Close() })
	return WorkspaceBackend{WS: ws}, realProj
}

func TestLoopbackServerSecurityAndAPIRoutes(t *testing.T) {
	backend, proj := setupTestWorkspaceBackend(t)
	staticFS := fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><html><body>Infimium UI</body></html>")},
	}

	srv, err := StartServer(backend, Options{
		Port:     19435,
		StaticFS: staticFS,
	})
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close(2000)

	base := strings.Split(srv.URL, "/#")[0]

	// 1. Static UI served with CSP & security headers
	resp, err := http.Get(base + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "Infimium UI") {
		t.Fatalf("unexpected static UI response: %d %s", resp.StatusCode, string(body))
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatalf("missing security headers: %+v", resp.Header)
	}

	// 2. Unauthorized /api/status -> 401
	unauthResp, err := http.Get(base + "/api/status")
	if err != nil {
		t.Fatal(err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without bearer token, got %d", unauthResp.StatusCode)
	}

	// 3. Cross-origin request -> 403
	crossReq, _ := http.NewRequest(http.MethodGet, base+"/api/status", nil)
	crossReq.Header.Set("Authorization", "Bearer "+srv.Token)
	crossReq.Header.Set("Origin", "http://evil.example")
	crossResp, err := http.DefaultClient.Do(crossReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = crossResp.Body.Close()
	if crossResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin request, got %d", crossResp.StatusCode)
	}

	// 4. Authorized /api/status -> 200
	doJSON := func(method, path string, payload any) (int, map[string]any) {
		t.Helper()
		var rdr io.Reader
		if payload != nil {
			b, _ := json.Marshal(payload)
			rdr = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, base+path, rdr)
		req.Header.Set("Authorization", "Bearer "+srv.Token)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}

	code, status := doJSON(http.MethodGet, "/api/status", nil)
	if code != http.StatusOK || status["project"] != proj || status["mode"] != "local-development" {
		t.Fatalf("unexpected /api/status: %d %+v", code, status)
	}

	// 5. POST /api/map create + POST /api/getmap
	code, created := doJSON(http.MethodPost, "/api/map", map[string]any{
		"action": "create",
		"task":   "Add rate limiting to API endpoints",
	})
	if code != http.StatusOK || created["id"] == "" {
		t.Fatalf("unexpected /api/map create: %d %+v", code, created)
	}
	code, fetched := doJSON(http.MethodPost, "/api/getmap", map[string]any{
		"id": created["id"],
	})
	if code != http.StatusOK || fetched["id"] != created["id"] {
		t.Fatalf("unexpected /api/getmap: %d %+v", code, fetched)
	}

	// 6. GET /api/observability/pulse
	code, pulse := doJSON(http.MethodGet, "/api/observability/pulse", nil)
	if code != http.StatusOK || pulse["projectPath"] != proj {
		t.Fatalf("unexpected /api/observability/pulse: %d %+v", code, pulse)
	}
}
