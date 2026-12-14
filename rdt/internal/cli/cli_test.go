package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	_ "modernc.org/sqlite"
)

func TestCLIHelpDoctorGraphAndMapHostOnly(t *testing.T) {
	staticFS := fstest.MapFS{
		"index.html": {Data: []byte("<html></html>")},
	}

	// 1. help
	var out, errBuf bytes.Buffer
	code := Run(context.Background(), []string{"help"}, staticFS, strings.NewReader(""), &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "Private Infimium flagship preview") {
		t.Fatalf("unexpected help output: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// 2. Rejected retired flags
	out.Reset()
	errBuf.Reset()
	code = Run(context.Background(), []string{"map", "--project", "/tmp", "--agent", "codex"}, staticFS, strings.NewReader(""), &out, &errBuf)
	if code == 0 || !strings.Contains(errBuf.String(), "unavailable in this edition") {
		t.Fatalf("expected --agent rejection: code=%d err=%q", code, errBuf.String())
	}

	// Setup indexed fixture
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

	// 3. doctor --host-only --local-dev
	out.Reset()
	errBuf.Reset()
	code = Run(context.Background(), []string{
		"doctor", "--project", realProj, "--graph-db", graphDB, "--map-db", mapDB, "--local-dev", "--host-only",
	}, staticFS, strings.NewReader(""), &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "Ready.") {
		t.Fatalf("expected doctor ready: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// 4. graph
	out.Reset()
	errBuf.Reset()
	code = Run(context.Background(), []string{
		"graph", "Add rate limiting to API endpoints", "--project", realProj, "--graph-db", graphDB, "--map-db", mapDB, "--local-dev",
	}, staticFS, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("graph failed: code=%d err=%q", code, errBuf.String())
	}
	var graphOut map[string]any
	if err := json.Unmarshal(out.Bytes(), &graphOut); err != nil || graphOut["intent"] != "rate-limiting" {
		t.Fatalf("unexpected graph json: %v %s", err, out.String())
	}

	// 5. map --host-only
	out.Reset()
	errBuf.Reset()
	code = Run(context.Background(), []string{
		"map", "Add rate limiting to API endpoints", "--project", realProj, "--graph-db", graphDB, "--map-db", mapDB, "--local-dev", "--host-only",
	}, staticFS, strings.NewReader(""), &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "Map ") {
		t.Fatalf("map failed: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// 6. getmap
	out.Reset()
	errBuf.Reset()
	code = Run(context.Background(), []string{
		"getmap", "--project", realProj, "--graph-db", graphDB, "--map-db", mapDB, "--local-dev",
	}, staticFS, strings.NewReader(""), &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), `"title"`) {
		t.Fatalf("getmap failed: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
}
