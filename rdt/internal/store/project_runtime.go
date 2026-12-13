package store

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/infimium-ai/infimium-agent/rdt/internal/gitinfo"
	"github.com/infimium-ai/infimium-agent/rdt/internal/memory"
	"github.com/infimium-ai/infimium-agent/rdt/internal/planning"
	_ "modernc.org/sqlite"
)

var (
	fileExtRe     = regexp.MustCompile(`\.[^./]+$`)
	entryCandRe   = regexp.MustCompile(`(?i)^(?:(?:src|lib)/)?(?:main|app|index)\.(?:dart|[cm]?[jt]sx?|py|go|rs)$`)
)

type ProjectRuntime struct {
	db         *sql.DB
	snapshots  *planning.PlanningSnapshots
	project    string
	memoryDB   string
	intervalMs int
	mu         sync.Mutex
	started    bool
	closed     bool
	checking   bool
	timer      *time.Timer
	doneCh     chan struct{}
}

func NewProjectRuntime(db *sql.DB, snapshots *planning.PlanningSnapshots, project, memoryDB string, intervalMs int) (*ProjectRuntime, error) {
	if intervalMs <= 0 {
		intervalMs = 5000
	}
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS premium_runtime(project TEXT PRIMARY KEY,enabled INTEGER NOT NULL DEFAULT 1,snapshot_id TEXT,last_checked INTEGER,error TEXT);
		CREATE TABLE IF NOT EXISTS premium_recent_changes(id TEXT PRIMARY KEY,project TEXT NOT NULL,snapshot_id TEXT NOT NULL,path TEXT NOT NULL,kind TEXT NOT NULL,created_at INTEGER NOT NULL,body TEXT NOT NULL,memory_state TEXT NOT NULL DEFAULT 'pending');
		CREATE INDEX IF NOT EXISTS premium_changes_project ON premium_recent_changes(project,created_at);
	`); err != nil {
		return nil, err
	}
	hasBaseline := false
	if rows, err := db.Query(`PRAGMA table_info(premium_runtime)`); err == nil {
		for rows.Next() {
			var cid int
			var name, colType string
			var notnull, pk int
			var dflt sql.NullString
			if rows.Scan(&cid, &name, &colType, &notnull, &dflt, &pk) == nil && name == "baseline_notice" {
				hasBaseline = true
			}
		}
		rows.Close()
	}
	if !hasBaseline {
		_, _ = db.Exec(`ALTER TABLE premium_runtime ADD COLUMN baseline_notice TEXT`)
	}
	_, _ = db.Exec(`INSERT OR IGNORE INTO premium_runtime(project) VALUES(?)`, project)
	return &ProjectRuntime{
		db:         db,
		snapshots:  snapshots,
		project:    project,
		memoryDB:   memoryDB,
		intervalMs: intervalMs,
	}, nil
}

func (r *ProjectRuntime) Status() map[string]any {
	var enabled int
	var snapID, errCol, notice sql.NullString
	var lastChecked sql.NullInt64
	_ = r.db.QueryRow(`SELECT enabled,snapshot_id,last_checked,error,baseline_notice FROM premium_runtime WHERE project=?`, r.project).
		Scan(&enabled, &snapID, &lastChecked, &errCol, &notice)

	var snap *planning.PlanningSnapshot
	if snapID.Valid && snapID.String != "" {
		if s, err := r.snapshots.Load(snapID.String); err == nil {
			snap = s
		}
	}
	changes := []map[string]any{}
	if rows, err := r.db.Query(`SELECT id,project,snapshot_id,path,kind,created_at,body,memory_state FROM premium_recent_changes WHERE project=? ORDER BY created_at DESC,rowid DESC LIMIT 30`, r.project); err == nil {
		for rows.Next() {
			var id, proj, sid, p, kind, body, memState string
			var ca int64
			if rows.Scan(&id, &proj, &sid, &p, &kind, &ca, &body, &memState) == nil {
				item := map[string]any{
					"id": id, "project": proj, "snapshot_id": sid, "path": p,
					"kind": kind, "created_at": ca, "memory_state": memState,
				}
				var parsed map[string]any
				if json.Unmarshal([]byte(body), &parsed) == nil {
					for k, v := range parsed {
						item[k] = v
					}
				}
				changes = append(changes, item)
			}
		}
		rows.Close()
	}

	r.mu.Lock()
	running := r.started && !r.closed
	checking := r.checking
	r.mu.Unlock()

	var snapIDVal, errVal, noticeVal any
	if snapID.Valid {
		snapIDVal = snapID.String
	}
	if errCol.Valid {
		errVal = errCol.String
	}
	if notice.Valid {
		noticeVal = notice.String
	}
	var lcVal any
	if lastChecked.Valid {
		lcVal = lastChecked.Int64
	}
	var cov any
	if snap != nil {
		cov = snap.Coverage
	}
	return map[string]any{
		"project":         r.project,
		"enabled":         enabled != 0,
		"snapshot_id":     snapIDVal,
		"last_checked":    lcVal,
		"error":           errVal,
		"baseline_notice": noticeVal,
		"running":         running,
		"checking":        checking,
		"coverage":        cov,
		"changes":         changes,
		"scope":           "Captured source changes between checks; not every keystroke or complete program semantics.",
	}
}

func (r *ProjectRuntime) Summary() gitinfo.RuntimeStatusSummary {
	st := r.Status()
	out := gitinfo.RuntimeStatusSummary{
		Checking: st["checking"].(bool),
		Enabled:  st["enabled"].(bool),
	}
	if lc, ok := st["last_checked"].(int64); ok {
		out.LastChecked = &lc
	}
	if cov, ok := st["coverage"].(planning.PlanningSnapshot); ok {
		f := cov.Coverage.Files
		s := cov.Coverage.Symbols
		l := len(cov.Coverage.Limitations)
		out.IndexedFiles = &f
		out.IndexedSymbols = &s
		out.Limitations = &l
	} else if covVal, ok := st["coverage"]; ok && covVal != nil {
		b, _ := json.Marshal(covVal)
		var c struct {
			Files       int   `json:"files"`
			Symbols     int   `json:"symbols"`
			Limitations []any `json:"limitations"`
		}
		if json.Unmarshal(b, &c) == nil {
			out.IndexedFiles = &c.Files
			out.IndexedSymbols = &c.Symbols
			l := len(c.Limitations)
			out.Limitations = &l
		}
	}
	return out
}

func (r *ProjectRuntime) IndexPath(fallback string) string {
	var snapID sql.NullString
	if err := r.db.QueryRow(`SELECT snapshot_id FROM premium_runtime WHERE project=?`, r.project).Scan(&snapID); err == nil && snapID.Valid && snapID.String != "" {
		if p, err := r.snapshots.Path(snapID.String); err == nil {
			return p
		}
	}
	return fallback
}

func (r *ProjectRuntime) Structure() map[string]any {
	var snapID sql.NullString
	if err := r.db.QueryRow(`SELECT snapshot_id FROM premium_runtime WHERE project=?`, r.project).Scan(&snapID); err != nil || !snapID.Valid || snapID.String == "" {
		return nil
	}
	snap, err := r.snapshots.Load(snapID.String)
	if err != nil {
		return nil
	}
	folders := map[string]int{}
	exts := map[string]int{}
	entryCands := []string{}
	for _, f := range snap.Manifest {
		parts := strings.Split(f.Path, "/")
		folder := "."
		if len(parts) > 2 {
			folder = strings.Join(parts[:2], "/")
		} else if len(parts) > 1 {
			folder = parts[0]
		}
		folders[folder]++
		ext := "no extension"
		if m := fileExtRe.FindString(f.Path); m != "" {
			ext = m
		}
		exts[ext]++
		if entryCandRe.MatchString(f.Path) {
			entryCands = append(entryCands, f.Path)
		}
	}
	type kv struct {
		k string
		v int
	}
	var fList []kv
	for k, v := range folders {
		fList = append(fList, kv{k, v})
	}
	sort.Slice(fList, func(i, j int) bool {
		if fList[i].v != fList[j].v {
			return fList[i].v > fList[j].v
		}
		return fList[i].k < fList[j].k
	})
	if len(fList) > 24 {
		fList = fList[:24]
	}
	outFolders := make([]map[string]any, len(fList))
	for i, item := range fList {
		outFolders[i] = map[string]any{"path": item.k, "files": item.v}
	}
	var eList []kv
	for k, v := range exts {
		eList = append(eList, kv{k, v})
	}
	sort.Slice(eList, func(i, j int) bool {
		if eList[i].v != eList[j].v {
			return eList[i].v > eList[j].v
		}
		return eList[i].k < eList[j].k
	})
	outExts := make([]map[string]any, len(eList))
	for i, item := range eList {
		outExts[i] = map[string]any{"extension": item.k, "files": item.v}
	}
	return map[string]any{
		"snapshotId":      snap.ID,
		"capturedAt":      snap.CreatedAt,
		"files":           snap.Coverage.Files,
		"symbols":         snap.Coverage.Symbols,
		"folders":         outFolders,
		"extensions":      outExts,
		"entryCandidates": entryCands,
		"policy":          "Observed indexed paths and declarations, not an inferred purpose or verified runtime entry flow.",
	}
}

func (r *ProjectRuntime) SetEnabled(enabled bool) map[string]any {
	_, _ = r.db.Exec(`UPDATE premium_runtime SET enabled=? WHERE project=?`, boolInt(enabled), r.project)
	r.mu.Lock()
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	started := r.started
	r.mu.Unlock()
	if enabled && started {
		r.schedule(0)
	}
	return r.Status()
}

func (r *ProjectRuntime) Start() {
	r.mu.Lock()
	if r.started {
		r.mu.Unlock()
		return
	}
	r.started = true
	r.closed = false
	r.mu.Unlock()
	if enabled, _ := r.Status()["enabled"].(bool); enabled {
		r.schedule(0)
	}
}

func (r *ProjectRuntime) schedule(delayMs int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.timer != nil {
		r.timer.Stop()
	}
	if r.closed {
		return
	}
	r.timer = time.AfterFunc(time.Duration(delayMs)*time.Millisecond, func() {
		_, _ = r.Tick()
		r.mu.Lock()
		closed := r.closed
		r.mu.Unlock()
		if !closed {
			if enabled, _ := r.Status()["enabled"].(bool); enabled {
				r.schedule(r.intervalMs)
			}
		}
	})
}

func (r *ProjectRuntime) Tick() (*planning.PlanningSnapshot, error) {
	r.mu.Lock()
	if r.closed || r.checking {
		r.mu.Unlock()
		return nil, nil
	}
	r.mu.Unlock()
	if enabled, _ := r.Status()["enabled"].(bool); !enabled {
		return nil, nil
	}
	r.mu.Lock()
	if r.checking || r.closed {
		r.mu.Unlock()
		return nil, nil
	}
	r.checking = true
	r.doneCh = make(chan struct{})
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		r.checking = false
		close(r.doneCh)
		r.mu.Unlock()
	}()
	return r.capture()
}

func (r *ProjectRuntime) records(id string) map[string]planning.SnapshotFileRecord {
	out := map[string]planning.SnapshotFileRecord{}
	if id == "" {
		return out
	}
	p, err := r.snapshots.Path(id)
	if err != nil {
		return out
	}
	db, err := sql.Open("sqlite", "file:"+p+"?mode=ro")
	if err != nil {
		return out
	}
	defer db.Close()
	rows, err := db.Query(`SELECT path,body FROM snapshot_files`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var path, body string
		if rows.Scan(&path, &body) == nil {
			var rec planning.SnapshotFileRecord
			if json.Unmarshal([]byte(body), &rec) == nil {
				out[path] = rec
			}
		}
	}
	return out
}

func (r *ProjectRuntime) capture() (*planning.PlanningSnapshot, error) {
	var prev sql.NullString
	_ = r.db.QueryRow(`SELECT snapshot_id FROM premium_runtime WHERE project=?`, r.project).Scan(&prev)
	snap, err := r.snapshots.Refresh("")
	if err != nil {
		r.mu.Lock()
		closed := r.closed
		r.mu.Unlock()
		if !closed {
			msg := err.Error()
			if len(msg) > 500 {
				msg = msg[:500]
			}
			_, _ = r.db.Exec(`UPDATE premium_runtime SET last_checked=?,error=? WHERE project=?`, time.Now().UnixMilli(), msg, r.project)
		}
		return nil, err
	}
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return nil, nil
	}
	prevID := ""
	if prev.Valid {
		prevID = prev.String
	}
	if prevID != snap.ID {
		var prior *planning.PlanningSnapshot
		if prevID != "" {
			prior, _ = r.snapshots.Load(prevID)
		}
		formatChanged := prior != nil && prior.Version != snap.Version
		before := map[string]planning.SnapshotFileRecord{}
		if !formatChanged && prevID != "" {
			before = r.records(prevID)
		}
		after := r.records(snap.ID)
		now := time.Now().UnixMilli()
		var changes []map[string]any
		if prevID != "" && !formatChanged {
			allPaths := map[string]bool{}
			for p := range before {
				allPaths[p] = true
			}
			for p := range after {
				allPaths[p] = true
			}
			for p := range allPaths {
				oldRec, hasOld := before[p]
				nextRec, hasNext := after[p]
				if hasOld && hasNext && oldRec.Hash == nextRec.Hash {
					continue
				}
				kind := "modified"
				if !hasOld {
					kind = "added"
				} else if !hasNext {
					kind = "deleted"
				}
				var patch *StructuredPatchResult
				var lim any
				if len(oldRec.Source)+len(nextRec.Source) > 150000 {
					lim = "Diff omitted: file exceeds preview budget. Hash and symbol changes are retained."
				} else {
					patch = StructuredPatch(p, p, oldRec.Source, nextRec.Source, 3)
					if patch == nil {
						lim = "Diff omitted: computation budget exceeded."
					} else if pb, _ := json.Marshal(patch); len(pb) > 50000 {
						patch = nil
						lim = "Diff omitted: preview exceeds storage budget."
					}
				}
				symsSrc := nextRec.Symbols
				if !hasNext {
					symsSrc = oldRec.Symbols
				}
				symNames := make([]string, 0, min(50, len(symsSrc)))
				for i := 0; i < len(symsSrc) && i < 50; i++ {
					symNames = append(symNames, symsSrc[i].Name)
				}
				var oldHash, newHash any
				if hasOld {
					oldHash = oldRec.Hash
				}
				if hasNext {
					newHash = nextRec.Hash
				}
				changes = append(changes, map[string]any{
					"id":         uuid.NewString(),
					"path":       p,
					"kind":       kind,
					"oldHash":    oldHash,
					"newHash":    newHash,
					"symbols":    symNames,
					"patch":      patch,
					"limitation": lim,
				})
			}
		}
		if _, err := r.db.Exec(`BEGIN IMMEDIATE`); err == nil {
			ok := true
			for _, ch := range changes {
				b, _ := json.Marshal(ch)
				if _, err := r.db.Exec(`INSERT INTO premium_recent_changes(id,project,snapshot_id,path,kind,created_at,body) VALUES(?,?,?,?,?,?,?)`,
					ch["id"], r.project, snap.ID, ch["path"], ch["kind"], now, string(b)); err != nil {
					ok = false
					break
				}
			}
			if ok {
				_, _ = r.db.Exec(`UPDATE premium_runtime SET snapshot_id=?,last_checked=?,error=NULL WHERE project=?`, snap.ID, now, r.project)
				if formatChanged {
					_, _ = r.db.Exec(`UPDATE premium_runtime SET baseline_notice=? WHERE project=?`, "Source baseline refreshed after an index format upgrade. Existing observations and referenced snapshots are preserved; changes spanning this upgrade are not inferred.", r.project)
				}
				_, _ = r.db.Exec(`DELETE FROM premium_recent_changes WHERE project=? AND id NOT IN(SELECT id FROM premium_recent_changes WHERE project=? ORDER BY created_at DESC,rowid DESC LIMIT 200)`, r.project, r.project)
				_, _ = r.db.Exec(`COMMIT`)
			} else {
				_, _ = r.db.Exec(`ROLLBACK`)
			}
		}
	} else {
		_, _ = r.db.Exec(`UPDATE premium_runtime SET last_checked=?,error=NULL WHERE project=?`, time.Now().UnixMilli(), r.project)
	}
	r.publishPending()
	r.EnsureOverview()
	return snap, nil
}

func (r *ProjectRuntime) EnsureOverview() {
	if r.memoryDB == "" {
		return
	}
	if ro, err := memory.OpenProjectMemoryStore(r.memoryDB, memory.MemoryStoreOptions{ReadOnly: true, BusyTimeoutMs: 250}); err == nil {
		ov := ro.GetProjectOverview(r.project)
		ro.Close()
		if ov != nil {
			return
		}
	}
	rw, err := memory.OpenProjectMemoryStore(r.memoryDB)
	if err != nil {
		return
	}
	defer rw.Close()
	if rw.GetProjectOverview(r.project) != nil {
		return
	}
	ov := memory.ReadProjectOverview(r.project)
	b, _ := json.Marshal(ov)
	_ = rw.SaveProjectOverview(memory.StoredProjectOverview{
		ProjectID:    ov.ProjectID,
		ProjectPath:  r.project,
		OverviewJSON: string(b),
		UpdatedAt:    time.Now().UnixMilli(),
	})
}

func (r *ProjectRuntime) publishPending() {
	if r.memoryDB == "" {
		return
	}
	rows, err := r.db.Query(`SELECT id,path,kind,body FROM premium_recent_changes WHERE project=? AND memory_state='pending' ORDER BY created_at LIMIT 200`, r.project)
	if err != nil {
		return
	}
	type pendingRow struct{ id, path, kind, body string }
	var list []pendingRow
	for rows.Next() {
		var pr pendingRow
		if rows.Scan(&pr.id, &pr.path, &pr.kind, &pr.body) == nil {
			list = append(list, pr)
		}
	}
	rows.Close()
	if len(list) == 0 {
		return
	}
	mem, err := memory.OpenProjectMemoryStore(r.memoryDB)
	if err != nil {
		return
	}
	defer mem.Close()
	actFalse := false
	for _, row := range list {
		var parsed struct {
			Symbols []string `json:"symbols"`
		}
		_ = json.Unmarshal([]byte(row.body), &parsed)
		symLabel := "not resolved"
		if len(parsed.Symbols) > 0 {
			symLabel = strings.Join(parsed.Symbols, ", ")
		}
		_, _ = mem.Remember(memory.RememberInput{
			ProjectPath:     r.project,
			EventType:       "index",
			ActivateProject: &actFalse,
			Summary:         "Recent source change: " + row.kind + " " + filepath.ToSlash(row.path),
			Details:         "Observation " + row.id + "; indexed symbols: " + symLabel + ". Source observation, not an agent completion claim.",
		})
		_, _ = r.db.Exec(`UPDATE premium_recent_changes SET memory_state=? WHERE id=?`, "recorded", row.id)
	}
}

func (r *ProjectRuntime) Stop() {
	r.mu.Lock()
	r.closed = true
	r.started = false
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	done := r.doneCh
	checking := r.checking
	r.mu.Unlock()
	if checking && done != nil {
		<-done
	}
}
