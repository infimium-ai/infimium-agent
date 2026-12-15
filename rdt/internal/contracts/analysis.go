package contracts

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/infimium-ai/infimium-agent/rdt/internal/gitinfo"
	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
	_ "modernc.org/sqlite"
)

var (
	renameOrCopyRe = regexp.MustCompile(`[RC]`)
	testFileRe     = regexp.MustCompile(`(?:^|/)(?:test|tests|__tests__)/|[._](?:test|spec)\.`)
	entrypointRe   = regexp.MustCompile(`(?:^|/)(?:main|index|server|app)\.[^.]+$`)
	migrationRe    = regexp.MustCompile(`migration|\.sql$`)
)

type WorkingChangesResult struct {
	Available  bool                `json:"available"`
	Changes    []gitinfo.GitChange `json:"changes"`
	Limitation string              `json:"limitation,omitempty"`
}

func WorkingChanges(root string, base *string) WorkingChangesResult {
	raw, err := gitinfo.GitRead(root, []string{"status", "--porcelain=v1", "-z", "--untracked-files=all"}, 5000)
	if err != nil {
		return WorkingChangesResult{
			Available:  false,
			Changes:    []gitinfo.GitChange{},
			Limitation: "Git state unavailable; scope and release risk cannot be verified.",
		}
	}
	tokens := strings.Split(raw, "\x00")
	var changes []gitinfo.GitChange
	for i := 0; i < len(tokens); i++ {
		if len(tokens[i]) < 4 {
			continue
		}
		status := tokens[i][:2]
		p := tokens[i][3:]
		changes = append(changes, gitinfo.GitChange{Status: status, Path: p})
		if renameOrCopyRe.MatchString(status) && i+1 < len(tokens) {
			i++
			if tokens[i] != "" {
				changes = append(changes, gitinfo.GitChange{Status: "D ", Path: tokens[i]})
			}
		}
	}
	if base != nil && *base != "" {
		committed, err := gitinfo.CommittedChanges(root, *base)
		if err != nil {
			return WorkingChangesResult{
				Available:  false,
				Changes:    []gitinfo.GitChange{},
				Limitation: "Git state unavailable; scope and release risk cannot be verified.",
			}
		}
		changes = append(changes, committed...)
	}
	byPath := map[string]gitinfo.GitChange{}
	order := []string{}
	for _, c := range changes {
		if _, exists := byPath[c.Path]; !exists {
			order = append(order, c.Path)
		}
		byPath[c.Path] = c
	}
	dedup := make([]gitinfo.GitChange, len(order))
	for i, p := range order {
		dedup[i] = byPath[p]
	}
	return WorkingChangesResult{Available: true, Changes: dedup}
}

func SourceSnapshot(m *model.Map) *string {
	state := WorkingChanges(m.Project, m.ApprovalBase)
	if !state.Available {
		return nil
	}
	pathSet := map[string]bool{}
	for _, n := range m.Graph.Nodes {
		pathSet[n.Path] = true
	}
	for _, c := range state.Changes {
		pathSet[c.Path] = true
	}
	if m.VerificationContract != nil {
		for _, f := range m.VerificationContract.Files {
			pathSet[f] = true
		}
		for _, a := range m.VerificationContract.APIs {
			pathSet[a.Path] = true
		}
		for _, s := range m.VerificationContract.Symbols {
			pathSet[s.Path] = true
		}
	}
	if len(pathSet) > 1000 {
		return nil
	}
	paths := make([]string, 0, len(pathSet))
	for p := range pathSet {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	metaBytes, _ := json.Marshal(map[string]any{
		"head":         gitinfo.GitHead(m.Project),
		"changes":      state.Changes,
		"requirements": m.Requirements,
		"tasks":        m.Tasks,
		"contract":     m.VerificationContract,
		"guardrails":   m.Guardrails,
		"reviewEpoch":  m.ReviewEpoch,
	})
	h := sha256.New()
	h.Write(metaBytes)
	for _, p := range paths {
		file := filepath.Join(m.Project, p)
		h.Write([]byte(p))
		if _, err := os.Stat(file); os.IsNotExist(err) {
			h.Write([]byte("missing"))
			continue
		}
		real, err := filepath.EvalSymlinks(file)
		if err != nil || !util.Within(m.Project, real) {
			return nil
		}
		st, err := os.Stat(real)
		if err != nil || !st.Mode().IsRegular() || st.Size() > 2_000_000 {
			return nil
		}
		raw, err := os.ReadFile(real)
		if err != nil {
			return nil
		}
		h.Write(raw)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	return &sum
}

func AnalyzeMap(m *model.Map, dbPath string, projects []string) map[string]any {
	if len(projects) == 0 {
		projects = []string{m.Project}
	}
	limitations := append([]string{}, m.Graph.Warnings...)
	state := WorkingChanges(m.Project, m.ApprovalBase)
	if !state.Available {
		limitations = append(limitations, state.Limitation)
	}

	type symLoc struct {
		filePath   string
		symbolName string
		lineStart  int
	}
	var rows []symLoc
	edges := []model.GraphEdge{}
	available := false
	truncated := false

	if _, err := os.Stat(dbPath); err == nil {
		if db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro"); err == nil {
			tables := map[string]bool{}
			if tRows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table'`); err == nil {
				for tRows.Next() {
					var name string
					if tRows.Scan(&name) == nil {
						tables[name] = true
					}
				}
				tRows.Close()
			}
			readErr := false
			if tables["symbol_locations"] {
				prefix := m.Project + "/"
				if sRows, err := db.Query(`SELECT file_path,symbol_name,line_start FROM symbol_locations WHERE substr(file_path,1,?)=? ORDER BY file_path,symbol_name LIMIT 20001`, len(prefix), prefix); err == nil {
					for sRows.Next() {
						var sl symLoc
						if sRows.Scan(&sl.filePath, &sl.symbolName, &sl.lineStart) == nil {
							rows = append(rows, sl)
						}
					}
					sRows.Close()
					if len(rows) > 20000 {
						truncated = true
						rows = rows[:20000]
					}
					available = true
				} else {
					readErr = true
				}
			}
			if tables["file_imports"] {
				seenEdge := map[string]bool{}
				maxN := min(len(m.Graph.Nodes), 40)
				for _, node := range m.Graph.Nodes[:maxN] {
					if eRows, err := db.Query(`SELECT source_file,imported_file FROM file_imports WHERE source_file=? OR imported_file=? LIMIT 501`, node.File, node.File); err == nil {
						for eRows.Next() {
							var src, dst string
							if eRows.Scan(&src, &dst) != nil {
								continue
							}
							srcOK, dstOK := false, false
							for _, root := range projects {
								if util.Within(root, src) {
									srcOK = true
								}
								if util.Within(root, dst) {
									dstOK = true
								}
							}
							if !srcOK || !dstOK {
								continue
							}
							key := src + ":" + dst
							if !seenEdge[key] {
								seenEdge[key] = true
								edges = append(edges, model.GraphEdge{From: src, To: dst, Kind: "indexed-import"})
							}
						}
						eRows.Close()
					} else {
						readErr = true
					}
				}
			}
			if readErr {
				limitations = append(limitations, "Index schema could not be read completely.")
				available = false
			}
			db.Close()
		}
	}

	if !available {
		limitations = append(limitations, "Symbol index unavailable.")
	}
	if truncated {
		limitations = append(limitations, "Repository map limited to 20,000 indexed symbols.")
	}
	limitations = append(limitations,
		"Import reach is bounded to one hop; dynamic routes, schema consumers and package contracts are not inferred.",
		"Index freshness and semantic suitability are not established by reference coverage.",
	)

	fileSet := map[string]bool{}
	files := []string{}
	for _, r := range rows {
		rel, err := filepath.Rel(m.Project, r.filePath)
		if err != nil {
			continue
		}
		relSlash := filepath.ToSlash(rel)
		if !fileSet[relSlash] {
			fileSet[relSlash] = true
			files = append(files, relSlash)
		}
	}

	var references []string
	if m.Design != nil {
		references = m.Design.References
	}
	resolved := []string{}
	unresolved := []string{}
	for _, ref := range references {
		_, stErr := os.Stat(filepath.Join(m.Project, ref))
		if fileSet[ref] && stErr == nil {
			resolved = append(resolved, ref)
		} else {
			unresolved = append(unresolved, ref)
		}
	}
	coverage := 0
	if len(references) > 0 {
		coverage = (len(resolved) * 100) / len(references)
	}

	connTestSet := map[string]bool{}
	connectedTests := []string{}
	for _, e := range edges {
		for _, f := range []string{e.From, e.To} {
			if util.Within(m.Project, f) {
				rel, err := filepath.Rel(m.Project, f)
				if err == nil {
					relSlash := filepath.ToSlash(rel)
					if testFileRe.MatchString(relSlash) && !connTestSet[relSlash] {
						connTestSet[relSlash] = true
						connectedTests = append(connectedTests, relSlash)
					}
				}
			}
		}
	}

	changes := state.Changes
	budget := model.Guardrails{MaxFiles: 20, ForbiddenPaths: []string{}}
	if m.Guardrails != nil {
		budget = *m.Guardrails
		if budget.ForbiddenPaths == nil {
			budget.ForbiddenPaths = []string{}
		}
	}
	violations := []string{}
	for _, c := range changes {
		for _, fp := range budget.ForbiddenPaths {
			trimmed := strings.TrimSuffix(fp, "/")
			if c.Path == fp || strings.HasPrefix(c.Path, trimmed+"/") {
				violations = append(violations, "Forbidden path touched: "+c.Path)
				break
			}
		}
	}
	if len(changes) > budget.MaxFiles {
		violations = append(violations, "Changed-file count exceeds budget: "+strconv.Itoa(len(changes))+"/"+strconv.Itoa(budget.MaxFiles))
	}
	migrations := []string{}
	for _, c := range changes {
		if migrationRe.MatchString(c.Path) {
			migrations = append(migrations, c.Path)
		}
	}

	var risk any
	if state.Available && available {
		testPenalty := 25
		if len(connectedTests) > 0 {
			testPenalty = 0
		}
		score := len(changes)*2 + len(edges) + len(migrations)*15 + testPenalty + len(violations)*25
		if score > 100 {
			score = 100
		}
		risk = score
	}

	modSet := map[string]bool{}
	modules := []string{}
	entrypoints := []string{}
	for _, f := range files {
		mod := strings.SplitN(f, "/", 2)[0]
		if !modSet[mod] {
			modSet[mod] = true
			modules = append(modules, mod)
		}
		if entrypointRe.MatchString(f) {
			entrypoints = append(entrypoints, f)
		}
	}

	existingArch := make([]map[string]any, len(m.Graph.Nodes))
	for i, n := range m.Graph.Nodes {
		existingArch[i] = map[string]any{"path": n.Path, "symbols": n.Symbols}
	}
	crossProjectEdges := []model.GraphEdge{}
	for _, e := range edges {
		if !util.Within(m.Project, e.From) || !util.Within(m.Project, e.To) {
			crossProjectEdges = append(crossProjectEdges, e)
		}
	}
	testGapCandidates := []string{}
	for _, n := range m.Graph.Nodes {
		if testFileRe.MatchString(n.Path) {
			continue
		}
		linked := false
		for _, e := range edges {
			if (e.From == n.File && testFileRe.MatchString(e.To)) || (e.To == n.File && testFileRe.MatchString(e.From)) {
				linked = true
				break
			}
		}
		if !linked {
			testGapCandidates = append(testGapCandidates, n.Path)
		}
	}
	recentChanges := changes
	if len(recentChanges) > 20 {
		recentChanges = recentChanges[:20]
	}
	guardState := "within-budget"
	if !state.Available {
		guardState = "unknown"
	} else if len(violations) > 0 {
		guardState = "violated"
	}
	reported := 0
	for _, t := range m.Tasks {
		if t.State == "reported-complete" {
			reported++
		}
	}

	limSeen := map[string]bool{}
	uniqueLims := []string{}
	for _, l := range limitations {
		if !limSeen[l] {
			limSeen[l] = true
			uniqueLims = append(uniqueLims, l)
		}
	}

	return map[string]any{
		"computedAt": time.Now().UnixMilli(),
		"grounding": map[string]any{
			"score":      coverage,
			"resolved":   len(resolved),
			"total":      len(references),
			"label":      "Indexed file-reference coverage, not semantic correctness",
			"unresolved": unresolved,
		},
		"repo_map": map[string]any{
			"files":                files,
			"modules":              modules,
			"entrypointCandidates": entrypoints,
			"recentChanges":        recentChanges,
			"hotFiles":             gitinfo.HistoricalHotFiles(m.Project),
		},
		"architecture_map": map[string]any{
			"existing":            existingArch,
			"connections":         edges,
			"proposedIntegration": m.Design,
			"distinction":         "Existing indexed structure and proposed design are separate; proposals are not existing code.",
		},
		"impact_analysis": map[string]any{
			"edges":             edges,
			"crossProjectEdges": crossProjectEdges,
			"interpretation":    "Observed dependency reach, not proof of a runtime contract break.",
		},
		"test_gap": map[string]any{
			"connectedTests": connectedTests,
			"candidates":     testGapCandidates,
			"limitation":     "No indexed test link is not proof of missing coverage; tests have not been executed by this analysis.",
		},
		"release_risk": map[string]any{
			"score":        risk,
			"label":        "Heuristic risk, higher is worse; not release approval",
			"changedFiles": len(changes),
			"graphEdges":   len(edges),
			"migrations":   migrations,
		},
		"guardrails": map[string]any{
			"maxFiles":       budget.MaxFiles,
			"forbiddenPaths": budget.ForbiddenPaths,
			"violations":     violations,
			"state":          guardState,
			"enforcement":    "Blocks verification/handoff inside Infimium, not external editor writes.",
		},
		"goal": map[string]any{
			"outcome":    m.Title,
			"acceptance": m.Requirements,
			"reported":   reported,
			"total":      len(m.Tasks),
		},
		"limitations": uniqueLims,
	}
}
