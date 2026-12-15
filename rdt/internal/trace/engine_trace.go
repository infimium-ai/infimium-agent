package trace

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
)

type ctxKey struct{}

type traceContext struct {
	trace    *EngineTrace
	runID    string
	mapID    string
	parentID string
}

type TraceSpanRecord struct {
	ID         string         `json:"id"`
	RunID      string         `json:"run_id"`
	ParentID   *string        `json:"parent_id"`
	Label      string         `json:"label"`
	Kind       string         `json:"kind"`
	StartedAt  int64          `json:"started_at"`
	FinishedAt *int64         `json:"finished_at"`
	State      string         `json:"state"`
	Metrics    map[string]any `json:"metrics"`
}

type TraceRunRecord struct {
	ID         string            `json:"id"`
	Project    string            `json:"project"`
	MapID      string            `json:"map_id"`
	Model      *string           `json:"model"`
	StartedAt  int64             `json:"started_at"`
	FinishedAt *int64            `json:"finished_at"`
	State      string            `json:"state"`
	OwnerPID   *int              `json:"owner_pid,omitempty"`
	Spans      []TraceSpanRecord `json:"spans"`
}

type EngineTrace struct {
	db          *sql.DB
	project     string
	mu          sync.Mutex
	activeRuns  map[string]bool
	deletedRuns map[string]bool
	closed      bool
}

func ownerAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func NewEngineTrace(db *sql.DB, project string) (*EngineTrace, error) {
	_, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS premium_trace_runs(id TEXT PRIMARY KEY, project TEXT NOT NULL, map_id TEXT NOT NULL, model TEXT, started_at INTEGER NOT NULL, finished_at INTEGER, state TEXT NOT NULL);
		CREATE TABLE IF NOT EXISTS premium_trace_spans(id TEXT PRIMARY KEY, run_id TEXT NOT NULL, parent_id TEXT, label TEXT NOT NULL, kind TEXT NOT NULL, started_at INTEGER NOT NULL, finished_at INTEGER, state TEXT NOT NULL, metrics TEXT NOT NULL);
		CREATE INDEX IF NOT EXISTS premium_trace_project ON premium_trace_runs(project,started_at);
		CREATE INDEX IF NOT EXISTS premium_trace_run ON premium_trace_spans(run_id,started_at);
	`)
	if err != nil {
		return nil, err
	}
	hasOwnerPID := false
	rows, err := db.Query(`PRAGMA table_info(premium_trace_runs)`)
	if err == nil {
		for rows.Next() {
			var cid int
			var name, colType string
			var notnull, pk int
			var dflt sql.NullString
			if err := rows.Scan(&cid, &name, &colType, &notnull, &dflt, &pk); err == nil && name == "owner_pid" {
				hasOwnerPID = true
			}
		}
		rows.Close()
	}
	if !hasOwnerPID {
		_, _ = db.Exec(`ALTER TABLE premium_trace_runs ADD COLUMN owner_pid INTEGER`)
	}
	runRows, err := db.Query(`SELECT id, owner_pid FROM premium_trace_runs WHERE project=? AND state='running'`, project)
	if err == nil {
		type staleRun struct {
			id  string
			pid sql.NullInt64
		}
		var stale []staleRun
		for runRows.Next() {
			var r staleRun
			if err := runRows.Scan(&r.id, &r.pid); err == nil {
				if !r.pid.Valid || !ownerAlive(int(r.pid.Int64)) {
					stale = append(stale, r)
				}
			}
		}
		runRows.Close()
		now := time.Now().UnixMilli()
		for _, r := range stale {
			_, _ = db.Exec(`UPDATE premium_trace_runs SET state='interrupted',finished_at=? WHERE id=?`, now, r.id)
			_, _ = db.Exec(`UPDATE premium_trace_spans SET state='interrupted',finished_at=? WHERE run_id=? AND state='running'`, now, r.id)
		}
	}
	return &EngineTrace{
		db:          db,
		project:     project,
		activeRuns:  map[string]bool{},
		deletedRuns: map[string]bool{},
	}, nil
}

func HasEngineTrace(ctx context.Context, tr *EngineTrace, mapID string) bool {
	active, ok := ctx.Value(ctxKey{}).(*traceContext)
	if !ok || active == nil {
		return false
	}
	if tr != nil && active.trace != tr {
		return false
	}
	if mapID != "" && active.mapID != mapID {
		return false
	}
	return true
}

// Run executes work inside a tracked trace run, returning the result and optional failed-state inspection.
func (t *EngineTrace) Run(ctx context.Context, mapID, modelName string, work func(context.Context) (any, bool, error)) (any, error) {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil, errors.New("Trace recorder is closed.")
	}
	if active, ok := ctx.Value(ctxKey{}).(*traceContext); ok && active != nil && active.trace == t && active.mapID == mapID {
		t.mu.Unlock()
		res, _, err := work(ctx)
		return res, err
	}
	id := uuid.NewString()
	t.activeRuns[id] = true
	t.mu.Unlock()

	var modelArg any
	if modelName != "" {
		modelArg = modelName
	}
	_, err := t.db.Exec(`INSERT INTO premium_trace_runs(id,project,map_id,model,started_at,finished_at,state,owner_pid) VALUES(?,?,?,?,?,NULL,?,?)`,
		id, t.project, mapID, modelArg, time.Now().UnixMilli(), "running", os.Getpid())
	if err != nil {
		t.mu.Lock()
		delete(t.activeRuns, id)
		t.mu.Unlock()
		return nil, err
	}

	childCtx := context.WithValue(ctx, ctxKey{}, &traceContext{trace: t, runID: id, mapID: mapID})
	defer func() {
		t.mu.Lock()
		closed := t.closed
		delete(t.activeRuns, id)
		delete(t.deletedRuns, id)
		t.mu.Unlock()
		if !closed {
			_, _ = t.db.Exec(`UPDATE premium_trace_spans SET state='interrupted',finished_at=? WHERE run_id=? AND state='running'`, time.Now().UnixMilli(), id)
		}
	}()

	res, failedResult, err := work(childCtx)
	t.mu.Lock()
	closed := t.closed
	t.mu.Unlock()
	if err != nil {
		if !closed {
			_, _ = t.db.Exec(`UPDATE premium_trace_runs SET state='failed',finished_at=? WHERE id=?`, time.Now().UnixMilli(), id)
		}
		return nil, err
	}
	if !closed {
		state := "completed"
		if failedResult {
			state = "failed"
		}
		_, _ = t.db.Exec(`UPDATE premium_trace_runs SET state=?,finished_at=? WHERE id=?`, state, time.Now().UnixMilli(), id)
	}
	return res, nil
}

func (t *EngineTrace) List(mapID string) ([]TraceRunRecord, error) {
	var rows *sql.Rows
	var err error
	if mapID != "" {
		rows, err = t.db.Query(`SELECT id,project,map_id,model,started_at,finished_at,state,owner_pid FROM premium_trace_runs WHERE project=? AND map_id=? ORDER BY started_at DESC LIMIT 20`, t.project, mapID)
	} else {
		rows, err = t.db.Query(`SELECT id,project,map_id,model,started_at,finished_at,state,owner_pid FROM premium_trace_runs WHERE project=? ORDER BY started_at DESC LIMIT 50`, t.project)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TraceRunRecord{}
	for rows.Next() {
		var r TraceRunRecord
		var modelVal sql.NullString
		var finVal sql.NullInt64
		var pidVal sql.NullInt64
		if err := rows.Scan(&r.ID, &r.Project, &r.MapID, &modelVal, &r.StartedAt, &finVal, &r.State, &pidVal); err != nil {
			return nil, err
		}
		if modelVal.Valid {
			s := modelVal.String
			r.Model = &s
		}
		if finVal.Valid {
			v := finVal.Int64
			r.FinishedAt = &v
		}
		if pidVal.Valid {
			v := int(pidVal.Int64)
			r.OwnerPID = &v
		}
		r.Spans = []TraceSpanRecord{}
		out = append(out, r)
	}
	_ = rows.Close()
	for i := range out {
		sRows, err := t.db.Query(`SELECT id,run_id,parent_id,label,kind,started_at,finished_at,state,metrics FROM premium_trace_spans WHERE run_id=? ORDER BY started_at,rowid`, out[i].ID)
		if err != nil {
			continue
		}
		for sRows.Next() {
			var sp TraceSpanRecord
			var parent sql.NullString
			var fin sql.NullInt64
			var metricsJSON string
			if err := sRows.Scan(&sp.ID, &sp.RunID, &parent, &sp.Label, &sp.Kind, &sp.StartedAt, &fin, &sp.State, &metricsJSON); err == nil {
				if parent.Valid {
					s := parent.String
					sp.ParentID = &s
				}
				if fin.Valid {
					v := fin.Int64
					sp.FinishedAt = &v
				}
				sp.Metrics = map[string]any{}
				_ = json.Unmarshal([]byte(metricsJSON), &sp.Metrics)
				out[i].Spans = append(out[i].Spans, sp)
			}
		}
		sRows.Close()
	}
	return out, nil
}

func (t *EngineTrace) Interrupt() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	ids := make([]string, 0, len(t.activeRuns))
	for id := range t.activeRuns {
		ids = append(ids, id)
	}
	t.mu.Unlock()

	now := time.Now().UnixMilli()
	for _, id := range ids {
		_, _ = t.db.Exec(`UPDATE premium_trace_spans SET state='interrupted',finished_at=? WHERE state='running' AND run_id=?`, now, id)
		_, _ = t.db.Exec(`UPDATE premium_trace_runs SET state='interrupted',finished_at=? WHERE id=? AND state='running'`, now, id)
	}
}

func (t *EngineTrace) Delete(mapID string) {
	rows, err := t.db.Query(`SELECT id FROM premium_trace_runs WHERE project=? AND map_id=?`, t.project, mapID)
	if err == nil {
		t.mu.Lock()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err == nil && t.activeRuns[id] {
				t.deletedRuns[id] = true
			}
		}
		t.mu.Unlock()
		rows.Close()
	}
	_, _ = t.db.Exec(`DELETE FROM premium_trace_spans WHERE run_id IN (SELECT id FROM premium_trace_runs WHERE project=? AND map_id=?)`, t.project, mapID)
	_, _ = t.db.Exec(`DELETE FROM premium_trace_runs WHERE project=? AND map_id=?`, t.project, mapID)
}

type Span struct {
	ID       string
	trace    *EngineTrace
	runID    string
	metrics  map[string]any
	finished bool
	mu       sync.Mutex
}

func (s *Span) Finish(state string, extra map[string]any) {
	if s == nil || s.trace == nil || s.ID == "" {
		return
	}
	s.mu.Lock()
	if s.finished {
		s.mu.Unlock()
		return
	}
	s.finished = true
	s.mu.Unlock()

	s.trace.mu.Lock()
	skip := s.trace.closed || s.trace.deletedRuns[s.runID]
	s.trace.mu.Unlock()
	if skip {
		return
	}
	if state == "" {
		state = "completed"
	}
	merged := map[string]any{}
	for k, v := range s.metrics {
		merged[k] = v
	}
	for k, v := range extra {
		merged[k] = v
	}
	b, _ := json.Marshal(merged)
	_, _ = s.trace.db.Exec(`UPDATE premium_trace_spans SET state=?,finished_at=?,metrics=? WHERE id=?`, state, time.Now().UnixMilli(), string(b), s.ID)
}

func StartEngineSpan(ctx context.Context, label, kind string, metrics map[string]any) *Span {
	if kind == "" {
		kind = "tool"
	}
	if metrics == nil {
		metrics = map[string]any{}
	}
	active, ok := ctx.Value(ctxKey{}).(*traceContext)
	if !ok || active == nil || active.trace == nil {
		return &Span{}
	}
	active.trace.mu.Lock()
	invalid := active.trace.closed || active.trace.deletedRuns[active.runID] || !active.trace.activeRuns[active.runID]
	active.trace.mu.Unlock()
	if invalid {
		return &Span{}
	}
	id := uuid.NewString()
	var parentArg any
	if active.parentID != "" {
		parentArg = active.parentID
	}
	b, _ := json.Marshal(metrics)
	_, _ = active.trace.db.Exec(`INSERT INTO premium_trace_spans VALUES(?,?,?,?,?,?,NULL,?,?)`,
		id, active.runID, parentArg, label, kind, time.Now().UnixMilli(), "running", string(b))
	return &Span{ID: id, trace: active.trace, runID: active.runID, metrics: metrics}
}

func EngineSpan[T any](ctx context.Context, label, kind string, metrics map[string]any, work func(context.Context, *Span) (T, error)) (T, error) {
	span := StartEngineSpan(ctx, label, kind, metrics)
	childCtx := ctx
	if active, ok := ctx.Value(ctxKey{}).(*traceContext); ok && active != nil && span.ID != "" {
		cp := *active
		cp.parentID = span.ID
		childCtx = context.WithValue(ctx, ctxKey{}, &cp)
	}
	res, err := work(childCtx, span)
	if err != nil {
		msg := err.Error()
		if len(msg) > 500 {
			msg = msg[:500]
		}
		span.Finish("failed", map[string]any{"error": msg})
		return res, err
	}
	span.Finish("completed", nil)
	return res, nil
}
