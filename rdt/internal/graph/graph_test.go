package graph

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func seedGraphFixture(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	srcDir := filepath.Join(root, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rateFile := filepath.Join(srcDir, "rate_limiter.ts")
	ratingFile := filepath.Join(srcDir, "rating.ts")
	if err := os.WriteFile(rateFile, []byte("export function applyRateLimit(ip: string) { return throttle(ip); }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ratingFile, []byte("export function canRate(userId: string) { return true; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(t.TempDir(), "infimium.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`
		CREATE TABLE symbol_locations(symbol_name TEXT, file_path TEXT, line_start INTEGER);
		CREATE TABLE file_imports(source_file TEXT, imported_file TEXT);
	`)
	if err != nil {
		t.Fatal(err)
	}
	realRoot, _ := filepath.EvalSymlinks(root)
	if realRoot == "" {
		realRoot = root
	}
	_, err = db.Exec(`INSERT INTO symbol_locations VALUES (?, ?, ?), (?, ?, ?)`,
		"applyRateLimit", filepath.Join(realRoot, "src", "rate_limiter.ts"), 1,
		"canRate", filepath.Join(realRoot, "src", "rating.ts"), 1,
	)
	if err != nil {
		t.Fatal(err)
	}
	return realRoot, dbPath
}

func TestEngineerGraphAndIndexedCatalog(t *testing.T) {
	root, dbPath := seedGraphFixture(t)
	g, err := EngineerGraph(EngineerGraphOptions{
		DBPath:  dbPath,
		Project: root,
		Task:    "Add API rate limiting and throttle requests by IP",
	})
	if err != nil {
		t.Fatalf("EngineerGraph failed: %v", err)
	}
	if g.Intent != "rate-limiting" {
		t.Fatalf("expected rate-limiting intent, got %s", g.Intent)
	}
	if len(g.Nodes) == 0 {
		t.Fatal("expected at least one matched graph node")
	}
	foundLimiter := false
	for _, n := range g.Nodes {
		if n.Path == "src/rate_limiter.ts" {
			foundLimiter = true
		}
	}
	if !foundLimiter {
		t.Fatalf("expected src/rate_limiter.ts in nodes, got %+v", g.Nodes)
	}

	cat, err := IndexedCatalog(dbPath, root)
	if err != nil {
		t.Fatalf("IndexedCatalog: %v", err)
	}
	if len(cat) != 2 {
		t.Fatalf("expected 2 catalog entries, got %d", len(cat))
	}
}
