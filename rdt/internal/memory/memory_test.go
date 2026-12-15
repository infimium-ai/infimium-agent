package memory

import (
	"path/filepath"
	"testing"

	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
)

func TestMemoryBridgePublishSyncAndRetract(t *testing.T) {
	dir := t.TempDir()
	mapDB := filepath.Join(dir, "maps.db")
	memDB := filepath.Join(dir, "infimium.db")
	proj := filepath.Join(dir, "demo")

	bridge, err := NewMemoryBridge(mapDB, memDB, proj)
	if err != nil {
		t.Fatalf("NewMemoryBridge: %v", err)
	}
	defer bridge.Close()

	m := &model.Map{
		ID:       "11111111-1111-4111-8111-111111111111",
		Project:  proj,
		Title:    "Add rate limiting to API",
		Revision: 2,
		Approved: true,
		Tasks: []model.Task{
			{ID: "T1", Title: "Add middleware", State: "in-progress"},
		},
	}

	if st := bridge.Status(m.ID); st.State != "not-published" {
		t.Fatalf("expected not-published initially, got %+v", st)
	}

	pub, err := bridge.Publish(m)
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if pub.State != "published" || pub.Revision != 2 {
		t.Fatalf("unexpected publish status: %+v", pub)
	}

	ctx := bridge.Context("rate limiting")
	if ctx.State == "unavailable" {
		t.Fatalf("expected readable memory context, got %+v", ctx)
	}

	retracted, err := bridge.Retract(m.ID)
	if err != nil {
		t.Fatalf("Retract: %v", err)
	}
	if retracted.State != "retracted" {
		t.Fatalf("expected retracted status, got %+v", retracted)
	}
}
