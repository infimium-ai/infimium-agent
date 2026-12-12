package planning

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
)

func TestValidatePlanSchemaAndWorkGraphCycles(t *testing.T) {
	validPlan := &model.Plan{
		Requirements: []model.Requirement{
			{ID: "R1", Text: "Add request throttling for public endpoints", Acceptance: "Requests over threshold return HTTP 429"},
		},
		Design: &model.Design{
			Summary:    "Enforce token bucket middleware before handlers",
			Decisions:  []string{"R1: Apply per-IP sliding window in src/rate_limiter.ts"},
			Risks:      []string{"R1: Shared NAT IPs could share limits"},
			References: []string{"src/rate_limiter.ts"},
		},
		Tasks: []model.Task{
			{
				ID:           "T1",
				Title:        "Wire rate limiter into HTTP router",
				DependsOn:    []string{},
				Requirements: []string{"R1"},
				Details:      []string{"Update src/rate_limiter.ts to return HTTP 429 when burst limit is exceeded."},
			},
		},
	}
	if err := ValidatePlanSchema(validPlan); err != nil {
		t.Fatalf("expected valid plan, got %v", err)
	}

	// Cycle detection in CompileWorkGraph
	cyclic := WorkGraph{
		Units: []WorkUnit{
			{ID: "T1", Title: "First task", DependsOn: []string{"T2"}, ActionIDs: []string{"A1"}},
			{ID: "T2", Title: "Second task", DependsOn: []string{"T1"}, ActionIDs: []string{"A2"}},
		},
	}
	actions := []ActionItem{
		{ID: "A1", Requirements: []string{"R1"}, FileIDs: []string{"F1"}, Text: "Edit src/rate_limiter.ts"},
		{ID: "A2", Requirements: []string{"R1"}, FileIDs: []string{"F1"}, Text: "Verify src/rate_limiter.ts"},
	}
	catalog := []model.CatalogFile{{ID: "F1", Path: "src/rate_limiter.ts"}}
	if _, err := CompileWorkGraph(cyclic, actions, validPlan.Requirements, catalog); err == nil {
		t.Fatal("expected cyclic work graph to fail compilation")
	}
}

func TestPlanningSnapshotsRefreshAssertCurrentAndPrune(t *testing.T) {
	proj := t.TempDir()
	srcDir := filepath.Join(proj, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fileA := filepath.Join(srcDir, "orders.ts")
	if err := os.WriteFile(fileA, []byte("export function listOrders() { return []; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	dbDir := t.TempDir()
	mapDB := filepath.Join(dbDir, "maps.db")
	db, err := sql.Open("sqlite", mapDB)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	realProj, _ := filepath.EvalSymlinks(proj)
	if realProj == "" {
		realProj = proj
	}

	ps, err := NewPlanningSnapshots(db, mapDB, realProj)
	if err != nil {
		t.Fatalf("NewPlanningSnapshots: %v", err)
	}
	snap, err := ps.Refresh("list orders")
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if snap.ID == "" || snap.ManifestHash == "" {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}

	// Unmodified project passes freshness check
	if err := ps.AssertCurrent(snap); err != nil {
		t.Fatalf("expected snapshot to be current: %v", err)
	}

	// Modify file -> snapshot becomes stale
	if err := os.WriteFile(fileA, []byte("export function listOrders() { return [1]; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ps.AssertCurrent(snap); err == nil {
		t.Fatal("expected AssertCurrent to fail after modifying source file")
	}

	if _, err := ps.Prune(); err != nil {
		t.Fatalf("Prune failed: %v", err)
	}
}

func TestRefinePromptAndRequiredQuestions(t *testing.T) {
	ref, err := RefinePrompt("add rate limiting to checkout API without changing existing response format")
	if err != nil {
		t.Fatalf("RefinePrompt: %v", err)
	}
	if ref.Refined == "" {
		t.Fatalf("expected non-empty refined prompt: %+v", ref)
	}
}
