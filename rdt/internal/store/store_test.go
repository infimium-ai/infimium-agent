package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/infimium-ai/infimium-agent/rdt/internal/access"
	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
)

type stubCalendarDelegate struct {
	st   *MapStore
	proj string
}

func (d stubCalendarDelegate) CreateScheduledDraft(task string, sched *ScheduleInput) (*model.Map, error) {
	return d.st.Create(model.Graph{
		RetrievalVersion: 2,
		Project:          d.proj,
		Task:             task,
		Intent:           "general",
		Relevance:        "supported",
		Nodes:            []model.GraphNode{},
		Edges:            []model.GraphEdge{},
		Questions:        []string{},
		Warnings:         []string{},
	}, sched)
}
func (d stubCalendarDelegate) DispatchRegenerate(context.Context, string, int) (*model.Map, error) {
	return nil, nil
}
func (d stubCalendarDelegate) TraceGeneration(_ context.Context, _ string, work func(context.Context) (*model.Map, error)) (*model.Map, error) {
	return work(context.Background())
}
func (d stubCalendarDelegate) PublishScheduledDraft(string) {}

func TestMapStoreLifecycleAndOptimisticLocking(t *testing.T) {
	rawProj := t.TempDir()
	proj, err := filepath.EvalSymlinks(rawProj)
	if err != nil {
		proj = rawProj
	}
	srcDir := filepath.Join(proj, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	serverFile := filepath.Join(srcDir, "server.ts")
	if err := os.WriteFile(serverFile, []byte("export function startServer() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	mapDB := filepath.Join(t.TempDir(), "maps.db")
	st, err := NewMapStore(mapDB)
	if err != nil {
		t.Fatalf("NewMapStore: %v", err)
	}
	defer st.Close()

	g := model.Graph{
		RetrievalVersion: 2,
		Project:          proj,
		Task:             "Add rate limiting to API endpoints",
		Intent:           "rate-limiting",
		Relevance:        "supported",
		Nodes: []model.GraphNode{
			{
				File:     serverFile,
				Path:     "src/server.ts",
				Language: "typescript",
				Exists:   true,
				Matched:  true,
				Symbols:  []model.SymbolRef{{Name: "startServer", Line: 1}},
			},
		},
		Edges:     []model.GraphEdge{},
		Questions: []string{},
		Warnings:  []string{},
	}

	created, err := st.Create(g, nil)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.Revision != 1 || created.Approved {
		t.Fatalf("unexpected created map: rev=%d approved=%v", created.Revision, created.Approved)
	}

	// Refine plan
	plan := &model.Plan{
		Requirements: []model.Requirement{
			{ID: "R1", Text: "Throttle excessive requests", Acceptance: "Returns HTTP 429"},
		},
		Design: &model.Design{
			Summary:    "Add rate limiting middleware in src/server.ts",
			Decisions:  []string{"R1: Enforced per client IP in src/server.ts"},
			Risks:      []string{"R1: Memory growth on high unique IP volume"},
			References: []string{"src/server.ts"},
		},
		Tasks: []model.Task{
			{
				ID:           "T1",
				Title:        "Add middleware to src/server.ts",
				DependsOn:    []string{},
				Requirements: []string{"R1"},
				Details:      []string{"Register rate-limit middleware in startServer inside src/server.ts."},
			},
		},
	}

	refined, err := st.Update(created.ID, g.Project, created.Revision, "refine", "", "", plan, UpdateOptions{})
	if err != nil {
		t.Fatalf("Update refine: %v", err)
	}
	if refined.Revision != 2 || !refined.Refined {
		t.Fatalf("unexpected refined map: rev=%d refined=%v", refined.Revision, refined.Refined)
	}

	// Stale revision must fail
	if _, err := st.Update(created.ID, g.Project, 1, "approve", "", "", nil, UpdateOptions{}); err == nil {
		t.Fatal("expected optimistic locking error on stale revision")
	}

	// Approve
	approved, err := st.Update(created.ID, g.Project, refined.Revision, "approve", "", "", nil, UpdateOptions{})
	if err != nil {
		t.Fatalf("Update approve: %v", err)
	}
	if !approved.Approved {
		t.Fatal("expected approved=true")
	}

	// Handoff + complete
	handed, err := st.Update(created.ID, g.Project, approved.Revision, "handoff", "T1", "", nil, UpdateOptions{})
	if err != nil {
		t.Fatalf("Update handoff: %v", err)
	}
	completed, err := st.Update(created.ID, g.Project, handed.Revision, "complete", "T1", "Middleware added and verified with curl", nil, UpdateOptions{})
	if err != nil {
		t.Fatalf("Update complete: %v", err)
	}
	if completed.Tasks[0].State != "reported-complete" {
		t.Fatalf("expected reported-complete, got %s", completed.Tasks[0].State)
	}

	// Delete
	del, err := st.Delete(created.ID, g.Project, completed.Revision)
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if deleted, _ := del["deleted"].(bool); !deleted {
		t.Fatalf("expected deleted=true, got %+v", del)
	}
}

func TestStructuredPatchAndCalendarReminders(t *testing.T) {
	patch := StructuredPatch("a.txt", "a.txt", "alpha\nbeta\ngamma\n", "alpha\nbeta2\ngamma\n", 1)
	if len(patch.Hunks) != 1 || !strings.Contains(strings.Join(patch.Hunks[0].Lines, "\n"), "+beta2") {
		t.Fatalf("unexpected structured patch: %+v", patch)
	}

	dir := t.TempDir()
	st, err := NewMapStore(filepath.Join(dir, "maps.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	acc := access.CreateAccess(access.Options{LocalDev: true})
	cal := NewCalendarService(st, "/tmp/test-proj", acc, false)
	defer cal.Close()

	del := stubCalendarDelegate{st: st, proj: "/tmp/test-proj"}
	res, err := cal.Dispatch(map[string]any{
		"action":     "create",
		"task":       "Review Q4 rate limits",
		"date":       "2026-12-20",
		"timezone":   "UTC",
		"requestKey": "33333333-3333-4333-8333-333333333333",
	}, del, false)
	if err != nil {
		t.Fatalf("calendar create reminder failed: %v", err)
	}
	if res == nil {
		t.Fatal("expected non-nil reminder result")
	}

	listRes, err := cal.Dispatch(map[string]any{
		"action":   "list",
		"from":     "2026-12-01",
		"to":       "2026-12-31",
		"timezone": "UTC",
	}, nil, false)
	if err != nil || listRes == nil {
		t.Fatalf("calendar list failed: %v", err)
	}
}
