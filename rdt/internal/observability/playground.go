package observability

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	_ "modernc.org/sqlite"

	"github.com/infimium-ai/infimium-agent/rdt/internal/indexer"
)

type playgroundPaths struct {
	projectPath string
	graphDBPath string
	codeDBPath  string
	vectorDB    string
	contextPath string
}

type workspaceProject struct {
	ID        string
	Path      string
	Role      *string
	DependsOn []string
}

type workspaceDef struct {
	SchemaVersion int
	WorkspaceID   string
	Name          string
	ManifestPath  string
	RootPath      string
	Projects      []workspaceProject
}

// ScopeProject describes one project in ReadPlaygroundScope.
type ScopeProject struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Path   string  `json:"path"`
	Role   *string `json:"role"`
	Active bool    `json:"active"`
}

// ScopeWorkspace describes one workspace in ReadPlaygroundScope.
type ScopeWorkspace struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Active   bool           `json:"active"`
	Projects []ScopeProject `json:"projects"`
}

// PlaygroundScope is returned by GET /api/observability/scope.
type PlaygroundScope struct {
	Mode              string           `json:"mode"`
	ActiveWorkspaceID *string          `json:"activeWorkspaceId"`
	WorkspaceName     *string          `json:"workspaceName"`
	ActiveProjectPath string           `json:"activeProjectPath"`
	Workspaces        []ScopeWorkspace `json:"workspaces"`
	Projects          []ScopeProject   `json:"projects"`
}

type playgroundSymbol struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	Type               string `json:"type"`
	Language           string `json:"language"`
	FilePath           string `json:"filePath"`
	RelativePath       string `json:"relativePath"`
	LineStart          int    `json:"lineStart"`
	LineEnd            int    `json:"lineEnd"`
	Skeleton           string `json:"skeleton"`
	FullImplementation string `json:"fullImplementation"`
	ProjectID          string `json:"projectId,omitempty"`
	ProjectName        string `json:"projectName,omitempty"`
	ProjectPath        string `json:"projectPath,omitempty"`
}

func createProjectID(projectPath string) string {
	canon := canonicalPath(projectPath)
	base := filepath.Base(canon)
	var slug strings.Builder
	for _, r := range strings.ToLower(base) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			slug.WriteRune(r)
		} else {
			slug.WriteByte('-')
		}
	}
	cleaned := strings.Trim(slug.String(), "-")
	if cleaned == "" {
		cleaned = "project"
	}
	sum := sha256.Sum256([]byte(canon))
	return cleaned + "-" + hex.EncodeToString(sum[:4])
}

func canonicalPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = p
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	return abs
}

func readDotenvValue(envPath, key string) string {
	f, err := os.Open(envPath)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:eq])
		if k != key {
			continue
		}
		val := strings.TrimSpace(line[eq+1:])
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		return strings.TrimSpace(val)
	}
	return ""
}

func resolveProjectDataPath(projectPath string) string {
	if configured := strings.TrimSpace(os.Getenv("INFIMIUM_DATA_DIR")); configured != "" {
		abs, _ := filepath.Abs(configured)
		return abs
	}
	dir := canonicalPath(projectPath)
	for {
		envCandidate := filepath.Join(dir, ".infimium", ".env")
		if val := readDotenvValue(envCandidate, "INFIMIUM_DATA_DIR"); val != "" {
			if filepath.IsAbs(val) {
				return val
			}
			return filepath.Clean(filepath.Join(filepath.Dir(envCandidate), val))
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	home, _ := os.UserHomeDir()
	globalEnv := filepath.Join(home, ".infimium", ".env")
	if val := readDotenvValue(globalEnv, "INFIMIUM_DATA_DIR"); val != "" {
		if filepath.IsAbs(val) {
			return val
		}
		return filepath.Clean(filepath.Join(filepath.Dir(globalEnv), val))
	}
	return filepath.Join(home, ".infimium", "data")
}

func firstExistingFile(candidates []string) string {
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c
		}
	}
	return ""
}

func canOpenReadOnly(filePath string) bool {
	if filePath == "" {
		return false
	}
	info, err := os.Stat(filePath)
	if err != nil || info.IsDir() {
		return false
	}
	db, err := sql.Open("sqlite", filePath+"?mode=ro&_busy_timeout=1000")
	if err != nil {
		return false
	}
	defer db.Close()
	var one int
	return db.QueryRow("SELECT 1").Scan(&one) == nil
}

func firstReadableDB(candidates []string) string {
	for _, c := range candidates {
		if canOpenReadOnly(c) {
			return c
		}
	}
	return ""
}

func withReadOnlyDB[T any](filePath string, fallback T, fn func(*sql.DB) T) T {
	if filePath == "" {
		return fallback
	}
	db, err := sql.Open("sqlite", filePath+"?mode=ro&_busy_timeout=1000")
	if err != nil {
		return fallback
	}
	defer db.Close()
	_, _ = db.Exec("PRAGMA query_only = ON")
	return fn(db)
}

func tableExists(db *sql.DB, name string) bool {
	var found string
	return db.QueryRow("SELECT name FROM sqlite_master WHERE type='table' AND name=?", name).Scan(&found) == nil
}

func resolvePlaygroundPaths(projectPath string) playgroundPaths {
	rootPath, _ := filepath.Abs(projectPath)
	projectID := createProjectID(rootPath)
	dataPath := resolveProjectDataPath(rootPath)
	return playgroundPaths{
		projectPath: rootPath,
		graphDBPath: firstReadableDB([]string{
			filepath.Join(rootPath, ".infimium", "infimium.db"),
			filepath.Join(dataPath, "infimium.db"),
			filepath.Join(rootPath, "infimium.db"),
		}),
		codeDBPath: firstReadableDB([]string{
			filepath.Join(rootPath, ".infimium", "infimium_code.db"),
			filepath.Join(dataPath, "infimium_code.db"),
			filepath.Join(rootPath, "infimium_code.db"),
		}),
		vectorDB: firstReadableDB([]string{
			filepath.Join(rootPath, ".infimium", "vectors.db"),
			filepath.Join(dataPath, "vectors.db"),
			filepath.Join(rootPath, "vectors.db"),
		}),
		contextPath: firstExistingFile([]string{
			filepath.Join(rootPath, ".infimium", "context", "layer.md"),
			filepath.Join(dataPath, "context", projectID, "layer.md"),
			filepath.Join(rootPath, "context", "layer.md"),
		}),
	}
}

func projectRelativeFile(projectPath, filePath string) (string, string, bool) {
	canonProj := canonicalPath(projectPath)
	canonFile := canonicalPath(filePath)
	rel, err := filepath.Rel(canonProj, canonFile)
	if err != nil || rel == "" || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", "", false
	}
	return canonFile, filepath.ToSlash(rel), true
}

func deriveSkeleton(source string) string {
	for _, line := range strings.Split(source, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			return strings.TrimRight(strings.TrimSuffix(trimmed, "{"), " \t")
		}
	}
	return "symbol"
}

func languageFromPath(filePath string) string {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(filePath)), ".")
	switch ext {
	case "ts", "tsx":
		return "typescript"
	case "js", "jsx", "mjs", "cjs":
		return "javascript"
	case "py":
		return "python"
	case "dart":
		return "dart"
	case "go":
		return "go"
	case "rs":
		return "rust"
	case "java":
		return "java"
	default:
		return "unknown"
	}
}

func estimateTokens(v string) int {
	n := int(math.Ceil(float64(len(v)) / 4.0))
	if n < 1 {
		return 1
	}
	return n
}

func toISO(ms int64) *string {
	if ms <= 0 {
		return nil
	}
	s := time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z")
	return &s
}

func strPtr(s string) *string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return &s
}

func readAllSymbols(paths playgroundPaths) []playgroundSymbol {
	var syms []playgroundSymbol
	if paths.vectorDB != "" {
		syms = readVectorSymbols(paths.vectorDB, paths.projectPath)
	}
	if len(syms) == 0 {
		syms = readLegacySymbols(paths.graphDBPath, paths.projectPath)
	}
	seen := map[string]bool{}
	out := make([]playgroundSymbol, 0, len(syms))
	for _, s := range syms {
		key := s.FilePath + "\x00" + s.Name + "\x00" + strconv.Itoa(s.LineStart)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
	}
	return out
}

func readVectorSymbols(vectorDBPath, projectPath string) []playgroundSymbol {
	if !canOpenReadOnly(vectorDBPath) {
		return nil
	}
	return withReadOnlyDB(vectorDBPath, []playgroundSymbol(nil), func(db *sql.DB) []playgroundSymbol {
		if !tableExists(db, "vector_entries") {
			return nil
		}
		rows, err := db.Query(`SELECT id, document, metadata_json FROM vector_entries WHERE collection = 'infimium_code' ORDER BY id`)
		if err != nil {
			return nil
		}
		defer rows.Close()
		var out []playgroundSymbol
		for rows.Next() {
			var id, doc, metaRaw string
			if rows.Scan(&id, &doc, &metaRaw) != nil {
				continue
			}
			var meta map[string]any
			if json.Unmarshal([]byte(metaRaw), &meta) != nil {
				continue
			}
			fp, _ := meta["filePath"].(string)
			if fp == "" {
				continue
			}
			absFile, relFile, ok := projectRelativeFile(projectPath, fp)
			if !ok {
				continue
			}
			lineStart := 1
			if v, ok := meta["lineStart"].(float64); ok {
				lineStart = int(v)
			}
			lineEnd := lineStart
			if v, ok := meta["lineEnd"].(float64); ok {
				lineEnd = int(v)
			}
			name, _ := meta["name"].(string)
			if name == "" {
				name = "anonymous"
			}
			symType, _ := meta["type"].(string)
			if symType == "" {
				symType = "symbol"
			}
			lang, _ := meta["language"].(string)
			if lang == "" {
				lang = "unknown"
			}
			skeleton, _ := meta["signature"].(string)
			if strings.TrimSpace(skeleton) == "" {
				skeleton = deriveSkeleton(doc)
			}
			out = append(out, playgroundSymbol{
				ID:                 id,
				Name:               name,
				Type:               symType,
				Language:           lang,
				FilePath:           absFile,
				RelativePath:       relFile,
				LineStart:          lineStart,
				LineEnd:            lineEnd,
				Skeleton:           skeleton,
				FullImplementation: doc,
			})
		}
		return out
	})
}

func readLegacySymbols(graphDBPath, projectPath string) []playgroundSymbol {
	if graphDBPath == "" {
		return nil
	}
	return withReadOnlyDB(graphDBPath, []playgroundSymbol(nil), func(db *sql.DB) []playgroundSymbol {
		if !tableExists(db, "symbol_locations") {
			return nil
		}
		rows, err := db.Query(`SELECT symbol_name, file_path, line_start FROM symbol_locations ORDER BY file_path, line_start`)
		if err != nil {
			return nil
		}
		defer rows.Close()
		type rawRow struct {
			name      string
			filePath  string
			lineStart int
		}
		var all []rawRow
		for rows.Next() {
			var r rawRow
			if rows.Scan(&r.name, &r.filePath, &r.lineStart) == nil {
				all = append(all, r)
			}
		}
		fileLinesCache := map[string][]string{}
		var out []playgroundSymbol
		for i, row := range all {
			if row.filePath == "" || row.name == "" {
				continue
			}
			absFile, relFile, ok := projectRelativeFile(projectPath, row.filePath)
			if !ok {
				continue
			}
			lines, cached := fileLinesCache[absFile]
			if !cached {
				raw, err := os.ReadFile(absFile)
				if err != nil {
					continue
				}
				lines = strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
				fileLinesCache[absFile] = lines
			}
			nextLine := row.lineStart + 40
			if i+1 < len(all) && all[i+1].filePath == row.filePath {
				nextLine = all[i+1].lineStart
			}
			lineEnd := nextLine - 1
			if lineEnd > len(lines) {
				lineEnd = len(lines)
			}
			if lineEnd < row.lineStart {
				lineEnd = row.lineStart
			}
			startIdx := row.lineStart - 1
			if startIdx < 0 {
				startIdx = 0
			}
			if startIdx > len(lines) {
				startIdx = len(lines)
			}
			impl := strings.Join(lines[startIdx:lineEnd], "\n")
			out = append(out, playgroundSymbol{
				ID:                 row.filePath + ":" + row.name + ":" + strconv.Itoa(row.lineStart),
				Name:               row.name,
				Type:               "symbol",
				Language:           languageFromPath(row.filePath),
				FilePath:           absFile,
				RelativePath:       relFile,
				LineStart:          row.lineStart,
				LineEnd:            lineEnd,
				Skeleton:           deriveSkeleton(impl),
				FullImplementation: impl,
			})
		}
		return out
	})
}

func findWorkspaceManifest(projectPath string) string {
	dir := canonicalPath(projectPath)
	for {
		candidate := filepath.Join(dir, "infimium.workspace.json")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func loadManifestWorkspace(manifestPath string) *workspaceDef {
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil
	}
	var parsed struct {
		SchemaVersion int               `json:"schemaVersion"`
		WorkspaceID   string            `json:"workspaceId"`
		Name          string            `json:"name"`
		Projects      []json.RawMessage `json:"projects"`
	}
	if json.Unmarshal(raw, &parsed) != nil || len(parsed.Projects) == 0 {
		return nil
	}
	rootPath := filepath.Dir(manifestPath)
	name := parsed.Name
	if name == "" {
		name = filepath.Base(rootPath)
	}
	wsID := parsed.WorkspaceID
	if wsID == "" {
		wsID = createProjectID(rootPath)
	}
	projs := make([]workspaceProject, 0, len(parsed.Projects))
	for _, item := range parsed.Projects {
		var str string
		if json.Unmarshal(item, &str) == nil && str != "" {
			p := str
			if !filepath.IsAbs(p) {
				p = filepath.Join(rootPath, p)
			}
			cp := canonicalPath(p)
			projs = append(projs, workspaceProject{ID: filepath.Base(cp), Path: cp})
			continue
		}
		var obj struct {
			ID        string   `json:"id"`
			Name      string   `json:"name"`
			Path      string   `json:"path"`
			Role      string   `json:"role"`
			DependsOn []string `json:"dependsOn"`
		}
		if json.Unmarshal(item, &obj) != nil || obj.Path == "" {
			continue
		}
		p := obj.Path
		if !filepath.IsAbs(p) {
			p = filepath.Join(rootPath, p)
		}
		cp := canonicalPath(p)
		id := obj.ID
		if id == "" {
			id = obj.Name
		}
		if id == "" {
			id = filepath.Base(cp)
		}
		projs = append(projs, workspaceProject{
			ID:        id,
			Path:      cp,
			Role:      strPtr(obj.Role),
			DependsOn: obj.DependsOn,
		})
	}
	if len(projs) == 0 {
		return nil
	}
	return &workspaceDef{
		SchemaVersion: 1,
		WorkspaceID:   wsID,
		Name:          name,
		ManifestPath:  manifestPath,
		RootPath:      rootPath,
		Projects:      projs,
	}
}

func findWorkspaceProject(ws *workspaceDef, targetPath string) *workspaceProject {
	if ws == nil {
		return nil
	}
	canon := canonicalPath(targetPath)
	for i := range ws.Projects {
		if canonicalPath(ws.Projects[i].Path) == canon {
			return &ws.Projects[i]
		}
	}
	return nil
}

func readRegisteredWorkspacesFromDB(db *sql.DB) []*workspaceDef {
	if !tableExists(db, "workspaces") || !tableExists(db, "workspace_projects") {
		return nil
	}
	wsRows, err := db.Query(`SELECT workspace_id, name, manifest_path FROM workspaces ORDER BY updated_at DESC, name`)
	if err != nil {
		return nil
	}
	type wsRow struct{ id, name, manifest string }
	var wsList []wsRow
	for wsRows.Next() {
		var r wsRow
		if wsRows.Scan(&r.id, &r.name, &r.manifest) == nil && r.id != "" && r.name != "" && r.manifest != "" {
			wsList = append(wsList, r)
		}
	}
	_ = wsRows.Close()

	projRows, err := db.Query(`SELECT workspace_id, project_id, project_path, role FROM workspace_projects ORDER BY workspace_id, project_id`)
	if err != nil {
		return nil
	}
	type projRow struct {
		wsID, id, path string
		role           sql.NullString
	}
	var allProjs []projRow
	for projRows.Next() {
		var r projRow
		if projRows.Scan(&r.wsID, &r.id, &r.path, &r.role) == nil {
			allProjs = append(allProjs, r)
		}
	}
	_ = projRows.Close()

	dependsOn := map[string][]string{}
	if tableExists(db, "workspace_relationships") {
		if relRows, err := db.Query(`SELECT workspace_id, source_project_id, target_project_id FROM workspace_relationships WHERE relationship_type = 'depends_on' ORDER BY workspace_id, source_project_id, target_project_id`); err == nil {
			for relRows.Next() {
				var wid, src, dst string
				if relRows.Scan(&wid, &src, &dst) == nil && wid != "" && src != "" && dst != "" {
					key := wid + "\x00" + src
					dependsOn[key] = append(dependsOn[key], dst)
				}
			}
			_ = relRows.Close()
		}
	}

	var out []*workspaceDef
	for _, r := range wsList {
		var projs []workspaceProject
		for _, p := range allProjs {
			if p.wsID != r.id || p.id == "" || p.path == "" {
				continue
			}
			var rolePtr *string
			if p.role.Valid {
				rolePtr = strPtr(p.role.String)
			}
			projs = append(projs, workspaceProject{
				ID:        p.id,
				Path:      canonicalPath(p.path),
				Role:      rolePtr,
				DependsOn: dependsOn[r.id+"\x00"+p.id],
			})
		}
		if len(projs) == 0 {
			continue
		}
		out = append(out, &workspaceDef{
			SchemaVersion: 1,
			WorkspaceID:   r.id,
			Name:          r.name,
			ManifestPath:  r.manifest,
			RootPath:      filepath.Dir(r.manifest),
			Projects:      projs,
		})
	}
	return out
}

func readAvailableWorkspaces(projectPath string) []*workspaceDef {
	byID := map[string]*workspaceDef{}
	configuredDataDir := strings.TrimSpace(os.Getenv("INFIMIUM_DATA_DIR"))
	candidates := []string{
		resolvePlaygroundPaths(projectPath).graphDBPath,
		filepath.Join(resolveProjectDataPath(projectPath), "infimium.db"),
	}
	if configuredDataDir == "" {
		home, _ := os.UserHomeDir()
		candidates = append(candidates, filepath.Join(home, ".infimium", "data", "infimium.db"))
	}
	seenDB := map[string]bool{}
	for _, dbPath := range candidates {
		if dbPath == "" || seenDB[dbPath] || !canOpenReadOnly(dbPath) {
			continue
		}
		seenDB[dbPath] = true
		loaded := withReadOnlyDB(dbPath, []*workspaceDef(nil), readRegisteredWorkspacesFromDB)
		for _, ws := range loaded {
			byID[ws.WorkspaceID] = ws
		}
	}
	if manifestPath := findWorkspaceManifest(projectPath); manifestPath != "" {
		if ws := loadManifestWorkspace(manifestPath); ws != nil {
			byID[ws.WorkspaceID] = ws
		}
	}
	out := make([]*workspaceDef, 0, len(byID))
	for _, ws := range byID {
		out = append(out, ws)
	}
	sort.Slice(out, func(i, j int) bool {
		li := 1
		if findWorkspaceProject(out[i], projectPath) != nil {
			li = 0
		}
		rj := 1
		if findWorkspaceProject(out[j], projectPath) != nil {
			rj = 0
		}
		if li != rj {
			return li < rj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func readWatchedProjectPaths(graphDBPath, currentPath string) []string {
	canonCurrent := canonicalPath(currentPath)
	if graphDBPath == "" {
		return []string{canonCurrent}
	}
	rawPaths := withReadOnlyDB(graphDBPath, []string(nil), func(db *sql.DB) []string {
		tables := []string{}
		for _, t := range []string{"project_changes", "project_state", "context_snapshots", "project_overviews", "active_project"} {
			if tableExists(db, t) {
				tables = append(tables, "SELECT project_path FROM "+t)
			}
		}
		if len(tables) == 0 {
			return nil
		}
		rows, err := db.Query("SELECT DISTINCT project_path FROM (" + strings.Join(tables, " UNION ") + ")")
		if err != nil {
			return nil
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var p sql.NullString
			if rows.Scan(&p) == nil && p.Valid && strings.TrimSpace(p.String) != "" {
				out = append(out, p.String)
			}
		}
		return out
	})

	seen := map[string]bool{}
	out := []string{}
	for _, raw := range append([]string{currentPath}, rawPaths...) {
		if raw == "" {
			continue
		}
		cp := canonicalPath(raw)
		if info, err := os.Stat(cp); err != nil || !info.IsDir() {
			continue
		}
		if !seen[cp] {
			seen[cp] = true
			out = append(out, cp)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i] == canonCurrent {
			return true
		}
		if out[j] == canonCurrent {
			return false
		}
		bi, bj := filepath.Base(out[i]), filepath.Base(out[j])
		if bi != bj {
			return bi < bj
		}
		return out[i] < out[j]
	})
	return out
}

// ReadPlaygroundScope returns workspace/project scope information.
func ReadPlaygroundScope(projectPath string) PlaygroundScope {
	resolvedPath := canonicalPath(projectPath)
	workspaces := readAvailableWorkspaces(resolvedPath)
	var activeWS *workspaceDef
	for _, ws := range workspaces {
		if findWorkspaceProject(ws, resolvedPath) != nil || canonicalPath(ws.RootPath) == resolvedPath {
			activeWS = ws
			break
		}
	}
	if activeWS == nil {
		paths := resolvePlaygroundPaths(resolvedPath)
		watched := readWatchedProjectPaths(paths.graphDBPath, resolvedPath)
		projects := make([]ScopeProject, 0, len(watched))
		for _, p := range watched {
			role := "watched"
			if p == resolvedPath {
				role = "active"
			}
			projects = append(projects, ScopeProject{
				ID:     createProjectID(p),
				Name:   filepath.Base(p),
				Path:   p,
				Role:   &role,
				Active: p == resolvedPath,
			})
		}
		mode := "single-project"
		if len(projects) > 1 {
			mode = "watched-projects"
		}
		wsViews := make([]ScopeWorkspace, 0, len(workspaces))
		for _, cand := range workspaces {
			ps := make([]ScopeProject, 0, len(cand.Projects))
			for _, p := range cand.Projects {
				ps = append(ps, ScopeProject{ID: p.ID, Name: p.ID, Path: p.Path, Role: p.Role, Active: false})
			}
			wsViews = append(wsViews, ScopeWorkspace{ID: cand.WorkspaceID, Name: cand.Name, Active: false, Projects: ps})
		}
		return PlaygroundScope{
			Mode:              mode,
			ActiveWorkspaceID: nil,
			WorkspaceName:     nil,
			ActiveProjectPath: resolvedPath,
			Workspaces:        wsViews,
			Projects:          projects,
		}
	}

	activeProj := findWorkspaceProject(activeWS, resolvedPath)
	if activeProj == nil {
		for i := range activeWS.Projects {
			if activeWS.Projects[i].Role != nil && *activeWS.Projects[i].Role == "active" {
				activeProj = &activeWS.Projects[i]
				break
			}
		}
	}
	if activeProj == nil && len(activeWS.Projects) > 0 {
		activeProj = &activeWS.Projects[0]
	}
	activeProjPath := resolvedPath
	if activeProj != nil {
		activeProjPath = activeProj.Path
	}

	projects := make([]ScopeProject, 0, len(activeWS.Projects))
	for _, p := range activeWS.Projects {
		projects = append(projects, ScopeProject{
			ID:     p.ID,
			Name:   p.ID,
			Path:   p.Path,
			Role:   p.Role,
			Active: p.Path == activeProjPath,
		})
	}
	wsViews := make([]ScopeWorkspace, 0, len(workspaces))
	for _, cand := range workspaces {
		isActiveWS := cand.WorkspaceID == activeWS.WorkspaceID
		ps := make([]ScopeProject, 0, len(cand.Projects))
		for _, p := range cand.Projects {
			ps = append(ps, ScopeProject{
				ID:     p.ID,
				Name:   p.ID,
				Path:   p.Path,
				Role:   p.Role,
				Active: isActiveWS && p.Path == activeProjPath,
			})
		}
		wsViews = append(wsViews, ScopeWorkspace{
			ID:       cand.WorkspaceID,
			Name:     cand.Name,
			Active:   isActiveWS,
			Projects: ps,
		})
	}
	wsID := activeWS.WorkspaceID
	wsName := activeWS.Name
	return PlaygroundScope{
		Mode:              "workspace",
		ActiveWorkspaceID: &wsID,
		WorkspaceName:     &wsName,
		ActiveProjectPath: activeProjPath,
		Workspaces:        wsViews,
		Projects:          projects,
	}
}

func resolveScopedProjects(projectPath, scope string) []ScopeProject {
	info := ReadPlaygroundScope(projectPath)
	if scope == "workspace" && info.Mode == "workspace" {
		return info.Projects
	}
	for _, p := range info.Projects {
		if p.Active {
			return []ScopeProject{p}
		}
	}
	if len(info.Projects) > 0 {
		return []ScopeProject{info.Projects[0]}
	}
	return nil
}

// ReadPlaygroundHealth checks Ollama and SQLite index availability.
func ReadPlaygroundHealth(ctx context.Context, projectPath string) map[string]any {
	paths := resolvePlaygroundPaths(projectPath)
	ollamaHost := strings.TrimSpace(os.Getenv("OLLAMA_HOST"))
	if ollamaHost == "" {
		ollamaHost = "http://localhost:11434"
	}
	ollamaOK := canFetch(ctx, strings.TrimRight(ollamaHost, "/")+"/api/tags")
	sqliteOK := canOpenReadOnly(paths.graphDBPath) || canOpenReadOnly(paths.codeDBPath) || canOpenReadOnly(paths.vectorDB)
	mcpOK := sqliteOK && (paths.contextPath != "" || len(readAllSymbols(paths)) > 0)
	return map[string]any{
		"ollama":           ollamaOK,
		"mcp":              mcpOK,
		"chromadb":         false,
		"chromadbRequired": false,
		"sqlite":           sqliteOK,
		"vectorStore":      "embedded-sqlite",
	}
}

func canFetch(ctx context.Context, url string) bool {
	cctx, cancel := context.WithTimeout(ctx, 900*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

func readContextSnapshot(paths playgroundPaths) map[string]any {
	if paths.contextPath != "" {
		raw, err := os.ReadFile(paths.contextPath)
		if err == nil {
			var out map[string]any
			if yaml.Unmarshal(raw, &out) == nil {
				return out
			}
		}
		return nil
	}
	if paths.graphDBPath == "" {
		return nil
	}
	return withReadOnlyDB(paths.graphDBPath, map[string]any(nil), func(db *sql.DB) map[string]any {
		if !tableExists(db, "context_snapshots") {
			return nil
		}
		rows, err := db.Query(`SELECT project_path, snapshot_json FROM context_snapshots ORDER BY updated_at DESC`)
		if err != nil {
			return nil
		}
		defer rows.Close()
		target := canonicalPath(paths.projectPath)
		for rows.Next() {
			var pp, snap string
			if rows.Scan(&pp, &snap) == nil && canonicalPath(pp) == target {
				var out map[string]any
				if yaml.Unmarshal([]byte(snap), &out) == nil {
					return out
				}
				return nil
			}
		}
		return nil
	})
}

// ReadPlaygroundPulse returns working tree, current task, recent memory, and live index stats.
func ReadPlaygroundPulse(projectPath string) map[string]any {
	paths := resolvePlaygroundPaths(projectPath)
	snapshot := readContextSnapshot(paths)
	dynamicState, _ := snapshot["dynamicState"].(map[string]any)
	activeExecution, _ := snapshot["activeExecution"].(map[string]any)
	workingTree, _ := dynamicState["workingTree"].(map[string]any)
	if workingTree == nil {
		workingTree, _ = snapshot["workingTree"].(map[string]any)
	}
	changedFiles := readChangedFiles(workingTree["changedFiles"])
	totalChanged := len(changedFiles)
	if v, ok := asFloat(workingTree["totalChangedFiles"]); ok {
		totalChanged = int(v)
	}
	dirty := totalChanged > 0
	if b, ok := workingTree["dirty"].(bool); ok {
		dirty = b
	}
	summary, _ := workingTree["summary"].(string)
	if strings.TrimSpace(summary) == "" {
		if totalChanged == 0 {
			summary = "Working tree is clean"
		} else if totalChanged == 1 {
			summary = "1 changed file"
		} else {
			summary = strconv.Itoa(totalChanged) + " changed files"
		}
	}

	var fallbackIdx map[string]any
	if dynamicState != nil && dynamicState["indexHealth"] != nil {
		fallbackIdx = readIndexRecord(dynamicState["indexHealth"])
	} else if snapshot != nil {
		fallbackIdx = readIndexRecord(snapshot["index"])
	}

	var currentTask any
	if s, _ := activeExecution["currentTask"].(string); strings.TrimSpace(s) != "" {
		currentTask = s
	} else if s, _ := snapshot["currentTask"].(string); strings.TrimSpace(s) != "" {
		currentTask = s
	}

	var memSrc any
	if activeExecution != nil && activeExecution["activeScratchpad"] != nil {
		memSrc = activeExecution["activeScratchpad"]
	} else if snapshot != nil {
		memSrc = snapshot["recentMemory"]
	}

	var ctxPath any
	if paths.contextPath != "" {
		ctxPath = paths.contextPath
	}

	return map[string]any{
		"projectPath":  paths.projectPath,
		"contextPath":  ctxPath,
		"currentTask":  currentTask,
		"recentMemory": readMemoryList(memSrc),
		"workingTree": map[string]any{
			"dirty":             dirty,
			"totalChangedFiles": totalChanged,
			"summary":           summary,
			"changedFiles":      changedFiles,
		},
		"index": readLiveIndex(paths, fallbackIdx),
	}
}

func readIndexRecord(v any) map[string]any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	num := func(k string) int {
		if f, ok := asFloat(m[k]); ok {
			return int(f)
		}
		return 0
	}
	var last any
	if s, ok := m["lastIndexedAt"].(string); ok && strings.TrimSpace(s) != "" {
		last = s
	}
	return map[string]any{
		"codeSymbols":           num("codeSymbols"),
		"codeFiles":             num("codeFiles"),
		"docsFiles":             num("docsFiles"),
		"docsChunks":            num("docsChunks"),
		"depGraphRelationships": num("depGraphRelationships"),
		"lastIndexedAt":         last,
	}
}

func readLiveIndex(paths playgroundPaths, fallback map[string]any) map[string]any {
	symbols := readAllSymbols(paths)
	hasIndexDB := paths.graphDBPath != "" || paths.codeDBPath != "" || paths.vectorDB != ""
	if !hasIndexDB && len(symbols) == 0 {
		return fallback
	}
	fileSet := map[string]bool{}
	for _, s := range symbols {
		fileSet[s.FilePath] = true
	}
	var relCount *int
	if paths.graphDBPath != "" {
		relCount = withReadOnlyDB(paths.graphDBPath, (*int)(nil), func(db *sql.DB) *int {
			if !tableExists(db, "file_imports") {
				return nil
			}
			rows, err := db.Query("SELECT source_file FROM file_imports")
			if err != nil {
				return nil
			}
			defer rows.Close()
			count := 0
			for rows.Next() {
				var sf string
				if rows.Scan(&sf) == nil {
					if _, _, ok := projectRelativeFile(paths.projectPath, sf); ok {
						count++
					}
				}
			}
			return &count
		})
	}
	var latestIndexedAt *int64
	if paths.codeDBPath != "" {
		latestIndexedAt = withReadOnlyDB(paths.codeDBPath, (*int64)(nil), func(db *sql.DB) *int64 {
			if !tableExists(db, "indexed_code_files") {
				return nil
			}
			rows, err := db.Query("SELECT file_path, indexed_at FROM indexed_code_files")
			if err != nil {
				return nil
			}
			defer rows.Close()
			var latest *int64
			for rows.Next() {
				var fp string
				var ts int64
				if rows.Scan(&fp, &ts) == nil {
					if _, _, ok := projectRelativeFile(paths.projectPath, fp); ok {
						if latest == nil || ts > *latest {
							v := ts
							latest = &v
						}
					}
				}
			}
			return latest
		})
	}

	fbNum := func(k string) int {
		if fallback == nil {
			return 0
		}
		if f, ok := asFloat(fallback[k]); ok {
			return int(f)
		}
		return 0
	}
	codeSymbols := len(symbols)
	if codeSymbols == 0 {
		codeSymbols = fbNum("codeSymbols")
	}
	codeFiles := len(fileSet)
	if codeFiles == 0 {
		codeFiles = fbNum("codeFiles")
	}
	depRels := fbNum("depGraphRelationships")
	if relCount != nil {
		depRels = *relCount
	}
	var lastAt any
	if latestIndexedAt != nil {
		lastAt = toISO(*latestIndexedAt)
	} else if fallback != nil {
		lastAt = fallback["lastIndexedAt"]
	}
	return map[string]any{
		"codeSymbols":           codeSymbols,
		"codeFiles":             codeFiles,
		"docsFiles":             fbNum("docsFiles"),
		"docsChunks":            fbNum("docsChunks"),
		"depGraphRelationships": depRels,
		"lastIndexedAt":         lastAt,
	}
}

func readMemoryList(v any) []map[string]any {
	arr, ok := v.([]any)
	if !ok {
		return []map[string]any{}
	}
	out := []map[string]any{}
	for _, entry := range arr {
		rec, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		summary, _ := rec["summary"].(string)
		if strings.TrimSpace(summary) == "" {
			continue
		}
		typ, _ := rec["type"].(string)
		if strings.TrimSpace(typ) == "" {
			typ = "note"
		}
		var created any
		if s, ok := rec["createdAt"].(string); ok && strings.TrimSpace(s) != "" {
			created = s
		}
		out = append(out, map[string]any{
			"type":      typ,
			"summary":   summary,
			"createdAt": created,
		})
	}
	return out
}

func readChangedFiles(v any) []map[string]any {
	arr, ok := v.([]any)
	if !ok {
		return []map[string]any{}
	}
	out := []map[string]any{}
	for _, entry := range arr {
		if len(out) >= 10 {
			break
		}
		rec, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		p, _ := rec["path"].(string)
		if strings.TrimSpace(p) == "" {
			continue
		}
		st, _ := rec["status"].(string)
		if strings.TrimSpace(st) == "" {
			st = "?"
		}
		out = append(out, map[string]any{"path": p, "status": st})
	}
	return out
}

// ReadPlaygroundMemory reads active session, scratchpad, milestones, and ledger from infimium.db.
func ReadPlaygroundMemory(projectPath string) map[string]any {
	paths := resolvePlaygroundPaths(projectPath)
	empty := map[string]any{
		"projectPath":      paths.projectPath,
		"activeSession":    nil,
		"scratchpad":       []any{},
		"recentMilestones": []any{},
		"ledger":           []any{},
	}
	if paths.graphDBPath == "" || !canOpenReadOnly(paths.graphDBPath) {
		return empty
	}
	return withReadOnlyDB(paths.graphDBPath, empty, func(db *sql.DB) map[string]any {
		if !tableExists(db, "memory_sessions") {
			return empty
		}
		var sessionID, task sql.NullString
		var startedAt sql.NullInt64
		_ = db.QueryRow(`SELECT id, task, started_at FROM memory_sessions WHERE project_path = ? AND status = 'active' ORDER BY started_at DESC LIMIT 1`, paths.projectPath).Scan(&sessionID, &task, &startedAt)

		scratchpad := []map[string]any{}
		var activeSession any
		if sessionID.Valid && strings.TrimSpace(sessionID.String) != "" {
			eventCount := 0
			if tableExists(db, "memory_scratchpad") {
				_ = db.QueryRow(`SELECT COUNT(*) FROM memory_scratchpad WHERE session_id = ? AND compacted_at IS NULL`, sessionID.String).Scan(&eventCount)
				if rows, err := db.Query(`SELECT event_type, summary, created_at FROM memory_scratchpad WHERE session_id = ? AND compacted_at IS NULL ORDER BY created_at DESC, id DESC LIMIT 5`, sessionID.String); err == nil {
					for rows.Next() {
						var evType, sum sql.NullString
						var ts sql.NullInt64
						if rows.Scan(&evType, &sum, &ts) == nil {
							t := "note"
							if evType.Valid && strings.TrimSpace(evType.String) != "" {
								t = evType.String
							}
							s := "(no summary)"
							if sum.Valid && strings.TrimSpace(sum.String) != "" {
								s = sum.String
							}
							scratchpad = append(scratchpad, map[string]any{
								"type":      t,
								"summary":   s,
								"createdAt": toISO(ts.Int64),
							})
						}
					}
					_ = rows.Close()
				}
			}
			var taskVal any
			if task.Valid && strings.TrimSpace(task.String) != "" {
				taskVal = task.String
			}
			activeSession = map[string]any{
				"id":         sessionID.String,
				"task":       taskVal,
				"startedAt":  toISO(startedAt.Int64),
				"eventCount": eventCount,
			}
		}

		milestones := []map[string]any{}
		if tableExists(db, "memory_archive") {
			if rows, err := db.Query(`SELECT milestone, summary, completed_at FROM memory_archive WHERE project_path = ? ORDER BY completed_at DESC, id DESC LIMIT 3`, paths.projectPath); err == nil {
				for rows.Next() {
					var ms, sum sql.NullString
					var ts sql.NullInt64
					if rows.Scan(&ms, &sum, &ts) == nil {
						m := "Completed task"
						if ms.Valid && strings.TrimSpace(ms.String) != "" {
							m = ms.String
						}
						milestones = append(milestones, map[string]any{
							"milestone":   m,
							"summary":     sum.String,
							"completedAt": toISO(ts.Int64),
						})
					}
				}
				_ = rows.Close()
			}
		}

		ledger := []map[string]any{}
		if tableExists(db, "memory_ledger") {
			if rows, err := db.Query(`SELECT category, memory_key, value, updated_at FROM memory_ledger WHERE project_path = ? AND status = 'active' ORDER BY updated_at DESC, id DESC LIMIT 8`, paths.projectPath); err == nil {
				for rows.Next() {
					var cat, key, val sql.NullString
					var ts sql.NullInt64
					if rows.Scan(&cat, &key, &val, &ts) == nil {
						c := "rule"
						if cat.Valid && strings.TrimSpace(cat.String) != "" {
							c = cat.String
						}
						k := "memory"
						if key.Valid && strings.TrimSpace(key.String) != "" {
							k = key.String
						}
						ledger = append(ledger, map[string]any{
							"category":  c,
							"key":       k,
							"value":     val.String,
							"updatedAt": toISO(ts.Int64),
						})
					}
				}
				_ = rows.Close()
			}
		}

		return map[string]any{
			"projectPath":      paths.projectPath,
			"activeSession":    activeSession,
			"scratchpad":       scratchpad,
			"recentMilestones": milestones,
			"ledger":           ledger,
		}
	})
}

// ReadPlaygroundWorkspace returns either the federated workspace graph or the single-project file import graph.
func ReadPlaygroundWorkspace(projectPath string) map[string]any {
	paths := resolvePlaygroundPaths(projectPath)
	canon := canonicalPath(paths.projectPath)
	var ws *workspaceDef
	if mp := findWorkspaceManifest(canon); mp != "" {
		cand := loadManifestWorkspace(mp)
		if cand != nil && (findWorkspaceProject(cand, canon) != nil || canonicalPath(cand.RootPath) == canon) {
			ws = cand
		}
	}
	if ws == nil {
		for _, cand := range readAvailableWorkspaces(canon) {
			if findWorkspaceProject(cand, canon) != nil {
				ws = cand
				break
			}
		}
	}
	if ws != nil {
		return readFederatedWorkspace(ws, paths.graphDBPath)
	}
	return readFileGraph(paths.projectPath, paths.graphDBPath)
}

func readFederatedWorkspace(ws *workspaceDef, graphDBPath string) map[string]any {
	wsNodeID := "workspace:" + ws.WorkspaceID
	nodes := []map[string]any{{
		"id":    wsNodeID,
		"label": ws.Name,
		"type":  "workspace",
		"role":  nil,
	}}
	edges := []map[string]any{}
	for _, p := range ws.Projects {
		nodes = append(nodes, map[string]any{
			"id":    p.ID,
			"label": p.ID,
			"type":  "project",
			"role":  p.Role,
		})
		edges = append(edges, map[string]any{
			"source": wsNodeID,
			"target": p.ID,
			"type":   "contains",
			"weight": 1,
		})
		for _, target := range p.DependsOn {
			edges = append(edges, map[string]any{
				"source": p.ID,
				"target": target,
				"type":   "depends_on",
				"weight": 1,
			})
		}
	}
	if graphDBPath != "" {
		withReadOnlyDB(graphDBPath, false, func(db *sql.DB) bool {
			if !tableExists(db, "workspace_relationships") {
				return false
			}
			rows, err := db.Query(`SELECT source_project_id, target_project_id, relationship_type, weight FROM workspace_relationships WHERE workspace_id = ?`, ws.WorkspaceID)
			if err != nil {
				return false
			}
			defer rows.Close()
			for rows.Next() {
				var src, dst, relType sql.NullString
				var weight sql.NullFloat64
				if rows.Scan(&src, &dst, &relType, &weight) == nil && src.String != "" && dst.String != "" {
					rt := "imports"
					if relType.Valid && strings.TrimSpace(relType.String) != "" {
						rt = relType.String
					}
					w := 1.0
					if weight.Valid {
						w = weight.Float64
					}
					edges = append(edges, map[string]any{
						"source": src.String,
						"target": dst.String,
						"type":   rt,
						"weight": w,
					})
				}
			}
			return true
		})
	}
	return map[string]any{
		"name":  ws.Name,
		"nodes": nodes,
		"edges": uniqueEdges(edges),
	}
}

func readFileGraph(projectPath, graphDBPath string) map[string]any {
	rootID := "project:" + projectPath
	nodes := []map[string]any{{
		"id":    rootID,
		"label": filepath.Base(projectPath),
		"type":  "project",
		"role":  "active",
	}}
	edges := []map[string]any{}
	if graphDBPath != "" {
		withReadOnlyDB(graphDBPath, false, func(db *sql.DB) bool {
			if !tableExists(db, "file_imports") {
				return false
			}
			rows, err := db.Query(`SELECT source_file, imported_file FROM file_imports ORDER BY source_file`)
			if err != nil {
				return false
			}
			defer rows.Close()
			seen := map[string]bool{rootID: true}
			for rows.Next() {
				if len(edges) >= 80 {
					break
				}
				var srcRaw, dstRaw string
				if rows.Scan(&srcRaw, &dstRaw) != nil || srcRaw == "" || dstRaw == "" {
					continue
				}
				srcAbs, srcRel, ok1 := projectRelativeFile(projectPath, srcRaw)
				dstAbs, dstRel, ok2 := projectRelativeFile(projectPath, dstRaw)
				if !ok1 || !ok2 {
					continue
				}
				for _, pair := range [][2]string{{srcAbs, srcRel}, {dstAbs, dstRel}} {
					if seen[pair[0]] {
						continue
					}
					seen[pair[0]] = true
					label := pair[1]
					if label == "" {
						label = filepath.Base(pair[0])
					}
					nodes = append(nodes, map[string]any{
						"id":    pair[0],
						"label": label,
						"type":  "file",
						"role":  nil,
					})
					edges = append(edges, map[string]any{
						"source": rootID,
						"target": pair[0],
						"type":   "contains",
						"weight": 1,
					})
				}
				edges = append(edges, map[string]any{
					"source": srcAbs,
					"target": dstAbs,
					"type":   "imports",
					"weight": 1,
				})
			}
			return true
		})
	}
	return map[string]any{
		"name":  filepath.Base(projectPath),
		"nodes": nodes,
		"edges": edges,
	}
}

func uniqueEdges(edges []map[string]any) []map[string]any {
	seen := map[string]bool{}
	out := make([]map[string]any, 0, len(edges))
	for _, e := range edges {
		s, _ := e["source"].(string)
		t, _ := e["target"].(string)
		ty, _ := e["type"].(string)
		key := s + "\x00" + t + "\x00" + ty
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, e)
	}
	return out
}

// ReadPlaygroundSymbols returns paginated, query-filtered symbols for the scoped project(s).
func ReadPlaygroundSymbols(projectPath string, page, limit int, query, scope string) map[string]any {
	scoped := resolveScopedProjects(projectPath, scope)
	all := []playgroundSymbol{}
	for _, proj := range scoped {
		syms := readAllSymbols(resolvePlaygroundPaths(proj.Path))
		for _, s := range syms {
			s.ID = proj.ID + ":" + s.ID
			s.ProjectID = proj.ID
			s.ProjectName = proj.Name
			s.ProjectPath = proj.Path
			all = append(all, s)
		}
	}
	normQuery := strings.ToLower(strings.TrimSpace(query))
	filtered := all
	if normQuery != "" {
		filtered = []playgroundSymbol{}
		for _, s := range all {
			hay := strings.ToLower(s.ProjectID + " " + s.ProjectName + " " + s.Name + " " + s.Type + " " + s.Language + " " + s.RelativePath)
			if strings.Contains(hay, normQuery) {
				filtered = append(filtered, s)
			}
		}
	}
	if page < 1 {
		page = 1
	}
	if limit < 1 {
		limit = 25
	}
	if limit > 100 {
		limit = 100
	}
	start := (page - 1) * limit
	end := start + limit
	if start > len(filtered) {
		start = len(filtered)
	}
	if end > len(filtered) {
		end = len(filtered)
	}
	items := filtered[start:end]
	if items == nil {
		items = []playgroundSymbol{}
	}
	return map[string]any{
		"page":  page,
		"limit": limit,
		"total": len(filtered),
		"items": items,
	}
}

// ReadPlaygroundMetrics computes AST-first vs full-text token savings metrics.
func ReadPlaygroundMetrics(projectPath string) map[string]any {
	paths := resolvePlaygroundPaths(projectPath)
	all := readAllSymbols(paths)
	if len(all) == 0 {
		pulse := ReadPlaygroundPulse(projectPath)
		indexedCount := 0
		if idx, ok := pulse["index"].(map[string]any); ok {
			if c, ok := asFloat(idx["codeSymbols"]); ok {
				indexedCount = int(c)
			}
		}
		return buildMetrics(indexedCount, 0, 0)
	}
	var skelTotal, fullTotal int
	for _, s := range all {
		skelTotal += estimateTokens(s.Skeleton)
		fullTotal += estimateTokens(s.FullImplementation)
	}
	avgSkel := int(math.Round(float64(skelTotal) / float64(len(all))))
	if avgSkel < 1 {
		avgSkel = 1
	}
	avgFull := int(math.Round(float64(fullTotal) / float64(len(all))))
	if avgFull < 1 {
		avgFull = 1
	}
	return buildMetrics(len(all), avgSkel, avgFull)
}

func buildMetrics(symbolCount, obsSkel, obsFull int) map[string]any {
	hasUseful := obsFull > obsSkel
	projSkel := 0
	projFull := 0
	if hasUseful {
		projSkel = obsSkel
		projFull = obsFull
	} else if symbolCount > 0 {
		projSkel = 8
		projFull = 1460
	}
	astFirst := symbolCount * projSkel
	fullText := symbolCount * projFull
	saved := fullText - astFirst
	if saved < 0 {
		saved = 0
	}
	rate := 3.0
	if raw := strings.TrimSpace(os.Getenv("INFIMIUM_USD_PER_MILLION_INPUT_TOKENS")); raw != "" {
		if parsed, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) && parsed >= 0 {
			rate = parsed
		}
	}
	savingsPct := 0.0
	if fullText > 0 {
		savingsPct = math.Round((float64(saved)/float64(fullText))*1000.0) / 10.0
	}
	usdSaved := math.Round((float64(saved)/1_000_000.0)*rate*1_000_000.0) / 1_000_000.0
	return map[string]any{
		"symbolCount":                   symbolCount,
		"averageSkeletonTokens":         projSkel,
		"averageFullTextTokens":         projFull,
		"observedAverageSkeletonTokens": obsSkel,
		"observedAverageFullTextTokens": obsFull,
		"astFirstTokens":                astFirst,
		"fullTextTokens":                fullText,
		"totalTokensSaved":              saved,
		"savingsPercent":                savingsPct,
		"usdPerMillionInputTokens":      rate,
		"estimatedUsdSaved":             usdSaved,
	}
}

// ReadPlaygroundLogs reads recent project_changes logs or falls back to context memory items.
func ReadPlaygroundLogs(projectPath string, limit int, scope string) map[string]any {
	if limit < 1 {
		limit = 60
	}
	if limit > 200 {
		limit = 200
	}
	type logItem struct {
		ID          string  `json:"id"`
		Type        string  `json:"type"`
		Message     string  `json:"message"`
		Details     *string `json:"details"`
		CreatedAt   *string `json:"createdAt"`
		ProjectID   string  `json:"projectId"`
		ProjectName string  `json:"projectName"`
		ProjectPath string  `json:"projectPath"`
		ts          int64
	}
	var all []logItem
	for _, proj := range resolveScopedProjects(projectPath, scope) {
		paths := resolvePlaygroundPaths(proj.Path)
		var items []logItem
		if paths.graphDBPath != "" {
			target := canonicalPath(paths.projectPath)
			items = withReadOnlyDB(paths.graphDBPath, []logItem(nil), func(db *sql.DB) []logItem {
				if !tableExists(db, "project_changes") {
					return nil
				}
				rows, err := db.Query(`SELECT rowid, project_path, event_type, summary, details, created_at FROM project_changes ORDER BY COALESCE(created_at, 0) DESC, rowid DESC`)
				if err != nil {
					return nil
				}
				defer rows.Close()
				var out []logItem
				for rows.Next() {
					var rowid int64
					var pp, evType, sum, det sql.NullString
					var ts sql.NullInt64
					if rows.Scan(&rowid, &pp, &evType, &sum, &det, &ts) != nil {
						continue
					}
					if !pp.Valid || canonicalPath(pp.String) != target {
						continue
					}
					if !sum.Valid || strings.TrimSpace(sum.String) == "" {
						continue
					}
					t := "event"
					if evType.Valid && strings.TrimSpace(evType.String) != "" {
						t = evType.String
					}
					var detPtr *string
					if det.Valid && strings.TrimSpace(det.String) != "" {
						s := det.String
						detPtr = &s
					}
					var createdPtr *string
					var tsVal int64
					if ts.Valid {
						createdPtr = toISO(ts.Int64)
						tsVal = ts.Int64
					}
					out = append(out, logItem{
						ID:          "sqlite:" + proj.ID + ":" + strconv.FormatInt(rowid, 10),
						Type:        t,
						Message:     sum.String,
						Details:     detPtr,
						CreatedAt:   createdPtr,
						ProjectID:   proj.ID,
						ProjectName: proj.Name,
						ProjectPath: proj.Path,
						ts:          tsVal,
					})
					if len(out) >= limit {
						break
					}
				}
				return out
			})
		}
		if len(items) == 0 {
			pulse := ReadPlaygroundPulse(paths.projectPath)
			if mems, ok := pulse["recentMemory"].([]map[string]any); ok {
				for idx, mem := range mems {
					if idx >= limit {
						break
					}
					msg, _ := mem["summary"].(string)
					typ, _ := mem["type"].(string)
					var createdPtr *string
					var tsVal int64
					createdKey := "unknown"
					if s, ok := mem["createdAt"].(string); ok && s != "" {
						createdKey = s
						sc := s
						createdPtr = &sc
						if t, err := time.Parse(time.RFC3339, s); err == nil {
							tsVal = t.UnixMilli()
						}
					}
					items = append(items, logItem{
						ID:          "context:" + proj.ID + ":" + strconv.Itoa(idx) + ":" + createdKey,
						Type:        typ,
						Message:     msg,
						Details:     nil,
						CreatedAt:   createdPtr,
						ProjectID:   proj.ID,
						ProjectName: proj.Name,
						ProjectPath: proj.Path,
						ts:          tsVal,
					})
				}
			}
		}
		all = append(all, items...)
	}

	sort.SliceStable(all, func(i, j int) bool {
		return all[i].ts > all[j].ts
	})
	if len(all) > limit {
		all = all[:limit]
	}
	for i, j := 0, len(all)-1; i < j; i, j = i+1, j-1 {
		all[i], all[j] = all[j], all[i]
	}
	source := "empty"
	if len(all) > 0 {
		source = "context"
		for _, item := range all {
			if strings.HasPrefix(item.ID, "sqlite:") {
				source = "sqlite"
				break
			}
		}
	}
	if all == nil {
		all = []logItem{}
	}
	absProj, _ := filepath.Abs(projectPath)
	return map[string]any{
		"projectPath": absProj,
		"scope":       scope,
		"source":      source,
		"items":       all,
	}
}

// ReadPlaygroundIndexFiles summarizes indexed files and .infimiumignore exclusions.
func ReadPlaygroundIndexFiles(projectPath, scope string) map[string]any {
	type fileEntry struct {
		Path        string `json:"path"`
		Language    string `json:"language"`
		SymbolCount int    `json:"symbolCount"`
		ProjectID   string `json:"projectId"`
		ProjectName string `json:"projectName"`
		ProjectPath string `json:"projectPath"`
	}
	files := []fileEntry{}
	totalSymbols := 0
	totalExcluded := 0
	ignorePresent := false

	for _, proj := range resolveScopedProjects(projectPath, scope) {
		paths := resolvePlaygroundPaths(proj.Path)
		syms := readAllSymbols(paths)
		totalSymbols += len(syms)
		byFile := map[string]*fileEntry{}
		for _, s := range syms {
			if existing, ok := byFile[s.RelativePath]; ok {
				existing.SymbolCount++
			} else {
				byFile[s.RelativePath] = &fileEntry{
					Path:        s.RelativePath,
					Language:    s.Language,
					SymbolCount: 1,
					ProjectID:   proj.ID,
					ProjectName: proj.Name,
					ProjectPath: proj.Path,
				}
			}
		}
		for _, f := range byFile {
			files = append(files, *f)
		}
		ignorePath := filepath.Join(paths.projectPath, ".infimiumignore")
		if raw, err := os.ReadFile(ignorePath); err == nil {
			ignorePresent = true
			totalExcluded += countCustomIgnoredFiles(paths.projectPath, string(raw))
		}
	}

	sort.Slice(files, func(i, j int) bool {
		if files[i].ProjectName != files[j].ProjectName {
			return files[i].ProjectName < files[j].ProjectName
		}
		return files[i].Path < files[j].Path
	})

	absProj, _ := filepath.Abs(projectPath)
	return map[string]any{
		"projectPath":              absProj,
		"scope":                    scope,
		"indexedFiles":             len(files),
		"indexedSymbols":           totalSymbols,
		"excludedByInfimiumIgnore": totalExcluded,
		"ignoreFilePresent":        ignorePresent,
		"files":                    files,
	}
}

func countCustomIgnoredFiles(projectPath, ignoreContents string) int {
	matcher := indexer.NewIgnoreMatcher(strings.Split(ignoreContents, "\n"))
	count := 0
	_ = filepath.WalkDir(projectPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" || name == "dist" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(projectPath, p)
		if err != nil {
			return nil
		}
		if matcher.Ignores(filepath.ToSlash(rel)) {
			count++
		}
		return nil
	})
	return count
}

func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}
