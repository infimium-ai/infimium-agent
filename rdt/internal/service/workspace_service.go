package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/infimium-ai/infimium-agent/rdt/internal/access"
	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
	"github.com/infimium-ai/infimium-agent/rdt/internal/planning"
	"github.com/infimium-ai/infimium-agent/rdt/internal/store"
	"github.com/infimium-ai/infimium-agent/rdt/internal/trace"
	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
)

// WorkspaceOptions configures a multi-project WorkspaceService.
type WorkspaceOptions struct {
	Project       string
	Workspace     string
	GraphDB       string
	MapDB         string
	MemoryDB      string
	Access        *access.Controller
	Planner       planning.Planner
	Model         string
	SnapshotIndex *bool
}

// RegisteredProject describes a project registered in premium_projects.
type RegisteredProject struct {
	Workspace string `json:"workspace"`
	Project   string `json:"project"`
	Name      string `json:"name"`
	GraphDB   string `json:"graphDb"`
}

// WorkspaceService manages explicit project registration and routes tool/API calls to per-project Services.
type WorkspaceService struct {
	Root           string
	Access         *access.Controller
	Model          string
	opts           WorkspaceOptions
	db             *sql.DB
	mu             sync.Mutex
	services       map[string]*Service
	runtimeStarted bool
}

// CreateWorkspaceService opens premium_projects in mapDb and registers the initial project (and optional workspace).
func CreateWorkspaceService(opts WorkspaceOptions) (*WorkspaceService, error) {
	if opts.MapDB == "" {
		return nil, errors.New("mapDb path is required.")
	}
	if err := os.MkdirAll(filepath.Dir(opts.MapDB), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", opts.MapDB)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout=5000;
		CREATE TABLE IF NOT EXISTS premium_projects(workspace TEXT NOT NULL, project TEXT NOT NULL UNIQUE, name TEXT NOT NULL, graph_db TEXT NOT NULL);`); err != nil {
		_ = db.Close()
		return nil, err
	}

	initial, err := util.ProjectRoot(opts.Project)
	if err != nil {
		_ = db.Close()
		return nil, err
	}

	ws := &WorkspaceService{
		Root:     initial,
		Access:   opts.Access,
		Model:    opts.Model,
		opts:     opts,
		db:       db,
		services: map[string]*Service{},
	}

	var exists int
	if err := db.QueryRow("SELECT 1 FROM premium_projects WHERE project=?", initial).Scan(&exists); err != nil {
		if _, err := ws.addProject(filepath.Dir(initial), initial, ""); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	if opts.Workspace != "" {
		if _, err := ws.register(opts.Workspace); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return ws, nil
}

func (w *WorkspaceService) addProject(workspace, project, name string) (string, error) {
	root, err := util.ProjectRoot(project)
	if err != nil {
		return "", err
	}
	if name == "" {
		name = filepath.Base(root)
	}
	_, err = w.db.Exec(
		`INSERT INTO premium_projects VALUES(?,?,?,?) ON CONFLICT(project) DO UPDATE SET workspace=excluded.workspace,name=excluded.name`,
		workspace, root, name, w.opts.GraphDB,
	)
	return root, err
}

func (w *WorkspaceService) register(path string) ([]RegisteredProject, error) {
	workspace, err := util.ProjectRoot(path)
	if err != nil {
		return nil, err
	}
	configPath := filepath.Join(workspace, "infimium.workspace.json")
	if _, err := os.Stat(configPath); err == nil {
		rawBytes, err := os.ReadFile(configPath)
		if err != nil {
			return nil, err
		}
		var data struct {
			Projects []json.RawMessage `json:"projects"`
		}
		if err := json.Unmarshal(rawBytes, &data); err != nil {
			return nil, err
		}
		if len(data.Projects) == 0 || len(data.Projects) > 100 {
			return nil, errors.New("Workspace must define 1-100 projects.")
		}
		type itemSpec struct {
			project string
			name    string
		}
		items := make([]itemSpec, 0, len(data.Projects))
		for _, rawItem := range data.Projects {
			var str string
			if err := json.Unmarshal(rawItem, &str); err == nil {
				resolved, err := util.ProjectRoot(filepath.Join(workspace, str))
				if err != nil {
					return nil, err
				}
				items = append(items, itemSpec{project: resolved})
				continue
			}
			var obj struct {
				Path string `json:"path"`
				Name string `json:"name"`
				ID   string `json:"id"`
			}
			if err := json.Unmarshal(rawItem, &obj); err != nil || obj.Path == "" {
				return nil, errors.New("Workspace project path is required.")
			}
			target := obj.Path
			if !filepath.IsAbs(target) {
				target = filepath.Join(workspace, target)
			}
			resolved, err := util.ProjectRoot(target)
			if err != nil {
				return nil, err
			}
			name := obj.Name
			if name == "" {
				name = obj.ID
			}
			items = append(items, itemSpec{project: resolved, name: name})
		}

		tx, err := w.db.Begin()
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			name := item.name
			if name == "" {
				name = filepath.Base(item.project)
			}
			if _, err := tx.Exec(
				`INSERT INTO premium_projects VALUES(?,?,?,?) ON CONFLICT(project) DO UPDATE SET workspace=excluded.workspace,name=excluded.name`,
				workspace, item.project, name, w.opts.GraphDB,
			); err != nil {
				_ = tx.Rollback()
				return nil, err
			}
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
	} else {
		if _, err := w.addProject(filepath.Dir(workspace), workspace, ""); err != nil {
			return nil, err
		}
	}
	return w.Projects()
}

// Projects lists all registered projects.
func (w *WorkspaceService) Projects() ([]RegisteredProject, error) {
	if _, err := w.Access.Require("infimium_map"); err != nil {
		return nil, err
	}
	rows, err := w.db.Query(`SELECT workspace,project,name,graph_db FROM premium_projects ORDER BY workspace,name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RegisteredProject{}
	for rows.Next() {
		var p RegisteredProject
		if err := rows.Scan(&p.Workspace, &p.Project, &p.Name, &p.GraphDB); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// RegisterWorkspace validates and registers a project or workspace directory.
func (w *WorkspaceService) RegisterWorkspace(path string) ([]RegisteredProject, error) {
	if _, err := w.Access.Require("infimium_map"); err != nil {
		return nil, err
	}
	if path == "" || len(path) > 4096 {
		return nil, errors.New("Workspace path is required.")
	}
	return w.register(path)
}

func (w *WorkspaceService) selected(input map[string]any) (*Service, map[string]any, error) {
	args := make(map[string]any, len(input))
	var projectPath string
	for k, v := range input {
		if k == "project_path" {
			if s, ok := v.(string); ok {
				projectPath = s
			}
			continue
		}
		args[k] = v
	}
	root := w.Root
	if projectPath != "" {
		resolved, err := util.ProjectRoot(projectPath)
		if err != nil {
			return nil, nil, err
		}
		root = resolved
	}

	var regWorkspace, regGraphDB string
	if err := w.db.QueryRow(`SELECT workspace, graph_db FROM premium_projects WHERE project=?`, root).Scan(&regWorkspace, &regGraphDB); err != nil {
		return nil, nil, errors.New("Project is not registered in this workspace. Add it from the project switcher.")
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	svc, ok := w.services[root]
	if !ok {
		wsName := regWorkspace
		var err error
		svc, err = CreateService(Options{
			Project:       root,
			GraphDB:       regGraphDB,
			MapDB:         w.opts.MapDB,
			MemoryDB:      w.opts.MemoryDB,
			Access:        w.opts.Access,
			Planner:       w.opts.Planner,
			Model:         w.opts.Model,
			SnapshotIndex: w.opts.SnapshotIndex,
			RelatedProjects: func() []string {
				rows, err := w.db.Query(`SELECT project FROM premium_projects WHERE workspace=?`, wsName)
				if err != nil {
					return nil
				}
				defer rows.Close()
				var out []string
				for rows.Next() {
					var p string
					if rows.Scan(&p) == nil {
						out = append(out, p)
					}
				}
				return out
			},
		})
		if err != nil {
			return nil, nil, err
		}
		if w.runtimeStarted {
			svc.StartRuntime()
		}
		w.services[root] = svc
	}
	return svc, args, nil
}

// Graph delegates graph_engineering to the selected registered project.
func (w *WorkspaceService) Graph(input map[string]any) (model.Graph, error) {
	svc, args, err := w.selected(input)
	if err != nil {
		return model.Graph{}, err
	}
	return svc.Graph(args)
}

// GetMap delegates infimium_getmap to the selected registered project.
func (w *WorkspaceService) GetMap(input map[string]any) (any, error) {
	svc, args, err := w.selected(input)
	if err != nil {
		return nil, err
	}
	return svc.GetMap(args)
}

// Dispatch delegates infimium_map to the selected registered project.
func (w *WorkspaceService) Dispatch(ctx context.Context, input map[string]any) (any, error) {
	svc, args, err := w.selected(input)
	if err != nil {
		return nil, err
	}
	return svc.Dispatch(ctx, args)
}

// Schedule delegates calendar operations to the selected registered project.
func (w *WorkspaceService) Schedule(input map[string]any) (any, error) {
	svc, args, err := w.selected(input)
	if err != nil {
		return nil, err
	}
	return svc.Schedule(args)
}

// AccessRequest delegates access-request submission to the selected registered project.
func (w *WorkspaceService) AccessRequest(input map[string]any) (*access.AccessRequestResult, error) {
	svc, args, err := w.selected(input)
	if err != nil {
		return nil, err
	}
	return svc.AccessRequest(args)
}

// Traces delegates engine traces listing to the selected registered project.
func (w *WorkspaceService) Traces(input map[string]any) ([]trace.TraceRunRecord, error) {
	svc, args, err := w.selected(input)
	if err != nil {
		return nil, err
	}
	id, _ := args["id"].(string)
	return svc.Traces(id)
}

// Runtime delegates background runtime status/toggle to the selected registered project.
func (w *WorkspaceService) Runtime(input map[string]any) (map[string]any, error) {
	svc, args, err := w.selected(input)
	if err != nil {
		return nil, err
	}
	return svc.Runtime(args)
}

// ProjectContext delegates read-only project memory context to the selected registered project.
func (w *WorkspaceService) ProjectContext(input map[string]any) (map[string]any, error) {
	svc, _, err := w.selected(input)
	if err != nil {
		return nil, err
	}
	return svc.ProjectContext()
}

// Worktrees delegates worktree listing/opening to the selected registered project.
func (w *WorkspaceService) Worktrees(input map[string]any) (any, error) {
	svc, args, err := w.selected(input)
	if err != nil {
		return nil, err
	}
	return svc.Worktrees(args)
}

// Repositories returns merged registration + git/runtime info for all registered projects.
func (w *WorkspaceService) Repositories() ([]map[string]any, error) {
	projects, err := w.Projects()
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(projects))
	for _, row := range projects {
		svc, _, err := w.selected(map[string]any{"project_path": row.Project})
		if err != nil {
			return nil, err
		}
		info, err := svc.Repository()
		if err != nil {
			return nil, err
		}
		b, _ := json.Marshal(info)
		merged := map[string]any{}
		_ = json.Unmarshal(b, &merged)
		merged["workspace"] = row.Workspace
		merged["project"] = row.Project
		merged["name"] = row.Name
		merged["graphDb"] = row.GraphDB
		out = append(out, merged)
	}
	return out, nil
}

// StartRuntime starts background runtimes for all registered projects.
func (w *WorkspaceService) StartRuntime() {
	w.mu.Lock()
	w.runtimeStarted = true
	w.mu.Unlock()
	projects, err := w.Projects()
	if err != nil {
		return
	}
	for _, row := range projects {
		if svc, _, err := w.selected(map[string]any{"project_path": row.Project}); err == nil {
			svc.StartRuntime()
		}
	}
}

// StopRuntime stops all active project runtimes.
func (w *WorkspaceService) StopRuntime() {
	w.mu.Lock()
	w.runtimeStarted = false
	svcs := make([]*Service, 0, len(w.services))
	for _, s := range w.services {
		svcs = append(svcs, s)
	}
	w.mu.Unlock()
	for _, s := range svcs {
		s.StopRuntime()
	}
}

// RunDue triggers due scheduled roadmap generations across all registered projects.
func (w *WorkspaceService) RunDue(nowMs int64) []any {
	_, _, _ = w.selected(map[string]any{})
	if nowMs == 0 {
		nowMs = time.Now().UnixMilli()
	}
	registered := map[string]bool{}
	if rows, err := w.db.Query(`SELECT project FROM premium_projects`); err == nil {
		for rows.Next() {
			var p string
			if rows.Scan(&p) == nil {
				registered[p] = true
			}
		}
		_ = rows.Close()
	}

	dueProjects := map[string]bool{}
	rows, err := w.db.Query(`SELECT DISTINCT project, scheduled_date, timezone FROM premium_schedule WHERE archived=0 AND scheduled_date IS NOT NULL`)
	if err == nil {
		for rows.Next() {
			var proj, schedDate, tz string
			if rows.Scan(&proj, &schedDate, &tz) == nil {
				if registered[proj] && schedDate <= store.DayInZone(nowMs, tz) {
					dueProjects[proj] = true
				}
			}
		}
		_ = rows.Close()
	}

	results := []any{}
	for proj := range dueProjects {
		if svc, _, err := w.selected(map[string]any{"project_path": proj}); err == nil {
			if r := svc.RunDue(nowMs); r != nil {
				results = append(results, r)
			}
		}
	}
	return results
}

// Close shuts down all project services and closes the workspace database handle.
func (w *WorkspaceService) Close() {
	if w == nil {
		return
	}
	w.mu.Lock()
	svcs := make([]*Service, 0, len(w.services))
	for _, s := range w.services {
		svcs = append(svcs, s)
	}
	w.services = map[string]*Service{}
	w.mu.Unlock()
	for _, s := range svcs {
		s.Close()
	}
	if w.db != nil {
		_ = w.db.Close()
	}
}
