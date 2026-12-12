package planning

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dlclark/regexp2"
	"github.com/infimium-ai/infimium-agent/rdt/internal/indexer"
	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
	_ "modernc.org/sqlite"
)

const snapshotBaseVersion = "planning-snapshot-v3"

var (
	codeExts       = map[string]bool{".js": true, ".jsx": true, ".mjs": true, ".cjs": true, ".ts": true, ".tsx": true, ".mts": true, ".cts": true, ".py": true, ".dart": true, ".go": true, ".rs": true, ".java": true, ".rb": true, ".php": true, ".cs": true}
	sourceOnlyExts = map[string]bool{".vue": true, ".svelte": true, ".c": true, ".h": true, ".cpp": true, ".hpp": true, ".cc": true, ".swift": true, ".kt": true, ".kts": true, ".scala": true, ".sh": true, ".bash": true, ".html": true, ".css": true, ".scss": true}
	contractExts   = map[string]bool{".sql": true, ".json": true, ".yaml": true, ".yml": true, ".toml": true, ".graphql": true}
	hex64Re        = regexp.MustCompile(`^[a-f0-9]{64}$`)
	stemSelectRe   = regexp.MustCompile(`^select(?:ed|ing|ion)?$`)

	snapshotLocksMu sync.Mutex
	snapshotLocks   = map[string]*sync.Mutex{}
)

func getSnapshotLock(key string) *sync.Mutex {
	snapshotLocksMu.Lock()
	defer snapshotLocksMu.Unlock()
	m, ok := snapshotLocks[key]
	if !ok {
		m = &sync.Mutex{}
		snapshotLocks[key] = m
	}
	return m
}

type SnapshotManifestEntry struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
	Kind string `json:"kind"`
}

type SnapshotFileRecord struct {
	Path        string                     `json:"path"`
	Hash        string                     `json:"hash"`
	Kind        string                     `json:"kind"`
	Encoding    string                     `json:"encoding"`
	Source      string                     `json:"source"`
	Symbols     []model.CodeSymbol         `json:"symbols"`
	Imports     []string                   `json:"imports"`
	Calls       []model.SymbolCall         `json:"calls"`
	Routes      []model.HTTPRoute          `json:"routes"`
	Limitations []string                   `json:"limitations"`
	SQLEvidence *indexer.SQLEvidenceResult `json:"sqlEvidence,omitempty"`
}

type PlanningSnapshot struct {
	ID           string                          `json:"id"`
	Project      string                          `json:"project"`
	ManifestHash string                          `json:"manifestHash"`
	Version      string                          `json:"version"`
	State        string                          `json:"state"`
	CreatedAt    int64                           `json:"createdAt"`
	SDKContracts indexer.FlutterContractsCapture `json:"sdkContracts"`
	Coverage     model.SnapshotCoverage          `json:"coverage"`
	Manifest     []SnapshotManifestEntry         `json:"manifest"`
	Refresh      *model.SnapshotRefresh          `json:"refresh,omitempty"`
}

type PlanningSnapshotsOptions struct {
	Parser        *indexer.CodeParser
	MaxFileBytes  int
	MaxFiles      int
	ParserVersion string
	SDKRoot       string
}

type PlanningSnapshots struct {
	db           *sql.DB
	project      string
	parser       *indexer.CodeParser
	maxFileBytes int
	maxFiles     int
	sdkRoot      string
	directory    string
	version      string
}

func NewPlanningSnapshots(db *sql.DB, mapDB, project string, opts ...PlanningSnapshotsOptions) (*PlanningSnapshots, error) {
	realProj, err := filepath.EvalSymlinks(project)
	if err != nil {
		return nil, err
	}
	parser := indexer.NewCodeParser()
	maxFileBytes := 1048576
	maxFiles := 20000
	parserVer := "go-code-parser-v1"
	sdkRoot := ""
	if len(opts) > 0 {
		if opts[0].Parser != nil {
			parser = opts[0].Parser
		}
		if opts[0].MaxFileBytes > 0 {
			maxFileBytes = opts[0].MaxFileBytes
		}
		if opts[0].MaxFiles > 0 {
			maxFiles = opts[0].MaxFiles
		}
		if opts[0].ParserVersion != "" {
			parserVer = opts[0].ParserVersion
		}
		sdkRoot = opts[0].SDKRoot
	}
	absMapDB, err := filepath.Abs(mapDB)
	if err != nil {
		absMapDB = mapDB
	}
	dir := filepath.Join(filepath.Dir(absMapDB), "planning-snapshots")
	verHash := util.HashJSON(map[string]any{
		"sourceText":   indexer.SourceTextVersion,
		"sqlEvidence":  indexer.SQLEvidenceVersion,
		"parser":       parserVer,
		"maxFileBytes": maxFileBytes,
		"maxFiles":     maxFiles,
	})
	version := snapshotBaseVersion + ":" + verHash[:24]

	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS planning_snapshot_cache(project TEXT NOT NULL,path TEXT NOT NULL,hash TEXT NOT NULL,version TEXT NOT NULL,body TEXT NOT NULL,PRIMARY KEY(project,path,hash,version));
		CREATE TABLE IF NOT EXISTS planning_snapshots(id TEXT PRIMARY KEY,project TEXT NOT NULL,manifest_hash TEXT NOT NULL,body TEXT NOT NULL,created_at INTEGER NOT NULL);
		CREATE TABLE IF NOT EXISTS planning_snapshot_leases(snapshot_id TEXT NOT NULL,owner TEXT NOT NULL,expires_at INTEGER NOT NULL,PRIMARY KEY(snapshot_id,owner));
	`)
	if err != nil {
		return nil, err
	}
	return &PlanningSnapshots{
		db:           db,
		project:      realProj,
		parser:       parser,
		maxFileBytes: maxFileBytes,
		maxFiles:     maxFiles,
		sdkRoot:      sdkRoot,
		directory:    dir,
		version:      version,
	}, nil
}

type scannedFile struct {
	path     string
	file     string
	hash     string
	source   string
	encoding string
	kind     string
}

type manifestScan struct {
	files        []scannedFile
	exclusions   []model.SnapshotExclusion
	sdkContracts indexer.FlutterContractsCapture
}

var extraSnapshotSkipDirs = map[string]bool{
	".infimium-private": true, "planning-snapshots": true, "Pods": true, ".venv": true, "venv": true, "vendor": true,
}

func (ps *PlanningSnapshots) scanManifest(task string) (manifestScan, error) {
	policy := indexer.CreateProjectFilePolicy(ps.project)
	var allPaths []string
	err := filepath.WalkDir(ps.project, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != ps.project && (extraSnapshotSkipDirs[d.Name()] || policy.IsIgnored(p)) {
				return filepath.SkipDir
			}
			return nil
		}
		allPaths = append(allPaths, p)
		return nil
	})
	if err != nil {
		return manifestScan{}, err
	}
	sort.Strings(allPaths)

	files := []scannedFile{}
	exclusions := []model.SnapshotExclusion{}
	for _, p := range allPaths {
		if policy.IsIgnored(p) {
			continue
		}
		ext := strings.ToLower(filepath.Ext(p))
		if !codeExts[ext] && !contractExts[ext] && !sourceOnlyExts[ext] {
			continue
		}
		rel, err := filepath.Rel(ps.project, p)
		if err != nil {
			continue
		}
		name := filepath.ToSlash(rel)
		canonical, err := filepath.EvalSymlinks(p)
		if err != nil || !util.Inside(ps.project, canonical) {
			exclusions = append(exclusions, model.SnapshotExclusion{Path: name, Reason: "outside-project"})
			continue
		}
		st, err := os.Stat(canonical)
		if err != nil || !st.Mode().IsRegular() || st.Size() > int64(ps.maxFileBytes) {
			exclusions = append(exclusions, model.SnapshotExclusion{Path: name, Reason: "file-size-or-type"})
			continue
		}
		if len(files) >= ps.maxFiles {
			return manifestScan{}, errors.New("Project exceeds the planning snapshot file budget. Narrow the registered project before generation.")
		}
		raw, err := os.ReadFile(canonical)
		if err != nil {
			exclusions = append(exclusions, model.SnapshotExclusion{Path: name, Reason: err.Error()})
			continue
		}
		decoded, err := indexer.DecodeSourceText(raw)
		if err != nil {
			exclusions = append(exclusions, model.SnapshotExclusion{Path: name, Reason: err.Error()})
			continue
		}
		kind := "source-only"
		if codeExts[ext] {
			kind = "code"
		} else if contractExts[ext] {
			kind = "contract"
		}
		files = append(files, scannedFile{
			path:     name,
			file:     canonical,
			hash:     util.SHA256Hex(raw),
			source:   decoded.Text,
			encoding: decoded.Encoding,
			kind:     kind,
		})
	}

	dartInputs := make([]indexer.DartSourceFile, 0, len(files))
	for _, f := range files {
		dartInputs = append(dartInputs, indexer.DartSourceFile{Path: f.path, Source: f.source})
	}
	sdkCap, err := indexer.CaptureFlutterContracts(ps.project, dartInputs, indexer.CaptureFlutterOptions{Task: task, SDKRoot: ps.sdkRoot})
	if err != nil {
		return manifestScan{}, err
	}
	return manifestScan{files: files, exclusions: exclusions, sdkContracts: sdkCap}, nil
}

func (ps *PlanningSnapshots) Refresh(task string) (*PlanningSnapshot, error) {
	mu := getSnapshotLock(ps.directory + ":" + ps.project)
	mu.Lock()
	defer mu.Unlock()
	return ps.capture(task)
}

func (ps *PlanningSnapshots) capture(task string) (*PlanningSnapshot, error) {
	before, err := ps.scanManifest(task)
	if err != nil {
		return nil, err
	}
	manifest := make([]SnapshotManifestEntry, len(before.files))
	for i, f := range before.files {
		manifest[i] = SnapshotManifestEntry{Path: f.path, Hash: f.hash, Kind: f.kind}
	}
	manifestHash := util.HashJSON(map[string]any{
		"version":      ps.version,
		"project":      ps.project,
		"manifest":     manifest,
		"exclusions":   before.exclusions,
		"sdkContracts": before.sdkContracts,
	})
	id := manifestHash
	var savedBody string
	if err := ps.db.QueryRow(`SELECT body FROM planning_snapshots WHERE id=? AND project=?`, id, ps.project).Scan(&savedBody); err == nil {
		if _, stErr := os.Stat(filepath.Join(ps.directory, id+".db")); stErr == nil {
			var snap PlanningSnapshot
			if json.Unmarshal([]byte(savedBody), &snap) == nil {
				snap.Refresh = &model.SnapshotRefresh{ParsedFiles: 0, ReusedFiles: len(before.files)}
				return &snap, nil
			}
		}
	}

	packageRoots := indexer.ReadDartPackageRoots(ps.project)
	records := make([]SnapshotFileRecord, 0, len(before.files))
	parsedFiles, reusedFiles := 0, 0
	for _, f := range before.files {
		var cachedBody string
		if err := ps.db.QueryRow(`SELECT body FROM planning_snapshot_cache WHERE project=? AND path=? AND hash=? AND version=?`, ps.project, f.path, f.hash, ps.version).Scan(&cachedBody); err == nil {
			var rec SnapshotFileRecord
			if json.Unmarshal([]byte(cachedBody), &rec) == nil {
				records = append(records, rec)
				reusedFiles++
				continue
			}
		}
		var syms []model.CodeSymbol
		var imps []string
		var calls []model.SymbolCall
		var routes []model.HTTPRoute
		lims := []string{}
		ext := strings.ToLower(filepath.Ext(f.file))
		if f.kind == "code" && f.encoding == "utf-8" {
			lang := indexer.DetectLanguage(f.file)
			syms = ps.parser.ParseSource(f.file, f.source, lang)
			parsedFiles++
			imps = indexer.ExtractImportsFromSource(f.source, lang)
			calls = indexer.ExtractSymbolCalls(syms)
			routes = indexer.ExtractHTTPRoutes(f.source, f.file, syms)
			if len(syms) == 0 {
				lims = append(lims, "No parsed symbols: declaration-free source or unsupported/invalid syntax; behavior coverage is not established.")
			}
			if ext == ".rb" || ext == ".php" || ext == ".cs" {
				lims = append(lims, "Symbol declarations are parsed; cross-file import resolution and dynamic dispatch are not established for this language.")
			}
		}
		if f.kind == "code" && f.encoding != "utf-8" {
			lims = append(lims, fmt.Sprintf("Source decoded from %s; the symbol parser requires UTF-8. No declaration or dependency coverage is claimed for this file.", f.encoding))
		}
		if f.kind == "source-only" {
			lims = append(lims, "Source captured without a supported symbol parser. No declaration, dependency or runtime-semantic coverage is claimed.")
		}
		var sqlEv *indexer.SQLEvidenceResult
		if ext == ".sql" {
			res := indexer.ParseSQLEvidence(f.source)
			sqlEv = &res
			if res.State == "unavailable" {
				lims = append(lims, res.Scope)
			}
		}
		for i := range syms {
			syms[i].ID = util.SHA256String(fmt.Sprintf("%s:%s:%s:%d:%d", f.path, f.hash, syms[i].Name, syms[i].LineStart, syms[i].LineEnd))
		}
		if syms == nil {
			syms = []model.CodeSymbol{}
		}
		if imps == nil {
			imps = []string{}
		}
		if calls == nil {
			calls = []model.SymbolCall{}
		}
		if routes == nil {
			routes = []model.HTTPRoute{}
		}
		records = append(records, SnapshotFileRecord{
			Path: f.path, Hash: f.hash, Kind: f.kind, Encoding: f.encoding, Source: f.source,
			Symbols: syms, Imports: imps, Calls: calls, Routes: routes, Limitations: lims, SQLEvidence: sqlEv,
		})
	}

	after, err := ps.scanManifest(task)
	if err != nil {
		return nil, err
	}
	afterManifest := make([]SnapshotManifestEntry, len(after.files))
	for i, f := range after.files {
		afterManifest[i] = SnapshotManifestEntry{Path: f.path, Hash: f.hash, Kind: f.kind}
	}
	if util.HashJSON(afterManifest) != util.HashJSON(manifest) ||
		util.HashJSON(after.exclusions) != util.HashJSON(before.exclusions) ||
		util.HashJSON(after.sdkContracts) != util.HashJSON(before.sdkContracts) {
		return nil, errors.New("Project or installed SDK changed during indexing. Refresh before generating; no snapshot was accepted.")
	}

	if err := os.MkdirAll(ps.directory, 0o700); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(ps.directory, id+".db")
	snapDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	snapDB.SetMaxOpenConns(1)
	if err := func() error {
		defer snapDB.Close()
		if _, err := snapDB.Exec(`BEGIN IMMEDIATE;
			CREATE TABLE IF NOT EXISTS symbol_locations(symbol_name TEXT,file_path TEXT,line_start INTEGER);
			CREATE TABLE IF NOT EXISTS file_imports(source_file TEXT,imported_file TEXT);
			CREATE TABLE IF NOT EXISTS symbol_calls(caller TEXT,caller_file TEXT,callee TEXT,line_start INTEGER);
			CREATE TABLE IF NOT EXISTS http_routes(method TEXT,path TEXT,handler_symbol TEXT,file_path TEXT,line_start INTEGER,framework TEXT);
			CREATE TABLE IF NOT EXISTS vector_entries(collection TEXT,document TEXT,metadata_json TEXT);
			CREATE TABLE IF NOT EXISTS snapshot_files(path TEXT PRIMARY KEY,hash TEXT NOT NULL,body TEXT NOT NULL);
			DELETE FROM symbol_locations; DELETE FROM file_imports; DELETE FROM symbol_calls; DELETE FROM http_routes; DELETE FROM vector_entries; DELETE FROM snapshot_files;`); err != nil {
			return err
		}
		indexedPaths := map[string]bool{}
		for _, rec := range records {
			indexedPaths[filepath.Join(ps.project, rec.Path)] = true
		}
		for _, rec := range records {
			file := filepath.Join(ps.project, rec.Path)
			recJSON, _ := json.Marshal(rec)
			if _, err := snapDB.Exec(`INSERT INTO snapshot_files VALUES(?,?,?)`, rec.Path, rec.Hash, string(recJSON)); err != nil {
				_, _ = snapDB.Exec(`ROLLBACK`)
				return err
			}
			for _, sym := range rec.Symbols {
				_, _ = snapDB.Exec(`INSERT INTO symbol_locations VALUES(?,?,?)`, sym.Name, file, sym.LineStart)
				meta, _ := json.Marshal(map[string]any{"filePath": file, "name": sym.Name, "signature": sym.SignatureText, "id": sym.ID})
				_, _ = snapDB.Exec(`INSERT INTO vector_entries VALUES(?,?,?)`, "infimium_code", sym.BodyText, string(meta))
			}
			for _, imp := range rec.Imports {
				target := indexer.ResolveImport(file, imp, packageRoots)
				if target != "" && util.Inside(ps.project, target) && indexedPaths[target] {
					_, _ = snapDB.Exec(`INSERT INTO file_imports VALUES(?,?)`, file, target)
				}
			}
			for _, call := range rec.Calls {
				_, _ = snapDB.Exec(`INSERT INTO symbol_calls VALUES(?,?,?,?)`, call.Caller, file, call.Callee, call.LineStart)
			}
			for _, route := range rec.Routes {
				_, _ = snapDB.Exec(`INSERT INTO http_routes VALUES(?,?,?,?,?,?)`, route.Method, route.Path, route.HandlerSymbol, file, route.LineStart, route.Framework)
			}
		}
		_, err := snapDB.Exec(`COMMIT`)
		return err
	}(); err != nil {
		_ = os.Remove(dbPath)
		return nil, err
	}

	codeCount, srcOnlyCount, contractCount, symCount := 0, 0, 0, 0
	covLims := []model.SnapshotLimitation{}
	for _, r := range records {
		switch r.Kind {
		case "code":
			codeCount++
		case "source-only":
			srcOnlyCount++
		case "contract":
			contractCount++
		}
		symCount += len(r.Symbols)
		for _, reason := range r.Limitations {
			covLims = append(covLims, model.SnapshotLimitation{Path: r.Path, Reason: reason})
		}
	}

	snap := &PlanningSnapshot{
		ID:           id,
		Project:      ps.project,
		ManifestHash: manifestHash,
		Version:      ps.version,
		State:        "sealed",
		CreatedAt:    time.Now().UnixMilli(),
		SDKContracts: before.sdkContracts,
		Coverage: model.SnapshotCoverage{
			Files:           len(records),
			CodeFiles:       codeCount,
			SourceOnlyFiles: srcOnlyCount,
			ContractFiles:   contractCount,
			Symbols:         symCount,
			Limitations:     covLims,
			Exclusions:      before.exclusions,
		},
		Manifest: manifest,
	}

	snapJSON, _ := json.Marshal(snap)
	if _, err := ps.db.Exec(`BEGIN IMMEDIATE`); err != nil {
		return nil, err
	}
	for _, r := range records {
		rj, _ := json.Marshal(r)
		if _, err := ps.db.Exec(`INSERT OR IGNORE INTO planning_snapshot_cache VALUES(?,?,?,?,?)`, ps.project, r.Path, r.Hash, ps.version, string(rj)); err != nil {
			_, _ = ps.db.Exec(`ROLLBACK`)
			return nil, err
		}
	}
	if _, err := ps.db.Exec(`INSERT OR IGNORE INTO planning_snapshots VALUES(?,?,?,?,?)`, id, ps.project, manifestHash, string(snapJSON), time.Now().UnixMilli()); err != nil {
		_, _ = ps.db.Exec(`ROLLBACK`)
		return nil, err
	}
	if _, err := ps.db.Exec(`COMMIT`); err != nil {
		_, _ = ps.db.Exec(`ROLLBACK`)
		return nil, err
	}

	snap.Refresh = &model.SnapshotRefresh{ParsedFiles: parsedFiles, ReusedFiles: reusedFiles}
	return snap, nil
}

func (ps *PlanningSnapshots) Path(id string) (string, error) {
	if !hex64Re.MatchString(id) {
		return "", errors.New("Planning snapshot is not registered in this project.")
	}
	var one int
	if err := ps.db.QueryRow(`SELECT 1 FROM planning_snapshots WHERE id=? AND project=?`, id, ps.project).Scan(&one); err != nil {
		return "", errors.New("Planning snapshot is not registered in this project.")
	}
	return filepath.Join(ps.directory, id+".db"), nil
}

func (ps *PlanningSnapshots) Load(id string) (*PlanningSnapshot, error) {
	if _, err := ps.Path(id); err != nil {
		return nil, err
	}
	var body string
	if err := ps.db.QueryRow(`SELECT body FROM planning_snapshots WHERE id=? AND project=?`, id, ps.project).Scan(&body); err != nil {
		return nil, err
	}
	var snap PlanningSnapshot
	if err := json.Unmarshal([]byte(body), &snap); err != nil {
		return nil, err
	}
	return &snap, nil
}

func (ps *PlanningSnapshots) Lease(id, owner string, expiresAt int64) error {
	if _, err := ps.Path(id); err != nil {
		return err
	}
	_, err := ps.db.Exec(`INSERT OR REPLACE INTO planning_snapshot_leases VALUES(?,?,?)`, id, owner, expiresAt)
	return err
}

func (ps *PlanningSnapshots) Release(id, owner string) {
	_, _ = ps.db.Exec(`DELETE FROM planning_snapshot_leases WHERE snapshot_id=? AND owner=?`, id, owner)
}

func (ps *PlanningSnapshots) AssertCurrent(snap *PlanningSnapshot) error {
	if snap.Version != ps.version {
		return errors.New("Planning parser/policy version changed. Refresh and regenerate before accepting the plan.")
	}
	current, err := ps.scanManifest(snap.SDKContracts.Task)
	if err != nil {
		return err
	}
	curManifest := make([]SnapshotManifestEntry, len(current.files))
	for i, f := range current.files {
		curManifest[i] = SnapshotManifestEntry{Path: f.path, Hash: f.hash, Kind: f.kind}
	}
	if util.HashJSON(curManifest) != util.HashJSON(snap.Manifest) || util.HashJSON(current.exclusions) != util.HashJSON(snap.Coverage.Exclusions) {
		return errors.New("Project changed after the planning snapshot. Refresh and regenerate before accepting the plan.")
	}
	if util.HashJSON(current.sdkContracts) != util.HashJSON(snap.SDKContracts) {
		return errors.New("Installed SDK or project package binding changed after the planning snapshot. Refresh and regenerate before accepting the plan.")
	}
	return nil
}

type PruneOptions struct {
	Now        int64
	MaxAgeMs   int64
	KeepRecent int
}

type PruneResult struct {
	RemovedSnapshots    []string `json:"removedSnapshots"`
	RemovedCacheEntries int      `json:"removedCacheEntries"`
	RetainedSnapshots   int      `json:"retainedSnapshots"`
	ProtectedSnapshots  int      `json:"protectedSnapshots"`
	CleanupFailures     []string `json:"cleanupFailures"`
}

func (ps *PlanningSnapshots) Prune(opts ...PruneOptions) (*PruneResult, error) {
	now := time.Now().UnixMilli()
	maxAgeMs := int64(30 * 86400000)
	keepRecent := 3
	if len(opts) > 0 {
		if opts[0].Now != 0 {
			now = opts[0].Now
		}
		if opts[0].MaxAgeMs > 0 {
			maxAgeMs = opts[0].MaxAgeMs
		}
		if opts[0].KeepRecent != 0 {
			keepRecent = opts[0].KeepRecent
		}
	}
	if maxAgeMs < 0 || keepRecent < 1 {
		return nil, errors.New("Invalid snapshot retention policy.")
	}
	if _, err := ps.db.Exec(`BEGIN IMMEDIATE`); err != nil {
		return nil, err
	}
	hasTable := func(name string) bool {
		var n int
		return ps.db.QueryRow(`SELECT 1 FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n) == nil
	}
	pinned := map[string]bool{}
	activeProjects := map[string]bool{}
	var collect func(v any)
	collect = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, child := range x {
				if k == "planningSnapshot" {
					if m, ok := child.(map[string]any); ok {
						if id, ok := m["id"].(string); ok && id != "" {
							pinned[id] = true
						}
					}
				}
				collect(child)
			}
		case []any:
			for _, item := range x {
				collect(item)
			}
		}
	}
	if hasTable("maps") {
		if rows, err := ps.db.Query(`SELECT body FROM maps`); err == nil {
			for rows.Next() {
				var body string
				if rows.Scan(&body) == nil {
					var obj any
					if json.Unmarshal([]byte(body), &obj) == nil {
						collect(obj)
					}
				}
			}
			rows.Close()
		}
	}
	if hasTable("premium_runtime") {
		if rows, err := ps.db.Query(`SELECT snapshot_id FROM premium_runtime WHERE snapshot_id IS NOT NULL`); err == nil {
			for rows.Next() {
				var id string
				if rows.Scan(&id) == nil && id != "" {
					pinned[id] = true
				}
			}
			rows.Close()
		}
	}
	if rows, err := ps.db.Query(`SELECT snapshot_id FROM planning_snapshot_leases WHERE expires_at>?`, now); err == nil {
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				pinned[id] = true
			}
		}
		rows.Close()
	}
	_, _ = ps.db.Exec(`DELETE FROM planning_snapshot_leases WHERE expires_at<=?`, now)
	if hasTable("premium_generation_jobs") {
		if rows, err := ps.db.Query(`SELECT DISTINCT project FROM premium_generation_jobs WHERE state IN ('queued','running')`); err == nil {
			for rows.Next() {
				var p string
				if rows.Scan(&p) == nil {
					activeProjects[p] = true
				}
			}
			rows.Close()
		}
	}

	type snapRow struct {
		id        string
		project   string
		body      string
		createdAt int64
	}
	var allRows []snapRow
	if rows, err := ps.db.Query(`SELECT id,project,body,created_at FROM planning_snapshots ORDER BY created_at DESC,id`); err == nil {
		for rows.Next() {
			var r snapRow
			if rows.Scan(&r.id, &r.project, &r.body, &r.createdAt) == nil {
				allRows = append(allRows, r)
			}
		}
		rows.Close()
	}
	counts := map[string]int{}
	var retained []snapRow
	removed := []string{}
	for _, r := range allRows {
		n := counts[r.project]
		counts[r.project] = n + 1
		if pinned[r.id] || activeProjects[r.project] || n < keepRecent || r.createdAt >= now-maxAgeMs {
			retained = append(retained, r)
		} else {
			if hasTable("planning_stage_cache") {
				_, _ = ps.db.Exec(`DELETE FROM planning_stage_cache WHERE snapshot_id=?`, r.id)
			}
			_, _ = ps.db.Exec(`DELETE FROM planning_snapshots WHERE id=?`, r.id)
			removed = append(removed, r.id)
		}
	}

	cacheKeys := map[string]bool{}
	for _, r := range retained {
		var snap PlanningSnapshot
		if json.Unmarshal([]byte(r.body), &snap) == nil {
			for _, f := range snap.Manifest {
				k, _ := json.Marshal([]string{r.project, f.Path, f.Hash, snap.Version})
				cacheKeys[string(k)] = true
			}
		}
	}
	removedCache := 0
	type cacheRow struct{ project, path, hash, version string }
	var toDelete []cacheRow
	if rows, err := ps.db.Query(`SELECT project,path,hash,version FROM planning_snapshot_cache`); err == nil {
		for rows.Next() {
			var cr cacheRow
			if rows.Scan(&cr.project, &cr.path, &cr.hash, &cr.version) == nil {
				k, _ := json.Marshal([]string{cr.project, cr.path, cr.hash, cr.version})
				if !cacheKeys[string(k)] {
					toDelete = append(toDelete, cr)
				}
			}
		}
		rows.Close()
	}
	for _, cr := range toDelete {
		res, err := ps.db.Exec(`DELETE FROM planning_snapshot_cache WHERE project=? AND path=? AND hash=? AND version=?`, cr.project, cr.path, cr.hash, cr.version)
		if err == nil {
			if n, err := res.RowsAffected(); err == nil {
				removedCache += int(n)
			}
		}
	}
	if _, err := ps.db.Exec(`COMMIT`); err != nil {
		_, _ = ps.db.Exec(`ROLLBACK`)
		return nil, err
	}

	cleanupFailures := []string{}
	for _, id := range removed {
		p := filepath.Join(ps.directory, id+".db")
		if _, err := os.Stat(p); err == nil {
			if err := os.Remove(p); err != nil {
				cleanupFailures = append(cleanupFailures, id)
			}
		}
	}
	return &PruneResult{
		RemovedSnapshots:    removed,
		RemovedCacheEntries: removedCache,
		RetainedSnapshots:   len(retained),
		ProtectedSnapshots:  len(pinned),
		CleanupFailures:     cleanupFailures,
	}, nil
}

type RetrieveOptions struct {
	MaxChars     int
	MaxBodyChars int
	Task         string
	OnAmbiguous  string
}

func (ps *PlanningSnapshots) Retrieve(snap *PlanningSnapshot, allowedPaths []string, requests []RetrievalRequest, opts ...RetrieveOptions) (*RetrievalResult, error) {
	maxChars := 18000
	maxBodyChars := 5000
	task := ""
	onAmbiguous := "reject"
	if len(opts) > 0 {
		if opts[0].MaxChars != 0 {
			maxChars = opts[0].MaxChars
		}
		if opts[0].MaxBodyChars != 0 {
			maxBodyChars = opts[0].MaxBodyChars
		}
		task = opts[0].Task
		if opts[0].OnAmbiguous != "" {
			onAmbiguous = opts[0].OnAmbiguous
		}
	}
	if len(requests) > 8 || maxChars < 1 || maxChars > 24000 {
		return nil, errors.New("Invalid bounded snapshot retrieval.")
	}
	if onAmbiguous != "reject" && onAmbiguous != "report" {
		return nil, errors.New("Invalid ambiguity policy.")
	}
	dbPath, err := ps.Path(snap.ID)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()

	allowed := map[string]bool{}
	for _, p := range allowedPaths {
		allowed[p] = true
	}

	symbols := []indexer.EvidenceSymbol{}
	windows := []SourceWindowEntry{}
	limitations := []string{}
	stateFlow := []StateFlowLink{}
	used := 0

	for _, req := range requests {
		if !allowed[req.Path] || (req.Kind != "body" && req.Kind != "calls" && req.Kind != "callers" && req.Kind != "state") {
			return nil, errors.New("Retrieval must use a selected snapshot owner and a supported operation.")
		}
		var bodyJSON string
		if err := db.QueryRow(`SELECT body FROM snapshot_files WHERE path=?`, req.Path).Scan(&bodyJSON); err != nil {
			return nil, errors.New("Snapshot source owner unavailable.")
		}
		if req.LineStart < 0 {
			return nil, errors.New("Retrieval declaration location is invalid.")
		}
		var rec SnapshotFileRecord
		if err := json.Unmarshal([]byte(bodyJSON), &rec); err != nil {
			return nil, err
		}
		var matches []model.CodeSymbol
		for _, s := range rec.Symbols {
			if s.Name == req.Name && (req.LineStart == 0 || s.LineStart == req.LineStart) {
				matches = append(matches, s)
			}
		}
		if req.Kind == "state" && len(matches) != 1 {
			limitations = append(limitations, fmt.Sprintf("State owner is ambiguous or unavailable: %s#%s; no inferred flow was returned.", rec.Path, req.Name))
			continue
		}
		if len(matches) != 1 {
			if onAmbiguous == "report" {
				limitations = append(limitations, fmt.Sprintf("Automatic helper owner is ambiguous or unavailable: %s#%s; %d captured declarations match. No source or inferred binding was returned.", rec.Path, req.Name, len(matches)))
				continue
			}
			loc := ""
			if req.LineStart > 0 {
				loc = fmt.Sprintf("@%d", req.LineStart)
			}
			return nil, fmt.Errorf("Retrieval symbol must resolve to exactly one captured declaration: %s#%s%s (%d matches).", rec.Path, req.Name, loc, len(matches))
		}
		owner := matches[0]
		srcRec := indexer.SourceRecord{Path: rec.Path, Source: rec.Source, Symbols: rec.Symbols}

		if req.Kind == "state" {
			type qItem struct {
				sym   model.CodeSymbol
				depth int
			}
			queue := []qItem{{sym: owner, depth: 0}}
			seen := map[string]bool{}
			for len(queue) > 0 && len(seen) < 6 {
				cur := queue[0]
				queue = queue[1:]
				k := fmt.Sprintf("%s@%d", cur.sym.Name, cur.sym.LineStart)
				if seen[k] {
					continue
				}
				seen[k] = true
				ctxDep := indexer.StateDependencies(srcRec, cur.sym, 8, 4)
				if ctxDep.State != "parsed" {
					limitations = append(limitations, fmt.Sprintf("State retrieval %s for %s#%s; no absence proof.", ctxDep.State, rec.Path, cur.sym.Name))
					continue
				}
				for _, field := range ctxDep.Fields {
					id := util.SHA256String(fmt.Sprintf("%s:%s:field:%d:%d", snap.ID, rec.Path, field.LineStart, field.LineEnd))
					enc := indexer.EncodeSourceWindow(field.Body)
					encBytes, _ := json.Marshal(enc)
					dupWin := false
					for _, w := range windows {
						if w.ID == id {
							dupWin = true
							break
						}
					}
					if !dupWin && used+len(encBytes) <= maxChars {
						windows = append(windows, SourceWindowEntry{
							ID: id, Path: rec.Path, Name: cur.sym.Name, LocalName: field.Name, Purpose: "state-declaration",
							LineStart: field.LineStart, LineEnd: field.LineEnd, SourceSha256: rec.Hash,
							Body: enc.Body, Encoding: enc.Encoding, RemovedIndent: enc.RemovedIndent, IndentedLines: enc.IndentedLines, RawBodySha256: enc.RawBodySha256,
							Completeness: "source-window", Interpretation: "Exact same-class field declaration; initialization syntax is not runtime state or authorization proof.",
						})
						used += len(encBytes)
					}
					for _, writer := range field.Writers {
						var prod *model.CodeSymbol
						for i := range rec.Symbols {
							if rec.Symbols[i].Name == writer.Name && rec.Symbols[i].LineStart == writer.LineStart {
								prod = &rec.Symbols[i]
								break
							}
						}
						if prod == nil {
							continue
						}
						stateFlow = append(stateFlow, StateFlowLink{
							Path: rec.Path, Field: field.Name, Reader: cur.sym.Name, ReaderLine: cur.sym.LineStart,
							Writer: prod.Name, WriterLine: prod.LineStart, WriterHasAwait: writer.HasAwait,
							Interpretation: "Same-class AST field reference and assignment; candidate flow, not dispatch, ordering, reachability or authorization proof.",
						})
						haveSym := false
						for _, s := range symbols {
							if s.Name == prod.Name && s.LineStart == prod.LineStart {
								haveSym = true
								break
							}
						}
						if !haveSym {
							avail := min(len(prod.BodyText), min(maxBodyChars, maxChars-used))
							if avail > 0 {
								comp := "prefix-only"
								if avail == len(prod.BodyText) {
									comp = "complete-symbol"
								}
								symbols = append(symbols, indexer.EvidenceSymbol{
									ID: prod.ID, Path: rec.Path, Name: prod.Name, Signature: prod.SignatureText,
									LineStart: prod.LineStart, LineEnd: prod.LineEnd, SourceSha256: rec.Hash,
									Body: prod.BodyText[:avail], Completeness: comp,
								})
								used += avail
							} else {
								limitations = append(limitations, fmt.Sprintf("State writer body omitted by budget: %s#%s.", rec.Path, prod.Name))
							}
						}
						if cur.depth < 1 {
							queue = append(queue, qItem{sym: *prod, depth: cur.depth + 1})
						}
					}
				}
			}
			continue
		}

		if req.Kind == "body" {
			avail := min(len(owner.BodyText), min(maxBodyChars, maxChars-used))
			if avail < 1 {
				limitations = append(limitations, fmt.Sprintf("Source budget exhausted for %s#%s.", rec.Path, owner.Name))
				continue
			}
			comp := "prefix-only"
			if avail == len(owner.BodyText) {
				comp = "complete-symbol"
			}
			symbols = append(symbols, indexer.EvidenceSymbol{
				ID: owner.ID, Path: rec.Path, Name: owner.Name, Signature: owner.SignatureText,
				LineStart: owner.LineStart, LineEnd: owner.LineEnd, SourceSha256: rec.Hash,
				Body: owner.BodyText[:avail], Completeness: comp,
			})
			used += avail
			if avail < len(owner.BodyText) {
				limitations = append(limitations, fmt.Sprintf("Partial body: %s#%s; omitted source is not absent implementation.", rec.Path, owner.Name))
			}
			continue
		}

		// calls / callers
		var calls []model.SymbolCall
		for _, c := range rec.Calls {
			if req.Kind == "calls" {
				if c.Caller == req.Name && c.LineStart >= owner.LineStart && c.LineStart <= owner.LineEnd {
					calls = append(calls, c)
				}
			} else {
				if c.Callee == req.Name {
					calls = append(calls, c)
				}
			}
		}
		focus := toStrSet(util.Terms(task))
		pathWords := toStrSet(util.Terms(rec.Path))
		ops := map[string]bool{}
		for w := range focus {
			if !pathWords[w] {
				ops[w] = true
			}
		}
		symExists := func(nm string) bool {
			for _, s := range rec.Symbols {
				if s.Name == nm {
					return true
				}
			}
			return false
		}
		scoreCall := func(c model.SymbolCall) int {
			sc := 0
			for _, w := range util.Terms(c.Callee) {
				if ops[w] {
					sc += 8
				} else if focus[w] {
					sc++
				}
			}
			if symExists(c.Callee) {
				sc += 2
			}
			return sc
		}
		sort.Slice(calls, func(i, j int) bool {
			si, sj := scoreCall(calls[i]), scoreCall(calls[j])
			if si != sj {
				return si > sj
			}
			return calls[i].LineStart < calls[j].LineStart
		})

		seenCall := map[string]bool{}
		lines := strings.Split(rec.Source, "\n")
		var primary *SourceWindowEntry
		for _, c := range calls {
			ck := c.Caller + ":" + c.Callee
			if seenCall[ck] {
				continue
			}
			seenCall[ck] = true
			if len(seenCall) > 8 {
				break
			}
			var caller *model.CodeSymbol
			if req.Kind == "calls" {
				caller = &owner
			} else {
				var cOwners []model.CodeSymbol
				for _, s := range rec.Symbols {
					if s.Type != "class" && s.Name == c.Caller && s.LineStart <= c.LineStart && s.LineEnd >= c.LineStart {
						cOwners = append(cOwners, s)
					}
				}
				sort.Slice(cOwners, func(i, j int) bool { return (cOwners[i].LineEnd - cOwners[i].LineStart) < (cOwners[j].LineEnd - cOwners[j].LineStart) })
				if len(cOwners) == 1 || (len(cOwners) > 1 && (cOwners[0].LineEnd-cOwners[0].LineStart) < (cOwners[1].LineEnd-cOwners[1].LineStart)) {
					co := cOwners[0]
					caller = &co
				}
			}
			var inv *indexer.LineSpan
			if caller != nil {
				inv = indexer.InvocationLines(srcRec, *caller, c, 80)
			}
			minCallerStart := 1
			maxCallerEnd := len(lines)
			if caller != nil {
				minCallerStart = caller.LineStart
				maxCallerEnd = caller.LineEnd
			}
			invStart := c.LineStart
			invEnd := c.LineStart + 24
			argCov := "bounded-excerpt"
			if inv != nil {
				invStart = inv.LineStart
				invEnd = inv.LineEnd + 2
				argCov = "syntax-delimited"
			}
			start := max(minCallerStart, min(c.LineStart, invStart)-3)
			end := min(len(lines), min(maxCallerEnd, invEnd))
			if start < 1 {
				start = 1
			}
			if end < start {
				end = start
			}
			enc := indexer.EncodeSourceWindow(strings.Join(lines[start-1:end], "\n"))
			encBytes, _ := json.Marshal(enc)
			if len(encBytes) > 4000 || used+len(encBytes) > maxChars {
				limitations = append(limitations, fmt.Sprintf("Call window omitted by budget: %s:%d.", rec.Path, c.LineStart))
				continue
			}
			id := util.SHA256String(fmt.Sprintf("%s:%s:%d:%d", snap.ID, rec.Path, start, end))
			dup := false
			for _, w := range windows {
				if w.ID == id {
					dup = true
					break
				}
			}
			if dup {
				continue
			}
			win := SourceWindowEntry{
				ID: id, Path: rec.Path, Name: c.Caller, Callee: c.Callee, LineStart: start, LineEnd: end,
				ArgumentCoverage: argCov, SourceSha256: rec.Hash,
				Body: enc.Body, Encoding: enc.Encoding, RemovedIndent: enc.RemovedIndent, IndentedLines: enc.IndentedLines, RawBodySha256: enc.RawBodySha256,
				Completeness: "source-window", Interpretation: "Lossless common-indentation encoding: restore removedIndent on indentedLines (zero-based) to recover original lines. Syntax-delimited coverage includes the captured invocation arguments, not complete control flow, dispatch or absence proof. Bounded excerpts may omit later arguments.",
			}
			windows = append(windows, win)
			if primary == nil {
				wCopy := win
				primary = &wCopy
			}
			used += len(encBytes)

			if primary != nil && primary.ID == win.ID && caller != nil {
				declCtx := indexer.ReferencedDeclarations(srcRec, *caller, indexer.LineSpan{LineStart: win.LineStart, LineEnd: win.LineEnd}, 4, 1200)
				if declCtx.State != "parsed" {
					limitations = append(limitations, fmt.Sprintf("Referenced local declaration retrieval %s for %s#%s; missing snippets do not prove missing state.", declCtx.State, rec.Path, caller.Name))
				}
				for _, decl := range declCtx.Declarations {
					if decl.LineStart < 1 || decl.LineEnd > len(lines) || decl.LineStart > decl.LineEnd {
						continue
					}
					capEnc := indexer.EncodeSourceWindow(strings.Join(lines[decl.LineStart-1:decl.LineEnd], "\n"))
					capBytes, _ := json.Marshal(capEnc)
					if used+len(capBytes) > maxChars {
						limitations = append(limitations, fmt.Sprintf("Local declaration omitted by source budget: %s:%d.", rec.Path, decl.LineStart))
						continue
					}
					did := util.SHA256String(fmt.Sprintf("%s:%s:declaration:%d:%d", snap.ID, rec.Path, decl.LineStart, decl.LineEnd))
					dupD := false
					for _, w := range windows {
						if w.ID == did {
							dupD = true
							break
						}
					}
					if dupD {
						continue
					}
					windows = append(windows, SourceWindowEntry{
						ID: did, Path: rec.Path, Name: caller.Name, LocalName: decl.Name, RelatedWindowID: primary.ID,
						Purpose: "referenced-local-declaration", LineStart: decl.LineStart, LineEnd: decl.LineEnd, SourceSha256: rec.Hash,
						Body: capEnc.Body, Encoding: capEnc.Encoding, RemovedIndent: capEnc.RemovedIndent, IndentedLines: capEnc.IndentedLines, RawBodySha256: capEnc.RawBodySha256,
						Completeness: "source-window", Interpretation: "Exact AST local declaration in a lexically enclosing scope. A syntactic reference candidate, not effective binding, evaluated value, runtime reachability, or absence proof.",
					})
					used += len(capBytes)
				}
			}
		}
		if len(calls) == 0 {
			limitations = append(limitations, fmt.Sprintf("No indexed %s name matches for %s#%s; this does not prove dead code or absence.", req.Kind, rec.Path, req.Name))
		}
	}

	return &RetrievalResult{
		SnapshotID:  snap.ID,
		Symbols:     symbols,
		Windows:     windows,
		StateFlow:   stateFlow,
		Limitations: limitations,
		UsedChars:   used,
	}, nil
}

type SnapshotEvidenceOptions struct {
	MaxChars        int
	MaxSymbolChars  int
	PrioritySymbols []ReadOwner
	PrimaryPaths    []string
}

func PlanningSeedSymbols(rec SnapshotFileRecord, node model.GraphNode, request string) []model.CodeSymbol {
	stem := func(w string) string {
		if stemSelectRe.MatchString(w) {
			return "select"
		}
		return w
	}
	pathWords := toStrSet(util.Terms(rec.Path))
	focus := map[string]bool{}
	for _, w := range util.Terms(request) {
		focus[stem(w)] = true
	}
	opWords := map[string]bool{}
	for w := range focus {
		if !pathWords[w] {
			opWords[w] = true
		}
	}
	classes := map[string]bool{}
	for _, s := range rec.Symbols {
		if s.Type == "class" {
			classes[s.Name] = true
		}
	}
	type scored struct {
		sym   model.CodeSymbol
		score int
	}
	var ranked []scored
	for _, s := range rec.Symbols {
		if s.Type == "class" || classes[s.Name] {
			continue
		}
		nameSet := map[string]bool{}
		for _, w := range util.Terms(s.Name) {
			nameSet[stem(w)] = true
		}
		bodySet := map[string]bool{}
		for _, w := range util.Terms(s.BodyText) {
			bodySet[stem(w)] = true
		}
		sc := 0
		for w := range focus {
			if nameSet[w] {
				if opWords[w] {
					sc += 8
				} else {
					sc++
				}
			}
			if opWords[w] && bodySet[w] {
				sc++
			}
		}
		ranked = append(ranked, scored{sym: s, score: sc})
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		return ranked[i].sym.LineStart < ranked[j].sym.LineStart
	})
	if len(ranked) > 0 && ranked[0].score > 0 {
		out := make([]model.CodeSymbol, 0, min(3, len(ranked)))
		for i := 0; i < len(ranked) && i < 3; i++ {
			out = append(out, ranked[i].sym)
		}
		return out
	}
	var fallback []model.CodeSymbol
	for _, ns := range node.Symbols {
		if classes[ns.Name] {
			continue
		}
		for _, s := range rec.Symbols {
			if s.Name == ns.Name {
				fallback = append(fallback, s)
				break
			}
		}
		if len(fallback) >= 3 {
			break
		}
	}
	return fallback
}

func (ps *PlanningSnapshots) Evidence(snap *PlanningSnapshot, g model.Graph, opts ...SnapshotEvidenceOptions) (*SnapshotEvidence, error) {
	maxChars := 12000
	maxSymbolChars := 4000
	var prioritySymbols []ReadOwner
	var primaryPaths []string
	if len(opts) > 0 {
		if opts[0].MaxChars > 0 {
			maxChars = opts[0].MaxChars
		}
		if opts[0].MaxSymbolChars > 0 {
			maxSymbolChars = opts[0].MaxSymbolChars
		}
		prioritySymbols = opts[0].PrioritySymbols
		primaryPaths = opts[0].PrimaryPaths
	}
	dbPath, err := ps.Path(snap.ID)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()

	selected := map[string]bool{}
	for _, n := range g.Nodes {
		selected[n.Path] = true
	}
	limitations := []string{}
	for _, l := range snap.Coverage.Limitations {
		if selected[l.Path] {
			limitations = append(limitations, l.Path+": "+l.Reason)
		}
	}

	type recOrder struct {
		rec   SnapshotFileRecord
		order map[string]int
	}
	var records []*recOrder
	byPath := map[string]*recOrder{}
	for _, node := range g.Nodes {
		var bodyJSON string
		if err := db.QueryRow(`SELECT body FROM snapshot_files WHERE path=?`, node.Path).Scan(&bodyJSON); err != nil {
			continue
		}
		var rec SnapshotFileRecord
		if json.Unmarshal([]byte(bodyJSON), &rec) != nil {
			continue
		}
		prioNames := map[string]bool{}
		for _, p := range prioritySymbols {
			if p.Path == node.Path {
				prioNames[p.Name] = true
			}
		}
		var seeds []model.CodeSymbol
		if len(prioNames) > 0 {
			for _, s := range rec.Symbols {
				if prioNames[s.Name] {
					seeds = append(seeds, s)
				}
			}
		} else {
			seeds = PlanningSeedSymbols(rec, node, g.Task)
		}
		order := map[string]int{}
		expanded := map[string]bool{}
		for i := 0; i < len(seeds) && i < 20; i++ {
			if _, ok := order[seeds[i].Name]; !ok {
				order[seeds[i].Name] = len(order)
			}
		}
		symNames := map[string]bool{}
		for _, s := range rec.Symbols {
			symNames[s.Name] = true
		}
		var include func(name string, depth int)
		include = func(name string, depth int) {
			if expanded[name] || (order[name] == 0 && !containsKey(order, name) && len(order) >= 20) {
				return
			}
			if !containsKey(order, name) {
				order[name] = len(order)
			}
			expanded[name] = true
			if depth == 2 {
				return
			}
			for _, c := range rec.Calls {
				if c.Caller == name && symNames[c.Callee] {
					include(c.Callee, depth+1)
				}
			}
		}
		for _, seed := range seeds {
			include(seed.Name, 0)
		}
		ro := &recOrder{rec: rec, order: order}
		records = append(records, ro)
		byPath[rec.Path] = ro
	}

	type impEdge struct{ src, dst string }
	var imports []impEdge
	if iRows, err := db.Query(`SELECT source_file,imported_file FROM file_imports`); err == nil {
		for iRows.Next() {
			var e impEdge
			if iRows.Scan(&e.src, &e.dst) == nil {
				imports = append(imports, e)
			}
		}
		iRows.Close()
	}
	importedCallMatches := 0
	hasNonClass := func(rec SnapshotFileRecord, name string) bool {
		for _, s := range rec.Symbols {
			if s.Name == name && s.Type != "class" {
				return true
			}
		}
		return false
	}
	for depth := 0; depth < 2; depth++ {
		for _, edge := range imports {
			srcRel, _ := filepath.Rel(ps.project, edge.src)
			dstRel, _ := filepath.Rel(ps.project, edge.dst)
			src := byPath[filepath.ToSlash(srcRel)]
			dst := byPath[filepath.ToSlash(dstRel)]
			if src == nil || dst == nil {
				continue
			}
			for _, call := range src.rec.Calls {
				if !containsKey(src.order, call.Caller) || containsKey(dst.order, call.Callee) || len(dst.order) >= 20 || !hasNonClass(dst.rec, call.Callee) {
					continue
				}
				dst.order[call.Callee] = len(dst.order)
				importedCallMatches++
				for _, helper := range dst.rec.Calls {
					if containsKey(dst.order, helper.Caller) && !containsKey(dst.order, helper.Callee) && len(dst.order) < 20 && hasNonClass(dst.rec, helper.Callee) {
						dst.order[helper.Callee] = len(dst.order)
					}
				}
			}
		}
	}
	if importedCallMatches > 0 {
		limitations = append(limitations, "Import-connected call-name matches guide body retrieval; dynamic dispatch and overload ownership are not proven by this heuristic.")
	}

	primarySet := toStrSet(primaryPaths)
	type queueItem struct {
		primary bool
		items   []indexer.EvidenceSymbol
	}
	var allQueues []queueItem
	for _, ro := range records {
		var syms []model.CodeSymbol
		for _, s := range ro.rec.Symbols {
			if s.Type != "class" && containsKey(ro.order, s.Name) {
				syms = append(syms, s)
			}
		}
		sort.Slice(syms, func(i, j int) bool { return ro.order[syms[i].Name] < ro.order[syms[j].Name] })
		items := make([]indexer.EvidenceSymbol, len(syms))
		for i, s := range syms {
			items[i] = indexer.EvidenceSymbol{
				ID: s.ID, Path: ro.rec.Path, Name: s.Name, Signature: s.SignatureText,
				LineStart: s.LineStart, LineEnd: s.LineEnd, SourceSha256: ro.rec.Hash, Body: s.BodyText,
			}
		}
		allQueues = append(allQueues, queueItem{primary: primarySet[ro.rec.Path], items: items})
	}

	var rounds [][][]indexer.EvidenceSymbol
	var nonPrimary [][]indexer.EvidenceSymbol
	for _, q := range allQueues {
		if q.primary {
			rounds = append(rounds, [][]indexer.EvidenceSymbol{q.items})
		} else {
			nonPrimary = append(nonPrimary, q.items)
		}
	}
	if len(nonPrimary) > 0 {
		rounds = append(rounds, nonPrimary)
	}

	symbols := []indexer.EvidenceSymbol{}
	availability := []AvailabilityEntry{}
	used, omittedBodies, partialBodies := 0, 0, 0
	for _, round := range rounds {
		for {
			anyLeft := false
			for qi := range round {
				if len(round[qi]) == 0 {
					continue
				}
				anyLeft = true
				sample := round[qi][0]
				round[qi] = round[qi][1:]
				if len(sample.Body) > maxSymbolChars {
					sample.Body = sample.Body[:maxSymbolChars]
					sample.Completeness = "prefix-only"
					partialBodies++
					limitations = append(limitations, fmt.Sprintf("Partial source: %s#%s; later statements omitted.", sample.Path, sample.Name))
				}
				if used+len(sample.Body) > maxChars {
					omittedBodies++
					availability = append(availability, AvailabilityEntry{Path: sample.Path, Name: sample.Name, State: "body-not-in-packet"})
					limitations = append(limitations, fmt.Sprintf("Body omitted by budget: %s#%s.", sample.Path, sample.Name))
					continue
				}
				if sample.Completeness == "" {
					sample.Completeness = "complete-symbol"
				}
				availability = append(availability, AvailabilityEntry{Path: sample.Path, Name: sample.Name, State: sample.Completeness})
				if ro := byPath[sample.Path]; ro != nil {
					var callers []map[string]any
					for _, c := range ro.rec.Calls {
						if c.Callee == sample.Name {
							callers = append(callers, map[string]any{"caller": c.Caller, "line": c.LineStart})
							if len(callers) >= 8 {
								break
							}
						}
					}
					sample.IndexedCallers = callers
				}
				symbols = append(symbols, sample)
				used += len(sample.Body)
			}
			if !anyLeft {
				break
			}
		}
	}

	// Contract files ranking
	var contractRows []SnapshotFileRecord
	if cRows, err := db.Query(`SELECT body FROM snapshot_files`); err == nil {
		for cRows.Next() {
			var b string
			if cRows.Scan(&b) == nil {
				var r SnapshotFileRecord
				if json.Unmarshal([]byte(b), &r) == nil && r.Kind == "contract" {
					contractRows = append(contractRows, r)
				}
			}
		}
		cRows.Close()
	}

	symBodies := make([]string, len(symbols))
	for i, s := range symbols {
		symBodies[i] = s.Body
	}
	rankedContracts := rankContractEvidence(contractRows, symBodies, g.Task)
	contracts := []ContractEvidenceEntry{}
	contractChars := 0
	for i := 0; i < len(rankedContracts) && i < 3; i++ {
		rc := rankedContracts[i]
		limit := min(2500, 4000-contractChars)
		if limit <= 0 {
			break
		}
		body := rc.row.Source
		if len(body) > limit {
			body = body[:limit]
		}
		contractChars += len(body)
		comp := "prefix-only"
		if len(body) == len(rc.row.Source) {
			comp = "complete-file"
		}
		var sqlOwn map[string]any
		if rc.row.SQLEvidence != nil {
			decls := make([]indexer.SQLDeclaration, len(rc.row.SQLEvidence.Declarations))
			for j, d := range rc.row.SQLEvidence.Declarations {
				d.Excerpt = ""
				decls[j] = d
			}
			sqlOwn = map[string]any{
				"state":        rc.row.SQLEvidence.State,
				"scope":        rc.row.SQLEvidence.Scope,
				"declarations": decls,
			}
		}
		contracts = append(contracts, ContractEvidenceEntry{
			ID:             util.SHA256String(rc.row.Path + ":" + rc.row.Hash),
			Path:           rc.row.Path,
			SourceSha256:   rc.row.Hash,
			Body:           body,
			Completeness:   comp,
			RetrievalHints: rc.hints,
			Interpretation: "Literal resource or request-path match only; not proof of schema ownership, authorization or runtime behavior. Schema semantics require explicit validation.",
			SQLOwnership:   sqlOwn,
		})
	}
	if len(contracts) == 0 && len(contractRows) > 0 {
		limitations = append(limitations, "No contract matched observed literal resource calls or the request path. Dynamic references and server-side access policies remain unverified; common columns do not establish a relation.")
	}

	examples := limitations
	if len(examples) > 12 {
		examples = append(append([]string{}, limitations[:12]...), fmt.Sprintf("%d additional evidence limitations omitted from this packet. The complete project snapshot remains available; missing bodies do not establish behavior.", len(limitations)-12))
	}

	sourcePresence := make([]SourcePresenceEntry, len(records))
	for i, ro := range records {
		seen := map[string]bool{}
		var names []string
		for _, s := range ro.rec.Symbols {
			if !seen[s.Name] {
				seen[s.Name] = true
				names = append(names, s.Name)
			}
		}
		omitted := 0
		if len(names) > 64 {
			omitted = len(names) - 64
			names = names[:64]
		}
		sourcePresence[i] = SourcePresenceEntry{Path: ro.rec.Path, Names: names, OmittedNames: omitted}
	}

	sdkText := strings.Join(append([]string{g.Task}, symBodies...), "\n")
	sdkSel := indexer.SelectedFlutterContracts(&snap.SDKContracts, sdkText, 12, 3000)

	sqlRows := make([]indexer.SQLRowInput, len(contractRows))
	for i, r := range contractRows {
		sqlRows[i] = indexer.SQLRowInput{Path: r.Path, SQLEvidence: r.SQLEvidence}
	}
	authInv := indexer.AuthorizationInventory(sqlRows, symBodies)

	return &SnapshotEvidence{
		Symbols:                symbols,
		Contracts:              contracts,
		APIContracts:           sdkSel.Contracts,
		APIContractCoverage:    "declarations-with-bounded-sdk-reference",
		APIContractScope:       "Read-only, hash-pinned installed SDK declarations with bounded adjacent documentation and wrapper source where captured. References establish only their exact documented/wrapper behavior, not platform-channel behavior, current import availability, permission or cancellation guarantees. Never treat SDK paths as editable project owners.",
		APIContractLimitations: sdkSel.Limitations,
		Availability:           availability,
		SourcePresence:         sourcePresence,
		CallersInterpretation:  "Indexed same-file call-name matches only, not runtime reachability or dispatch proof. An empty list does not prove dead code.",
		Authorization:          authInv,
		Limitations:            examples,
		Coverage: map[string]any{
			"capturedBodies":      len(symbols),
			"omittedBodies":       omittedBodies,
			"partialBodies":       partialBodies,
			"importedCallMatches": importedCallMatches,
			"contractCandidates":  len(rankedContracts),
			"capturedContracts":   len(contracts),
			"limitationCount":     len(limitations),
			"limitationExamples":  min(len(limitations), 12),
		},
	}, nil
}

type rankedContract struct {
	row   SnapshotFileRecord
	score int
	hints map[string]any
}

func rankContractEvidence(rows []SnapshotFileRecord, bodies []string, request string) []rankedContract {
	words := util.Terms(request)
	resources := indexer.LiteralResources(bodies)
	refNames := map[string]bool{}
	for _, r := range resources {
		refNames[r.Name] = true
	}
	var out []rankedContract
	for _, row := range rows {
		var matched []string
		for name := range refNames {
			re := regexp2.MustCompile(`(?<![A-Za-z0-9_])`+regexp.QuoteMeta(name)+`(?![A-Za-z0-9_])`, regexp2.None)
			if ok, _ := re.MatchString(row.Source); ok {
				matched = append(matched, name)
			}
		}
		pathTerms := toStrSet(util.Terms(row.Path))
		var pathMatches []string
		for _, w := range words {
			if pathTerms[w] {
				pathMatches = append(pathMatches, w)
			}
		}
		var owned []indexer.LiteralResource
		if row.SQLEvidence != nil {
			for _, res := range resources {
				for _, decl := range row.SQLEvidence.Declarations {
					if indexer.OwnsResource(decl, res) {
						owned = append(owned, res)
						break
					}
				}
			}
		}
		score := len(owned)*30 + len(matched)*10 + len(pathMatches)*3
		if score > 0 && (row.SQLEvidence == nil || row.SQLEvidence.State != "parsed" || len(owned) > 0 || len(pathMatches) > 0) {
			out = append(out, rankedContract{
				row:   row,
				score: score,
				hints: map[string]any{"literalReferences": matched, "ownedResources": owned, "requestPathTerms": pathMatches},
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return out[i].row.Path < out[j].row.Path
	})
	return out
}

func toStrSet(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		m[s] = true
	}
	return m
}

func containsKey(m map[string]int, k string) bool {
	_, ok := m[k]
	return ok
}
