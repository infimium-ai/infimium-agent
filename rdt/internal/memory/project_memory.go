package memory

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

const currentMemorySchemaVersion = 2

var ledgerTokenRe = regexp.MustCompile(`[a-z0-9_./-]{3,}`)

type MemoryStoreOptions struct {
	ReadOnly      bool
	BusyTimeoutMs int
}

type ProjectMemoryStore struct {
	db       *sql.DB
	readOnly bool
}

type ProjectState struct {
	ProjectPath     string  `json:"projectPath"`
	CurrentTask     *string `json:"currentTask"`
	LastPlanPath    *string `json:"lastPlanPath"`
	LastNote        *string `json:"lastNote"`
	ActiveSessionID *string `json:"activeSessionId"`
	UpdatedAt       *int64  `json:"updatedAt"`
}

type MemorySession struct {
	ID          string  `json:"id"`
	ProjectPath string  `json:"projectPath"`
	Task        *string `json:"task"`
	Status      string  `json:"status"`
	StartedAt   int64   `json:"startedAt"`
	CompletedAt *int64  `json:"completedAt"`
	CompactedAt *int64  `json:"compactedAt"`
}

type ScratchpadEvent struct {
	ID          int64   `json:"id"`
	SessionID   string  `json:"sessionId"`
	ProjectPath string  `json:"projectPath"`
	EventType   string  `json:"eventType"`
	Summary     string  `json:"summary"`
	Details     *string `json:"details"`
	CreatedAt   int64   `json:"createdAt"`
	CompactedAt *int64  `json:"compactedAt"`
}

type ArchiveEntry struct {
	ID                 int64    `json:"id"`
	SessionID          string   `json:"sessionId"`
	ProjectPath        string   `json:"projectPath"`
	Milestone          string   `json:"milestone"`
	Summary            string   `json:"summary"`
	RelevantFiles      []string `json:"relevantFiles"`
	UnresolvedBlockers []string `json:"unresolvedBlockers"`
	CompletedAt        int64    `json:"completedAt"`
}

type LedgerEntry struct {
	ID              int64    `json:"id"`
	ProjectPath     string   `json:"projectPath"`
	Category        string   `json:"category"`
	Key             string   `json:"key"`
	Value           string   `json:"value"`
	Status          string   `json:"status"`
	SourceSessionID *string  `json:"sourceSessionId"`
	Confidence      *float64 `json:"confidence"`
	CreatedAt       int64    `json:"createdAt"`
	UpdatedAt       int64    `json:"updatedAt"`
	SupersededBy    *int64   `json:"supersededBy"`
}

type MemoryEvent struct {
	ProjectPath string  `json:"projectPath"`
	EventType   string  `json:"eventType"`
	Summary     string  `json:"summary"`
	Details     *string `json:"details"`
	CreatedAt   int64   `json:"createdAt"`
}

type ResumeContext struct {
	ProjectPath      string            `json:"projectPath"`
	State            ProjectState      `json:"state"`
	ActiveSession    *MemorySession    `json:"activeSession"`
	ActiveScratchpad []ScratchpadEvent `json:"activeScratchpad"`
	RecentArchives   []ArchiveEntry    `json:"recentArchives"`
	SemanticLedger   []LedgerEntry     `json:"semanticLedger"`
	RecentEvents     []MemoryEvent     `json:"recentEvents"`
}

type StoredProjectOverview struct {
	ProjectID    string `json:"projectId"`
	ProjectPath  string `json:"projectPath"`
	OverviewJSON string `json:"overviewJson"`
	UpdatedAt    int64  `json:"updatedAt"`
}

type RememberInput struct {
	ProjectPath     string
	Summary         string
	EventType       string
	CreatedAt       int64
	Details         string
	CurrentTask     string
	LastPlanPath    string
	ActivateProject *bool
}

func OpenProjectMemoryStore(dbPath string, opts ...MemoryStoreOptions) (*ProjectMemoryStore, error) {
	readOnly := false
	busyTimeout := 30000
	if len(opts) > 0 {
		readOnly = opts[0].ReadOnly
		if opts[0].BusyTimeoutMs != 0 {
			busyTimeout = opts[0].BusyTimeoutMs
		}
	}
	if busyTimeout < 0 || busyTimeout > 30000 {
		return nil, errors.New("Memory busy timeout must be an integer between 0 and 30000ms")
	}
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		absPath = dbPath
	}
	if !readOnly {
		if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
			return nil, err
		}
	}
	dsn := absPath
	if readOnly {
		if _, err := os.Stat(absPath); err != nil {
			return nil, err
		}
		dsn = "file:" + absPath + "?mode=ro"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)

	if _, err := db.Exec(fmt.Sprintf("PRAGMA busy_timeout = %d;", busyTimeout)); err != nil {
		db.Close()
		return nil, err
	}
	store := &ProjectMemoryStore{db: db, readOnly: readOnly}
	if !readOnly {
		if _, err := db.Exec("PRAGMA journal_mode = WAL;"); err != nil {
			db.Close()
			return nil, err
		}
		if err := store.ensureSchema(); err != nil {
			db.Close()
			return nil, err
		}
	}
	return store, nil
}

func (s *ProjectMemoryStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *ProjectMemoryStore) ensureColumn(table, column, def string) {
	rows, err := s.db.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return
	}
	found := false
	for rows.Next() {
		var cid int
		var name, colType string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notnull, &dflt, &pk); err == nil && name == column {
			found = true
		}
	}
	rows.Close()
	if !found {
		_, _ = s.db.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, def))
	}
}

func (s *ProjectMemoryStore) ensureSchema() error {
	ddl := `
		CREATE TABLE IF NOT EXISTS agent_handoff_references(
			project_path TEXT NOT NULL, id TEXT NOT NULL, revision INTEGER NOT NULL,
			payload TEXT NOT NULL, updated_at INTEGER NOT NULL,
			PRIMARY KEY(project_path, id)
		);
		CREATE TABLE IF NOT EXISTS memory_checkpoints(
			id TEXT PRIMARY KEY, project_path TEXT NOT NULL, payload TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_memory_checkpoints_project ON memory_checkpoints(project_path);
		CREATE TABLE IF NOT EXISTS memory_update_settings(
			project_path TEXT PRIMARY KEY, enabled INTEGER NOT NULL, interval_ms INTEGER NOT NULL,
			next_run_at INTEGER NOT NULL, last_error TEXT
		);
		CREATE TABLE IF NOT EXISTS schema_migrations(
			name TEXT PRIMARY KEY, version INTEGER NOT NULL, applied_at INTEGER NOT NULL
		);
		CREATE TABLE IF NOT EXISTS project_changes(
			project_path TEXT NOT NULL, event_type TEXT, summary TEXT, details TEXT, created_at INTEGER
		);
		CREATE INDEX IF NOT EXISTS idx_project_changes_project_time ON project_changes(project_path, created_at);
		CREATE TABLE IF NOT EXISTS project_state(
			project_path TEXT PRIMARY KEY, current_task TEXT, last_plan_path TEXT, last_note TEXT,
			active_session_id TEXT, updated_at INTEGER
		);
		CREATE TABLE IF NOT EXISTS context_snapshots(
			project_path TEXT PRIMARY KEY, file_path TEXT NOT NULL, snapshot_json TEXT NOT NULL,
			snapshot_format TEXT NOT NULL DEFAULT 'json', updated_at INTEGER NOT NULL
		);
		CREATE TABLE IF NOT EXISTS context_snapshot_history(
			project_path TEXT NOT NULL, file_path TEXT NOT NULL, snapshot_json TEXT NOT NULL,
			snapshot_format TEXT NOT NULL DEFAULT 'json', updated_at INTEGER NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_context_snapshot_history_project_time ON context_snapshot_history(project_path, updated_at);
		CREATE TABLE IF NOT EXISTS active_project(
			id INTEGER PRIMARY KEY CHECK (id = 1), project_path TEXT NOT NULL, updated_at INTEGER NOT NULL
		);
		CREATE TABLE IF NOT EXISTS project_overviews(
			project_id TEXT PRIMARY KEY, project_path TEXT NOT NULL UNIQUE, overview_json TEXT NOT NULL, updated_at INTEGER NOT NULL
		);
		CREATE TABLE IF NOT EXISTS memory_sessions(
			id TEXT PRIMARY KEY, project_path TEXT NOT NULL, task TEXT,
			status TEXT NOT NULL CHECK(status IN ('active', 'completed', 'abandoned')),
			started_at INTEGER NOT NULL, completed_at INTEGER, compacted_at INTEGER
		);
		CREATE INDEX IF NOT EXISTS idx_memory_sessions_project_status ON memory_sessions(project_path, status, started_at DESC);
		CREATE TABLE IF NOT EXISTS memory_scratchpad(
			id INTEGER PRIMARY KEY AUTOINCREMENT, session_id TEXT NOT NULL, project_path TEXT NOT NULL,
			event_type TEXT NOT NULL, summary TEXT NOT NULL, details TEXT, created_at INTEGER NOT NULL,
			compacted_at INTEGER, FOREIGN KEY(session_id) REFERENCES memory_sessions(id)
		);
		CREATE INDEX IF NOT EXISTS idx_memory_scratchpad_session_time ON memory_scratchpad(session_id, created_at);
		CREATE TABLE IF NOT EXISTS memory_archive(
			id INTEGER PRIMARY KEY AUTOINCREMENT, session_id TEXT NOT NULL UNIQUE, project_path TEXT NOT NULL,
			milestone TEXT NOT NULL, summary TEXT NOT NULL, files_json TEXT, blockers_json TEXT, completed_at INTEGER NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_memory_archive_project_time ON memory_archive(project_path, completed_at DESC);
		CREATE TABLE IF NOT EXISTS memory_ledger(
			id INTEGER PRIMARY KEY AUTOINCREMENT, project_path TEXT NOT NULL, category TEXT NOT NULL,
			memory_key TEXT NOT NULL, value TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'active',
			source_session_id TEXT, confidence REAL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL,
			superseded_by INTEGER
		);
		CREATE INDEX IF NOT EXISTS idx_memory_ledger_project_status ON memory_ledger(project_path, status, updated_at DESC);
	`
	if _, err := s.db.Exec(ddl); err != nil {
		return err
	}
	s.ensureColumn("project_changes", "event_type", "TEXT")
	s.ensureColumn("project_changes", "summary", "TEXT")
	s.ensureColumn("project_changes", "details", "TEXT")
	s.ensureColumn("project_changes", "created_at", "INTEGER")
	s.ensureColumn("project_state", "active_session_id", "TEXT")
	s.ensureColumn("context_snapshots", "snapshot_format", "TEXT NOT NULL DEFAULT 'json'")
	s.ensureColumn("context_snapshot_history", "snapshot_format", "TEXT NOT NULL DEFAULT 'json'")

	_, _ = s.db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_memory_sessions_one_active ON memory_sessions(project_path) WHERE status = 'active'`)
	_, _ = s.db.Exec(`INSERT INTO schema_migrations(name,version,applied_at) VALUES('project_memory',?,?) ON CONFLICT(name) DO UPDATE SET version=excluded.version,applied_at=excluded.applied_at`, currentMemorySchemaVersion, time.Now().UnixMilli())
	return nil
}

func (s *ProjectMemoryStore) hasTable(name string) bool {
	var n string
	err := s.db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n)
	return err == nil && n == name
}

func normalizeEventType(ev string) string {
	switch ev {
	case "progress", "decision", "blocker", "index", "plan", "note":
		return ev
	default:
		return "note"
	}
}

func resolvePath(p string) string {
	if p == "" {
		p, _ = os.Getwd()
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return abs
}

func (s *ProjectMemoryStore) GetProjectOverview(projectPath string) *StoredProjectOverview {
	if !s.hasTable("project_overviews") {
		return nil
	}
	resolved := resolvePath(projectPath)
	var id, path, overviewJSON sql.NullString
	var updatedAt sql.NullInt64
	err := s.db.QueryRow(`SELECT project_id, project_path, overview_json, updated_at FROM project_overviews WHERE project_path = ?`, resolved).Scan(&id, &path, &overviewJSON, &updatedAt)
	if err != nil || !id.Valid || id.String == "" || !path.Valid || path.String == "" || !overviewJSON.Valid || overviewJSON.String == "" || !updatedAt.Valid {
		return nil
	}
	return &StoredProjectOverview{
		ProjectID:    id.String,
		ProjectPath:  path.String,
		OverviewJSON: overviewJSON.String,
		UpdatedAt:    updatedAt.Int64,
	}
}

func (s *ProjectMemoryStore) SaveProjectOverview(in StoredProjectOverview) error {
	resolved := resolvePath(in.ProjectPath)
	_, err := s.db.Exec(`INSERT INTO project_overviews(project_id, project_path, overview_json, updated_at) VALUES(?,?,?,?)
		ON CONFLICT(project_id) DO UPDATE SET project_path=excluded.project_path, overview_json=excluded.overview_json, updated_at=excluded.updated_at`,
		in.ProjectID, resolved, in.OverviewJSON, in.UpdatedAt)
	return err
}

func (s *ProjectMemoryStore) SaveAgentHandoff(projectPath string, reference map[string]any) error {
	payloadBytes, err := json.Marshal(reference)
	if err != nil {
		return err
	}
	idStr, _ := reference["id"].(string)
	rev := 0
	switch v := reference["revision"].(type) {
	case int:
		rev = v
	case int64:
		rev = int(v)
	case float64:
		rev = int(v)
	}
	if idStr == "" || len(idStr) > 100 || rev < 1 || len(payloadBytes) > 4000 {
		return errors.New("Invalid or oversized handoff reference.")
	}
	resolved := resolvePath(projectPath)
	_, err = s.db.Exec(`INSERT INTO agent_handoff_references(project_path, id, revision, payload, updated_at) VALUES(?,?,?,?,?)
		ON CONFLICT(project_path, id) DO UPDATE SET revision=excluded.revision, payload=excluded.payload, updated_at=excluded.updated_at
		WHERE excluded.revision > agent_handoff_references.revision`,
		resolved, idStr, rev, string(payloadBytes), time.Now().UnixMilli())
	return err
}

func (s *ProjectMemoryStore) RemoveAgentHandoff(projectPath, id string) error {
	resolved := resolvePath(projectPath)
	_, err := s.db.Exec(`DELETE FROM agent_handoff_references WHERE project_path = ? AND id = ?`, resolved, id)
	return err
}

func (s *ProjectMemoryStore) GetRelevantLedger(projectPath, query string, limit int) []LedgerEntry {
	if !s.hasTable("memory_ledger") {
		return []LedgerEntry{}
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 50 {
		limit = 50
	}
	resolved := resolvePath(projectPath)
	rows, err := s.db.Query(`SELECT id, project_path, category, memory_key, value, status, source_session_id, confidence, created_at, updated_at, superseded_by FROM memory_ledger WHERE project_path = ? AND status = 'active' ORDER BY updated_at DESC, id DESC`, resolved)
	if err != nil {
		return []LedgerEntry{}
	}
	defer rows.Close()
	all := []LedgerEntry{}
	for rows.Next() {
		var e LedgerEntry
		var srcSess sql.NullString
		var conf sql.NullFloat64
		var sup sql.NullInt64
		if err := rows.Scan(&e.ID, &e.ProjectPath, &e.Category, &e.Key, &e.Value, &e.Status, &srcSess, &conf, &e.CreatedAt, &e.UpdatedAt, &sup); err == nil {
			if srcSess.Valid {
				v := srcSess.String
				e.SourceSessionID = &v
			}
			if conf.Valid {
				v := conf.Float64
				e.Confidence = &v
			}
			if sup.Valid {
				v := sup.Int64
				e.SupersededBy = &v
			}
			all = append(all, e)
		}
	}
	rawTerms := ledgerTokenRe.FindAllString(strings.ToLower(query), -1)
	seenTerm := map[string]bool{}
	var terms []string
	for _, t := range rawTerms {
		if !seenTerm[t] {
			seenTerm[t] = true
			terms = append(terms, t)
			if len(terms) >= 20 {
				break
			}
		}
	}
	if len(terms) == 0 {
		if len(all) > limit {
			return all[:limit]
		}
		return all
	}
	type scored struct {
		entry LedgerEntry
		score int
	}
	var filtered []scored
	for _, e := range all {
		hay := strings.ToLower(e.Category + " " + e.Key + " " + e.Value)
		sc := 0
		for _, t := range terms {
			if strings.Contains(hay, t) {
				sc++
			}
		}
		if sc > 0 {
			filtered = append(filtered, scored{entry: e, score: sc})
		}
	}
	sort.Slice(filtered, func(i, j int) bool {
		if filtered[i].score != filtered[j].score {
			return filtered[i].score > filtered[j].score
		}
		return filtered[i].entry.UpdatedAt > filtered[j].entry.UpdatedAt
	})
	if len(filtered) > limit {
		filtered = filtered[:limit]
	}
	out := make([]LedgerEntry, len(filtered))
	for i, f := range filtered {
		out[i] = f.entry
	}
	return out
}

func (s *ProjectMemoryStore) GetResumeContext(projectPath string, limit int) ResumeContext {
	if limit <= 0 {
		limit = 8
	}
	if limit > 50 {
		limit = 50
	}
	resolved := resolvePath(projectPath)
	state := ProjectState{ProjectPath: resolved}
	if s.hasTable("project_state") {
		var curTask, lastPlan, lastNote, activeSess sql.NullString
		var upd sql.NullInt64
		if err := s.db.QueryRow(`SELECT current_task, last_plan_path, last_note, active_session_id, updated_at FROM project_state WHERE project_path = ?`, resolved).Scan(&curTask, &lastPlan, &lastNote, &activeSess, &upd); err == nil {
			if curTask.Valid {
				v := curTask.String
				state.CurrentTask = &v
			}
			if lastPlan.Valid {
				v := lastPlan.String
				state.LastPlanPath = &v
			}
			if lastNote.Valid {
				v := lastNote.String
				state.LastNote = &v
			}
			if activeSess.Valid {
				v := activeSess.String
				state.ActiveSessionID = &v
			}
			if upd.Valid {
				v := upd.Int64
				state.UpdatedAt = &v
			}
		}
	}

	var activeSession *MemorySession
	if s.hasTable("memory_sessions") {
		var ms MemorySession
		var task sql.NullString
		var comp, cpt sql.NullInt64
		if err := s.db.QueryRow(`SELECT id, project_path, task, status, started_at, completed_at, compacted_at FROM memory_sessions WHERE project_path = ? AND status = 'active' ORDER BY started_at DESC LIMIT 1`, resolved).Scan(&ms.ID, &ms.ProjectPath, &task, &ms.Status, &ms.StartedAt, &comp, &cpt); err == nil {
			if task.Valid {
				v := task.String
				ms.Task = &v
			}
			if comp.Valid {
				v := comp.Int64
				ms.CompletedAt = &v
			}
			if cpt.Valid {
				v := cpt.Int64
				ms.CompactedAt = &v
			}
			activeSession = &ms
		}
	}

	scratchpad := []ScratchpadEvent{}
	if activeSession != nil && s.hasTable("memory_scratchpad") {
		spLimit := min(limit, 5)
		rows, err := s.db.Query(`SELECT id, session_id, project_path, event_type, summary, details, created_at, compacted_at FROM memory_scratchpad WHERE session_id = ? AND compacted_at IS NULL ORDER BY created_at DESC, id DESC LIMIT ?`, activeSession.ID, spLimit)
		if err == nil {
			for rows.Next() {
				var ev ScratchpadEvent
				var det sql.NullString
				var cpt sql.NullInt64
				if err := rows.Scan(&ev.ID, &ev.SessionID, &ev.ProjectPath, &ev.EventType, &ev.Summary, &det, &ev.CreatedAt, &cpt); err == nil {
					ev.EventType = normalizeEventType(ev.EventType)
					if det.Valid {
						v := det.String
						ev.Details = &v
					}
					if cpt.Valid {
						v := cpt.Int64
						ev.CompactedAt = &v
					}
					scratchpad = append(scratchpad, ev)
				}
			}
			rows.Close()
			// Reverse to ASC order
			for i, j := 0, len(scratchpad)-1; i < j; i, j = i+1, j-1 {
				scratchpad[i], scratchpad[j] = scratchpad[j], scratchpad[i]
			}
		}
	}

	archives := []ArchiveEntry{}
	if s.hasTable("memory_archive") {
		rows, err := s.db.Query(`SELECT id, session_id, project_path, milestone, summary, files_json, blockers_json, completed_at FROM memory_archive WHERE project_path = ? ORDER BY completed_at DESC, id DESC LIMIT 3`, resolved)
		if err == nil {
			for rows.Next() {
				var ar ArchiveEntry
				var filesJSON, blockersJSON sql.NullString
				if err := rows.Scan(&ar.ID, &ar.SessionID, &ar.ProjectPath, &ar.Milestone, &ar.Summary, &filesJSON, &blockersJSON, &ar.CompletedAt); err == nil {
					ar.RelevantFiles = []string{}
					ar.UnresolvedBlockers = []string{}
					if filesJSON.Valid {
						_ = json.Unmarshal([]byte(filesJSON.String), &ar.RelevantFiles)
					}
					if blockersJSON.Valid {
						_ = json.Unmarshal([]byte(blockersJSON.String), &ar.UnresolvedBlockers)
					}
					archives = append(archives, ar)
				}
			}
			rows.Close()
		}
	}

	query := ""
	if activeSession != nil && activeSession.Task != nil {
		query = *activeSession.Task
	} else if state.CurrentTask != nil {
		query = *state.CurrentTask
	}
	ledger := s.GetRelevantLedger(resolved, query, 5)

	recentEvents := []MemoryEvent{}
	if s.hasTable("project_changes") {
		rows, err := s.db.Query(`SELECT project_path, event_type, summary, details, created_at FROM project_changes WHERE project_path = ? ORDER BY created_at DESC, rowid DESC LIMIT ?`, resolved, limit)
		if err == nil {
			for rows.Next() {
				var ev MemoryEvent
				var et, sum, det sql.NullString
				var ca sql.NullInt64
				if err := rows.Scan(&ev.ProjectPath, &et, &sum, &det, &ca); err == nil {
					ev.EventType = normalizeEventType(et.String)
					ev.Summary = sum.String
					if det.Valid {
						v := det.String
						ev.Details = &v
					}
					ev.CreatedAt = ca.Int64
					recentEvents = append(recentEvents, ev)
				}
			}
			rows.Close()
		}
	}

	return ResumeContext{
		ProjectPath:      resolved,
		State:            state,
		ActiveSession:    activeSession,
		ActiveScratchpad: scratchpad,
		RecentArchives:   archives,
		SemanticLedger:   ledger,
		RecentEvents:     recentEvents,
	}
}

func (s *ProjectMemoryStore) Remember(in RememberInput) (MemoryEvent, error) {
	resolved := resolvePath(in.ProjectPath)
	summary := strings.TrimSpace(in.Summary)
	if summary == "" {
		return MemoryEvent{}, errors.New("Memory summary cannot be empty")
	}
	eventType := normalizeEventType(in.EventType)
	createdAt := in.CreatedAt
	if createdAt == 0 {
		createdAt = time.Now().UnixMilli()
	}
	var details *string
	if d := strings.TrimSpace(in.Details); d != "" {
		details = &d
	}

	var detailsArg any
	if details != nil {
		detailsArg = *details
	}
	if _, err := s.db.Exec(`INSERT INTO project_changes(project_path, event_type, summary, details, created_at) VALUES(?,?,?,?,?)`, resolved, eventType, summary, detailsArg, createdAt); err != nil {
		return MemoryEvent{}, err
	}
	// Prune legacy events to newest 500
	_, _ = s.db.Exec(`DELETE FROM project_changes WHERE project_path = ? AND rowid NOT IN (SELECT rowid FROM project_changes WHERE project_path = ? ORDER BY created_at DESC, rowid DESC LIMIT 500)`, resolved, resolved)

	var activeSessionID *string
	if eventType != "index" {
		var sessID string
		err := s.db.QueryRow(`SELECT id FROM memory_sessions WHERE project_path = ? AND status = 'active' ORDER BY started_at DESC LIMIT 1`, resolved).Scan(&sessID)
		if errors.Is(err, sql.ErrNoRows) {
			sessID = uuid.NewString()
			task := strings.TrimSpace(in.CurrentTask)
			if task == "" {
				task = summary
			}
			_, _ = s.db.Exec(`INSERT INTO memory_sessions(id, project_path, task, status, started_at) VALUES(?,?,?,'active',?)`, sessID, resolved, task, createdAt)
		}
		if sessID != "" {
			activeSessionID = &sessID
			_, _ = s.db.Exec(`INSERT INTO memory_scratchpad(session_id, project_path, event_type, summary, details, created_at, compacted_at) VALUES(?,?,?,?,?,?,NULL)`, sessID, resolved, eventType, summary, detailsArg, createdAt)
		}
	}

	// Upsert project_state
	var exTask, exPlan, exNote, exSess sql.NullString
	_ = s.db.QueryRow(`SELECT current_task, last_plan_path, last_note, active_session_id FROM project_state WHERE project_path = ?`, resolved).Scan(&exTask, &exPlan, &exNote, &exSess)

	lastNote := summary
	if eventType == "index" && exNote.Valid && exNote.String != "" {
		lastNote = exNote.String
	}
	var curTask any
	if strings.TrimSpace(in.CurrentTask) != "" {
		curTask = strings.TrimSpace(in.CurrentTask)
	} else if exTask.Valid {
		curTask = exTask.String
	} else if eventType != "index" && eventType != "plan" {
		curTask = lastNote
	}
	var lastPlan any
	if strings.TrimSpace(in.LastPlanPath) != "" {
		lastPlan = strings.TrimSpace(in.LastPlanPath)
	} else if exPlan.Valid {
		lastPlan = exPlan.String
	}
	var sessArg any
	if activeSessionID != nil {
		sessArg = *activeSessionID
	} else if exSess.Valid {
		sessArg = exSess.String
	}

	_, _ = s.db.Exec(`INSERT INTO project_state(project_path, current_task, last_plan_path, last_note, active_session_id, updated_at) VALUES(?,?,?,?,?,?)
		ON CONFLICT(project_path) DO UPDATE SET current_task=excluded.current_task, last_plan_path=excluded.last_plan_path, last_note=excluded.last_note, active_session_id=excluded.active_session_id, updated_at=excluded.updated_at`,
		resolved, curTask, lastPlan, lastNote, sessArg, createdAt)

	activate := true
	if in.ActivateProject != nil {
		activate = *in.ActivateProject
	}
	if activate {
		_, _ = s.db.Exec(`INSERT INTO active_project(id, project_path, updated_at) VALUES(1,?,?) ON CONFLICT(id) DO UPDATE SET project_path=excluded.project_path, updated_at=excluded.updated_at`, resolved, createdAt)
	}

	return MemoryEvent{
		ProjectPath: resolved,
		EventType:   eventType,
		Summary:     summary,
		Details:     details,
		CreatedAt:   createdAt,
	}, nil
}
