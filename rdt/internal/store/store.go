package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/infimium-ai/infimium-agent/rdt/internal/gitinfo"
	"github.com/infimium-ai/infimium-agent/rdt/internal/graph"
	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
	"github.com/infimium-ai/infimium-agent/rdt/internal/planning"
	_ "modernc.org/sqlite"
)

type ScheduleInput struct {
	Date        *string
	Timezone    string
	RequestKey  string
	RequestHash string
}

type UpdateOptions struct {
	Contract         *model.VerificationContract
	Guardrails       *model.Guardrails
	Title            string
	Clarification    string
	Graph            *model.Graph
	Category         string
	Snapshot         *model.PlanningSnapshotRef
	Model            string
	Pipeline         string
	PlanningRule     string
	QualityAssessment any
	SnapshotApproval *planning.ApprovalCertificate
	ContractBaseline *model.ContractBaseline
}

type MapStore struct {
	db *sql.DB
}

func NewMapStore(dbPath string) (*MapStore, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;
		CREATE TABLE IF NOT EXISTS maps(id TEXT PRIMARY KEY, project TEXT NOT NULL, revision INTEGER NOT NULL, body TEXT NOT NULL, updated_at INTEGER NOT NULL);
		CREATE TABLE IF NOT EXISTS map_events(id INTEGER PRIMARY KEY, map_id TEXT NOT NULL, revision INTEGER NOT NULL, action TEXT NOT NULL, created_at INTEGER NOT NULL);
		CREATE INDEX IF NOT EXISTS maps_project ON maps(project, updated_at);`); err != nil {
		db.Close()
		return nil, err
	}
	if err := MigrateCalendar(db); err != nil {
		db.Close()
		return nil, err
	}
	return &MapStore{db: db}, nil
}

func (s *MapStore) DB() *sql.DB  { return s.db }
func (s *MapStore) Close() error { return s.db.Close() }

func (s *MapStore) List(project string) ([]*model.Map, error) {
	rows, err := s.db.Query(`SELECT body FROM maps WHERE project=? ORDER BY updated_at DESC LIMIT 30`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*model.Map{}
	for rows.Next() {
		var body string
		if rows.Scan(&body) == nil {
			var m model.Map
			if json.Unmarshal([]byte(body), &m) == nil {
				out = append(out, &m)
			}
		}
	}
	return out, nil
}

func (s *MapStore) Get(id, project string) (*model.Map, error) {
	var body string
	err := s.db.QueryRow(`SELECT body FROM maps WHERE id=? AND project=?`, id, project).Scan(&body)
	if err != nil {
		return nil, errors.New("Roadmap not found in this project.")
	}
	var m model.Map
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		return nil, err
	}
	return &m, nil
}

func (s *MapStore) Delete(id, project string, revision int) (map[string]any, error) {
	if _, err := s.db.Exec(`BEGIN IMMEDIATE`); err != nil {
		return nil, err
	}
	rollback := func(err error) (map[string]any, error) {
		_, _ = s.db.Exec(`ROLLBACK`)
		return nil, err
	}
	m, err := s.Get(id, project)
	if err != nil {
		return rollback(err)
	}
	if m.Revision != revision {
		return rollback(errors.New("Roadmap changed in another session. Refresh before deleting."))
	}
	var hasRuns int
	if s.db.QueryRow(`SELECT 1 FROM sqlite_master WHERE name='premium_runs'`).Scan(&hasRuns) == nil {
		var expires int64
		var runBody string
		if s.db.QueryRow(`SELECT expires,body FROM premium_runs WHERE project=? AND map_id=?`, project, id).Scan(&expires, &runBody) == nil {
			var r struct {
				State string `json:"state"`
			}
			_ = json.Unmarshal([]byte(runBody), &r)
			if expires > time.Now().UnixMilli() && r.State == "running" {
				return rollback(errors.New("Stop the active execution before deleting this roadmap."))
			}
		}
		_, _ = s.db.Exec(`DELETE FROM premium_runs WHERE project=? AND map_id=?`, project, id)
	}
	_, _ = s.db.Exec(`DELETE FROM map_events WHERE map_id=?`, id)
	_, _ = s.db.Exec(`DELETE FROM maps WHERE id=? AND project=?`, id, project)
	if _, err := s.db.Exec(`COMMIT`); err != nil {
		return rollback(err)
	}
	return map[string]any{"id": id, "project": project, "deleted": true}, nil
}

func (s *MapStore) Create(g model.Graph, sched *ScheduleInput) (*model.Map, error) {
	prompt, err := planning.RefinePrompt(g.Task)
	if err != nil {
		return nil, err
	}
	bp := planning.BuildBlueprint(g)
	m := &model.Map{
		ID:            uuid.NewString(),
		Project:       g.Project,
		Title:         g.Task,
		Prompt:        prompt,
		SchemaVersion: 2,
		ReviewEpoch:   1,
		Revision:      1,
		Approved:      false,
		CreatedAt:     time.Now().UnixMilli(),
		Graph:         g,
		Requirements:  bp.Requirements,
		Design:        bp.Design,
		Tasks:         bp.Tasks,
		Generation:    planning.BlueprintGeneration(g),
	}
	ApplyDefaultChecks(m)

	if _, err := s.db.Exec(`BEGIN IMMEDIATE`); err != nil {
		return nil, err
	}
	rollback := func(err error) (*model.Map, error) {
		_, _ = s.db.Exec(`ROLLBACK`)
		return nil, err
	}
	if sched != nil && sched.RequestKey != "" {
		var existingID, existingHash string
		if err := s.db.QueryRow(`SELECT map_id,request_hash FROM premium_schedule WHERE project=? AND request_key=?`, g.Project, sched.RequestKey).Scan(&existingID, &existingHash); err == nil {
			if existingHash != sched.RequestHash {
				return rollback(errors.New("Request key already used for a different prompt or schedule."))
			}
			saved, err := s.Get(existingID, g.Project)
			if err != nil {
				return rollback(err)
			}
			_, _ = s.db.Exec(`COMMIT`)
			return saved, nil
		}
	}
	body, _ := json.Marshal(m)
	now := time.Now().UnixMilli()
	if _, err := s.db.Exec(`INSERT INTO maps VALUES(?,?,?,?,?)`, m.ID, m.Project, m.Revision, string(body), now); err != nil {
		return rollback(err)
	}
	if sched != nil {
		var dateArg any
		if sched.Date != nil {
			dateArg = *sched.Date
		}
		if _, err := s.db.Exec(`UPDATE premium_schedule SET scheduled_date=?,timezone=?,request_key=?,request_hash=? WHERE map_id=?`, dateArg, sched.Timezone, sched.RequestKey, sched.RequestHash, m.ID); err != nil {
			return rollback(err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO map_events(map_id,revision,action,created_at) VALUES(?,?,?,?)`, m.ID, 1, "created", now); err != nil {
		return rollback(err)
	}
	if _, err := s.db.Exec(`COMMIT`); err != nil {
		return rollback(err)
	}
	return m, nil
}

func (s *MapStore) Update(id, project string, revision int, action, taskID, evidence string, plan *model.Plan, opts UpdateOptions) (*model.Map, error) {
	switch action {
	case "review_check", "verify", "run", "cancel_run", "prepare_review", "submit_review":
		return nil, errors.New("Unavailable in this edition. Contact team@infimium.com for the full software change layer orchestrator.")
	}
	if _, err := s.db.Exec(`BEGIN IMMEDIATE`); err != nil {
		return nil, err
	}
	rollback := func(err error) (*model.Map, error) {
		_, _ = s.db.Exec(`ROLLBACK`)
		return nil, err
	}
	m, err := s.Get(id, project)
	if err != nil {
		return rollback(err)
	}
	if m.Revision != revision {
		return rollback(errors.New("Roadmap changed in another session. Refresh before updating."))
	}
	if m.ReviewEpoch == 0 {
		m.ReviewEpoch = 1
	}

	anyNonPending := func() bool {
		for _, t := range m.Tasks {
			if t.State != "pending" {
				return true
			}
		}
		return false
	}

	switch action {
	case "configure_verification":
		if m.Approved {
			return rollback(errors.New("Configure claims and budgets before approval."))
		}
		m.VerificationContract = opts.Contract
		m.Guardrails = opts.Guardrails
	case "update_request":
		if m.Approved || anyNonPending() {
			return rollback(errors.New("Only unapproved, unstarted drafts can be edited. Create a new roadmap for scope changes after approval."))
		}
		hist := append(m.RequestHistory, model.RequestHistoryEntry{
			Title: m.Title, Clarification: m.Clarification, Revision: m.Revision, SavedAt: time.Now().UnixMilli(),
		})
		if len(hist) > 10 {
			hist = hist[len(hist)-10:]
		}
		m.RequestHistory = hist
		m.Title = opts.Title
		m.Clarification = opts.Clarification
		if opts.Graph != nil {
			m.Graph = *opts.Graph
		}
		prompt, err := planning.RefinePrompt(m.Graph.Task)
		if err != nil {
			return rollback(err)
		}
		m.Prompt = prompt
		m.PlanningSnapshot = nil
		m.RequestIntent = nil
		m.GenerationAttempt = nil
		bp := planning.BuildBlueprint(m.Graph)
		m.Requirements = bp.Requirements
		m.Design = bp.Design
		m.Tasks = bp.Tasks
		ApplyDefaultChecks(m)
		m.Refined = false
		m.Approved = false
		m.ReviewEpoch++
		m.VerificationContract = nil
		m.Generation = planning.BlueprintGeneration(m.Graph)
	case "upgrade":
		m.SchemaVersion = 2
		if opts.Graph != nil {
			m.Graph = *opts.Graph
		}
		m.Approved = false
		if !m.Refined && !anyNonPending() {
			bp := planning.BuildBlueprint(m.Graph)
			m.Requirements = bp.Requirements
			m.Design = bp.Design
			m.Tasks = bp.Tasks
		}
		if m.Design == nil {
			bp := planning.BuildBlueprint(m.Graph)
			m.Design = bp.Design
		}
		ApplyDefaultChecks(m)
		m.ReviewEpoch++
		m.Generation = &model.GenerationInfo{Mode: "migrated", State: "needs-review"}
	case "generation-error":
		cat := opts.Category
		if cat == "" {
			cat = "generation-failed"
		}
		m.Generation = &model.GenerationInfo{Mode: "indexed-blueprint", State: "needs-refinement", Error: evidence, Category: cat}
		reqStr := m.Graph.Task
		var snapRef *model.PlanningSnapshotRef
		var reqInt *model.RequestIntent
		if opts.Graph != nil {
			reqStr = opts.Graph.Task
			snapRef = opts.Graph.PlanningSnapshot
			reqInt = opts.Graph.RequestIntent
		}
		if opts.Snapshot != nil {
			snapRef = opts.Snapshot
		}
		m.GenerationAttempt = &model.GenerationAttempt{
			State: "failed", BaseRevision: revision, RecordedAt: time.Now().UnixMilli(),
			Request: reqStr, PlanningSnapshot: snapRef, RequestIntent: reqInt,
		}
		if !m.Refined && opts.Graph != nil {
			m.Graph = *opts.Graph
			if m.GenerationAttempt.PlanningSnapshot != nil {
				m.PlanningSnapshot = m.GenerationAttempt.PlanningSnapshot
			}
			if m.GenerationAttempt.RequestIntent != nil {
				m.RequestIntent = m.GenerationAttempt.RequestIntent
			}
		}
	case "refine", "regenerate":
		if anyNonPending() {
			return rollback(errors.New("Cannot replace a roadmap after execution has started."))
		}
		if action == "regenerate" {
			if m.Approved {
				return rollback(errors.New("Cannot regenerate an approved roadmap."))
			}
			if opts.Graph != nil {
				m.Graph = *opts.Graph
			}
			ApplyDefaultChecks(m)
		}
		if plan == nil {
			return rollback(errors.New("A refined plan is required."))
		}
		validated, err := planning.ValidatePlan(plan, m.Graph)
		if err != nil {
			return rollback(err)
		}
		m.Requirements = validated.Requirements
		tasks := make([]model.Task, len(validated.Tasks))
		for i, t := range validated.Tasks {
			t.State = "pending"
			tasks[i] = t
		}
		m.Tasks = tasks
		if validated.Design != nil {
			m.Design = validated.Design
		}
		if opts.Graph != nil {
			if opts.Graph.PlanningSnapshot != nil {
				m.PlanningSnapshot = opts.Graph.PlanningSnapshot
			}
			if opts.Graph.RequestIntent != nil {
				m.RequestIntent = opts.Graph.RequestIntent
			}
		}
		mode := "host-refined"
		if opts.Model != "" {
			mode = "local-model"
		}
		m.Generation = &model.GenerationInfo{
			Mode:              mode,
			State:             "review-required",
			Model:             opts.Model,
			Pipeline:          opts.Pipeline,
			PlanningRule:      opts.PlanningRule,
			QualityAssessment: opts.QualityAssessment,
		}
		m.ReviewEpoch++
		m.Refined = true
		m.Approved = false
		m.GenerationAttempt = nil
	case "approve":
		if m.PlanningSnapshot != nil && !planning.ConsumeSnapshotApproval(opts.SnapshotApproval, m) {
			return rollback(errors.New("Fresh snapshot approval verification is required. Use asynchronous service approval; stale or forged proof is rejected."))
		}
		if m.GenerationAttempt != nil && m.GenerationAttempt.State == "failed" {
			return rollback(errors.New("Latest generation failed. Regenerate or explicitly refine the saved draft before approval."))
		}
		planView := &model.Plan{Requirements: m.Requirements, Design: m.Design, Tasks: m.Tasks}
		if err := planning.ValidatePlanContent(planView); err != nil {
			return rollback(err)
		}
		if m.Approved {
			return rollback(errors.New("Roadmap is already approved; baseline cannot be reset."))
		}
		if !m.Refined {
			return rollback(errors.New("Refine the draft through infimium_map before approval."))
		}
		if err := planning.ValidateArchitecture(planView, m.Graph); err != nil {
			return rollback(err)
		}
		if err := planning.ValidateScope(planView, m.Graph.Task, m.Graph.RequestIntent); err != nil {
			return rollback(err)
		}
		for _, ref := range m.Graph.ReferenceEvidence {
			if !graph.FeedbackReferenceFresh(ref) {
				return rollback(errors.New("Reference source changed; refresh the draft before approval."))
			}
		}
		if m.Graph.Relevance != "supported" {
			return rollback(errors.New("Resolve task ambiguity before approval."))
		}
		if len(m.Graph.Nodes) == 0 {
			return rollback(errors.New("Grounded, existing files are required before approval."))
		}
		for _, n := range m.Graph.Nodes {
			if !n.Exists {
				return rollback(errors.New("Grounded, existing files are required before approval."))
			}
		}
		if Fingerprint(m) == nil {
			return rollback(errors.New("Current map files are unavailable or outside the project. Refresh the index before approval."))
		}
		m.Approved = true
		m.ApprovalBase = gitinfo.GitHead(project)
		m.ContractBaseline = opts.ContractBaseline
	default:
		if !m.Approved {
			return rollback(errors.New("Approve the roadmap before handing off tasks."))
		}
		taskIdx := -1
		for i := range m.Tasks {
			if m.Tasks[i].ID == taskID {
				taskIdx = i
				break
			}
		}
		if taskIdx < 0 {
			return rollback(errors.New("Unknown task."))
		}
		task := &m.Tasks[taskIdx]
		for _, dep := range task.DependsOn {
			depComplete := false
			for _, candidate := range m.Tasks {
				if candidate.ID == dep && candidate.State == "reported-complete" {
					depComplete = true
					break
				}
			}
			if !depComplete {
				return rollback(errors.New("Complete prerequisites first."))
			}
		}
		if action == "handoff" && task.State == "pending" {
			task.State = "in-progress"
		} else if action == "complete" && task.State == "in-progress" && len(strings.TrimSpace(evidence)) >= 10 && len(evidence) <= 8000 {
			task.State = "reported-complete"
			task.Evidence = strings.TrimSpace(evidence)
			task.Verification = "agent-reported; not independently verified"
			m.ReviewEpoch++
		} else {
			return rollback(errors.New("Invalid transition or missing completion evidence."))
		}
	}

	m.Revision++
	now := time.Now().UnixMilli()
	body, _ := json.Marshal(m)
	if _, err := s.db.Exec(`UPDATE maps SET revision=?,body=?,updated_at=? WHERE id=? AND project=?`, m.Revision, string(body), now, id, project); err != nil {
		return rollback(err)
	}
	if _, err := s.db.Exec(`INSERT INTO map_events(map_id,revision,action,created_at) VALUES(?,?,?,?)`, id, m.Revision, action, now); err != nil {
		return rollback(err)
	}
	if _, err := s.db.Exec(`COMMIT`); err != nil {
		return rollback(err)
	}
	return m, nil
}
