package graph

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
)

var (
	fbRatingsRe    = regexp.MustCompile(`(?i)\b(?:ratings?|feedback)\b`)
	fbViewVerbRe   = regexp.MustCompile(`(?i)\b(?:see|view|show|display|tile|menu|dashboard)\b`)
	fbRateLimitRe  = regexp.MustCompile(`(?i)\brate[\s_-]*limit`)
	fbMutationRe   = regexp.MustCompile(`(?i)\b(?:moderation|moderate|export|replies|respond)\b|\b(?:edit|delete|remove|reply to)\s+(?:(?:the|existing|user)\s+)?(?:ratings?|feedback)\b`)
	fbSourceExtRe  = regexp.MustCompile(`\.(dart|[cm]?[jt]sx?)$`)
	fbTestPathRe   = regexp.MustCompile(`(?:^|/)(?:test|tests)/`)
	fbNavSymRe     = regexp.MustCompile(`(?i)(?:build.*(?:Hub|Main|Location).*(?:Tile|Grid|Content|Tab)|MainMenu|HomePage|DashboardPage)`)
	fbAccessSymRe  = regexp.MustCompile(`AccessControlService|getCurrentAccess|AuthorizationService`)
	fbKeepSymRe    = regexp.MustCompile(`Hub|Tile|Grid|HomePage|Access|SuperAdmin`)
	fbNavBriefSym  = regexp.MustCompile(`Hub|Tile|Grid|HomePage`)
	fbFromTableRe  = regexp.MustCompile(`(?i)\.from\(\s*['"]([a-zA-Z_][a-zA-Z0-9_]*(?:rating|feedback)[a-zA-Z0-9_]*|ratings?|feedback)['"]\s*\)`)
	fbOpRe         = regexp.MustCompile(`\.(upsert|insert|select|update|delete)\s*\(`)
	fbColRe        = regexp.MustCompile(`['"]([a-z_][a-z0-9_]*)['"]\s*:`)
	fbCommentRe    = regexp.MustCompile(`^\s*(?://|\*)`)
)

func IsFeedbackView(task string) bool {
	return fbRatingsRe.MatchString(task) &&
		fbViewVerbRe.MatchString(task) &&
		!fbRateLimitRe.MatchString(task) &&
		!fbMutationRe.MatchString(task)
}

type feedbackSourceData struct {
	text string
	hash string
}

func readFeedbackSource(root, file string) *feedbackSourceData {
	real, err := filepath.EvalSymlinks(file)
	if err != nil {
		return nil
	}
	if !util.Inside(root, real) {
		return nil
	}
	rel, err := filepath.Rel(root, real)
	if err != nil || !fbSourceExtRe.MatchString(rel) {
		return nil
	}
	st, err := os.Stat(real)
	if err != nil || st.Size() > 512*1024 {
		return nil
	}
	raw, err := os.ReadFile(real)
	if err != nil {
		return nil
	}
	return &feedbackSourceData{text: string(raw), hash: util.SHA256Hex(raw)}
}

type FeedbackTarget struct {
	File    string
	Row     SymbolRow
	Role    string
	Symbols []SymbolRow
}

type FeedbackEvidenceResult struct {
	Kind        string
	Target      string
	Targets     []FeedbackTarget
	References  []model.ReferenceEvidence
	Tables      []string
	Questions   []string
	Warnings    []string
	Summary     string
	NonGoals    []string
	Assumptions []string
}

func FeedbackEvidence(db *sql.DB, root, task string, rows []SymbolRow, relatedProjects []string) *FeedbackEvidenceResult {
	if !IsFeedbackView(task) {
		return nil
	}
	grouped := map[string][]SymbolRow{}
	for _, r := range rows {
		grouped[r.FilePath] = append(grouped[r.FilePath], r)
	}
	type fileGroup struct {
		file string
		syms []SymbolRow
	}
	var navGroups []fileGroup
	var accessGroups []fileGroup
	for f, syms := range grouped {
		isNav := false
		isAcc := false
		for _, s := range syms {
			if fbNavSymRe.MatchString(s.SymbolName) {
				isNav = true
			}
			if fbAccessSymRe.MatchString(s.SymbolName) {
				isAcc = true
			}
		}
		if !fbTestPathRe.MatchString(filepath.ToSlash(f)) && isNav {
			navGroups = append(navGroups, fileGroup{f, syms})
		}
		if isAcc {
			accessGroups = append(accessGroups, fileGroup{f, syms})
		}
	}
	sort.Slice(navGroups, func(i, j int) bool {
		aHome := strings.HasSuffix(filepath.ToSlash(navGroups[i].file), "/home.dart")
		bHome := strings.HasSuffix(filepath.ToSlash(navGroups[j].file), "/home.dart")
		if aHome != bHome {
			return aHome
		}
		return navGroups[i].file < navGroups[j].file
	})
	if len(navGroups) > 2 {
		navGroups = navGroups[:2]
	}
	sort.Slice(accessGroups, func(i, j int) bool { return accessGroups[i].file < accessGroups[j].file })
	if len(accessGroups) > 1 {
		accessGroups = accessGroups[:1]
	}

	navSet := map[string]bool{}
	for _, g := range navGroups {
		navSet[g.file] = true
	}
	seenTarget := map[string]bool{}
	var targets []FeedbackTarget
	for _, g := range append(navGroups, accessGroups...) {
		if seenTarget[g.file] {
			continue
		}
		seenTarget[g.file] = true
		if readFeedbackSource(root, g.file) == nil {
			continue
		}
		role := "authorization"
		if navSet[g.file] {
			role = "navigation"
		}
		var kept []SymbolRow
		for _, s := range g.syms {
			if fbKeepSymRe.MatchString(s.SymbolName) {
				kept = append(kept, s)
				if len(kept) >= 8 {
					break
				}
			}
		}
		targets = append(targets, FeedbackTarget{File: g.file, Row: g.syms[0], Role: role, Symbols: kept})
	}

	var references []model.ReferenceEvidence
	var warnings []string
	rootSeen := map[string]bool{root: true}
	roots := []string{root}
	for _, rp := range relatedProjects {
		if !rootSeen[rp] {
			rootSeen[rp] = true
			roots = append(roots, rp)
		}
	}
	if len(relatedProjects) > 8 {
		warnings = append(warnings, "Workspace evidence limited to eight registered projects.")
	}
	if len(roots) > 8 {
		roots = roots[:8]
	}

	for _, proj := range roots {
		prefix := proj + string(filepath.Separator)
		cRows, err := db.Query(`SELECT file_path,symbol_name,line_start FROM symbol_locations WHERE substr(file_path,1,?)=? AND (lower(symbol_name) LIKE ? OR lower(symbol_name) LIKE ?) ORDER BY file_path,line_start LIMIT 100`, len(prefix), prefix, "%rating%", "%feedback%")
		if err != nil {
			continue
		}
		var cands []SymbolRow
		for cRows.Next() {
			var sr SymbolRow
			if err := cRows.Scan(&sr.FilePath, &sr.SymbolName, &sr.LineStart); err == nil {
				cands = append(cands, sr)
			}
		}
		cRows.Close()

		fileSeen := map[string]bool{}
		var candFiles []string
		for _, c := range cands {
			if !fileSeen[c.FilePath] {
				fileSeen[c.FilePath] = true
				candFiles = append(candFiles, c.FilePath)
				if len(candFiles) >= 3 {
					break
				}
			}
		}
		for _, f := range candFiles {
			data := readFeedbackSource(proj, f)
			if data == nil {
				continue
			}
			lines := strings.Split(data.text, "\n")
			var facts []model.FeedbackFact
			for idx, line := range lines {
				if fbCommentRe.MatchString(line) {
					continue
				}
				m := fbFromTableRe.FindStringSubmatch(line)
				if m == nil {
					continue
				}
				end := min(len(lines), idx+10)
				nearby := strings.Join(lines[idx:end], "\n")
				op := "query"
				if om := fbOpRe.FindStringSubmatch(nearby); om != nil {
					op = om[1]
				}
				colSeen := map[string]bool{}
				cols := []string{}
				for _, cm := range fbColRe.FindAllStringSubmatch(nearby, -1) {
					if !colSeen[cm[1]] {
						colSeen[cm[1]] = true
						cols = append(cols, cm[1])
					}
				}
				dup := false
				for _, ex := range facts {
					if ex.Table == m[1] && ex.Operation == op {
						dup = true
						break
					}
				}
				if !dup {
					facts = append(facts, model.FeedbackFact{Table: m[1], Operation: op, Columns: cols, Line: idx + 1})
				}
			}
			if len(facts) == 0 {
				continue
			}
			if len(facts) > 8 {
				facts = facts[:8]
			}
			var syms []model.SymbolRef
			for _, c := range cands {
				if c.FilePath == f {
					syms = append(syms, model.SymbolRef{Name: c.SymbolName, Line: c.LineStart})
					if len(syms) >= 8 {
						break
					}
				}
			}
			relPath, _ := filepath.Rel(proj, f)
			references = append(references, model.ReferenceEvidence{
				Project:     proj,
				ProjectName: filepath.Base(proj),
				File:        f,
				Path:        filepath.ToSlash(relPath),
				ReadOnly:    proj != root,
				Hash:        data.hash,
				Symbols:     syms,
				Facts:       facts,
				Evidence:    "bounded-source-observation; database schema and permissions unverified",
			})
		}
	}

	target := filepath.Base(root)
	tableSeen := map[string]bool{}
	tables := []string{}
	for _, ref := range references {
		for _, fc := range ref.Facts {
			if !tableSeen[fc.Table] {
				tableSeen[fc.Table] = true
				tables = append(tables, fc.Table)
			}
		}
	}

	questions := []string{}
	hasNav := false
	for _, t := range targets {
		if t.Role == "navigation" {
			hasNav = true
			break
		}
	}
	if !hasNav {
		questions = append(questions, fmt.Sprintf("Which indexed menu or dashboard in %s should expose ratings and feedback? The current index has no navigation entry point.", target))
	}
	if len(tables) == 0 {
		questions = append(questions, "Where is the existing ratings/feedback storage indexed? No storage contract was observed in the registered projects.")
	}
	warnings = append(warnings, "Source queries establish table usage, not deployed schema, foreign keys, row-level policies or permission correctness. Verify those before implementation.")

	return &FeedbackEvidenceResult{
		Kind:       "feedback-read-view",
		Target:     target,
		Targets:    targets,
		References: references,
		Tables:     tables,
		Questions:  questions,
		Warnings:   warnings,
		Summary:    fmt.Sprintf("Add a ratings and feedback entry to %s's existing menu so authorized admins can view submissions already collected from users. Keep submission behavior unchanged.", target),
		NonGoals: []string{
			"No new rating submission flow, moderation, replies, exports or analytics unless separately requested.",
			"Reference projects remain read-only; changing their code requires a separate approved roadmap.",
		},
		Assumptions: []string{
			"Proposed first version is read-only and scoped to the authenticated admin's organization/brand.",
			"Proposed defaults: a paginated list, newest first where timestamps exist, with loading, empty, error and retry states. Product approval is still required.",
		},
	}
}

func FeedbackReferenceFresh(ref model.ReferenceEvidence) bool {
	data := readFeedbackSource(ref.Project, ref.File)
	return data != nil && data.hash == ref.Hash
}

func BuildFeedbackPlan(g model.Graph) *model.Plan {
	if util.NeedsScopePlanning(g.Task) {
		return nil
	}
	if g.Brief == nil || g.Brief.Kind != "feedback-read-view" || g.Relevance != "supported" {
		return nil
	}
	var nav, acc *model.GraphNode
	for i := range g.Nodes {
		if g.Nodes[i].Role == "navigation" && nav == nil {
			nav = &g.Nodes[i]
		}
		if g.Nodes[i].Role == "authorization" && acc == nil {
			acc = &g.Nodes[i]
		}
	}
	if nav == nil || len(g.Brief.Tables) == 0 {
		return nil
	}
	refParts := make([]string, 0, len(g.ReferenceEvidence))
	for _, r := range g.ReferenceEvidence {
		line := 1
		if len(r.Facts) > 0 {
			line = r.Facts[0].Line
		}
		refParts = append(refParts, fmt.Sprintf("%s/%s:%d", r.ProjectName, r.Path, line))
	}
	reference := strings.Join(refParts, "; ")
	stores := strings.Join(g.Brief.Tables, ", ")
	target := g.Brief.Target

	var navSymParts []string
	for _, s := range nav.Symbols {
		if fbNavBriefSym.MatchString(s.Name) {
			navSymParts = append(navSymParts, fmt.Sprintf("%s:%d", s.Name, s.Line))
			if len(navSymParts) >= 3 {
				break
			}
		}
	}
	navSymbols := strings.Join(navSymParts, ", ")

	requirements := []model.Requirement{
		{ID: "R1", Text: fmt.Sprintf("Expose existing ratings and feedback from the %s menu", target), Acceptance: "An authorized admin can open a Ratings & feedback tile, view existing submissions and return to the original menu. Existing navigation and submission flows continue to work."},
		{ID: "R2", Text: "Reuse the existing submission data without changing its meaning", Acceptance: fmt.Sprintf("Read the observed %s contract. Confirm identifiers and relationships before joining records; preserve rating-only and feedback-only submissions and prevent duplicate rows. Do not introduce a second submission store.", stores)},
		{ID: "R3", Text: "Enforce admin authorization and organization isolation at the data boundary", Acceptance: "The backend rejects unauthenticated, unauthorized and other-organization reads, including forged route/query identifiers. UI visibility is not authorization. Do not put service-role credentials in the client."},
		{ID: "R4", Text: "Provide bounded, resilient and accessible browsing", Acceptance: "Use bounded pagination and stable ordering; cover loading, no feedback, partial/null data, fetch failure, retry and session expiry. Switching account or organization must clear stale results. Long feedback must wrap on narrow screens."},
		{ID: "R5", Text: "Preserve existing behavior and verify release safety", Acceptance: "Run data-mapping, permission-isolation and navigation/widget regression tests. Record actual results, review any policy migration and rollback, and keep Security and Code Review checks pending until evidence exists."},
	}
	refs := []string{nav.Path}
	accDecision := "No dedicated authorization owner was established. Resolve the existing identity/role boundary before implementing data access."
	accTaskDetail := "Reuse the verified identity boundary; default to denial when identity or permissions are unavailable."
	if acc != nil {
		refs = append(refs, acc.Path)
		accDecision = fmt.Sprintf("Reuse %s for identity/role context. Verify its fail-closed behavior; client access flags cannot grant database access.", acc.Path)
		accTaskDetail = fmt.Sprintf("Use the identity context from %s; reject missing/unauthorized context and clear stale results on identity changes.", acc.Path)
	}
	decisions := append([]string{
		fmt.Sprintf("Navigation owner: %s (%s). Reuse its existing tile/navigation pattern for a Ratings & feedback destination; choose the exact placement during design approval.", nav.Path, navSymbols),
		fmt.Sprintf("Observed data source: %s. Source code queries %s; these are observations, not proof that a cross-project foreign key or RLS policy exists.", reference, stores),
		"Create one scoped read service and one presentation component only if equivalent indexed owners do not already exist. Keep query/mapping logic out of the menu widget. Select only necessary fields; use stable pagination and avoid per-row queries.",
		accDecision,
		"Trace submission -> order/resource -> organization ownership from schema evidence. Never reuse the submitting user_id filter as the admin authorization rule. Add only the minimum reviewed read policy or authenticated endpoint if existing permissions cannot serve this view.",
		"No new submissions table, new authentication system or new package is assumed. Database changes are conditional on verified schema/policy gaps, not an unconditional migration.",
	}, g.Brief.NonGoals...)
	risks := append(append([]string{}, g.Brief.Assumptions...),
		"Open evidence: deployed columns, ownership joins, index/query plan and RLS policies require verification; do not invent their definitions.",
		"Existing source may have stale indexed symbols; expand the cited implementation before editing.",
	)
	design := &model.Design{
		Summary:    fmt.Sprintf("Extend %s with a read-only feedback view: existing menu -> scoped read service -> existing feedback storage. Reuse existing submission contracts; authorize reads on the backend.", target),
		References: refs,
		Decisions:  decisions,
		Risks:      risks,
	}
	tasks := []model.Task{
		{ID: "T1", Title: "Confirm the shared data contract and permission boundary", DependsOn: []string{}, Requirements: []string{"R2", "R3"}, State: "pending", Details: []string{
			fmt.Sprintf("Inspect only the cited submission functions in %s; record table fields, identity keys and optional fields.", reference),
			"Obtain schema/policy evidence for the ownership join and allowed admin roles. Treat missing evidence as a blocker for data access, not a reason to ask the user to repeat the feature.",
			"Specify projection, pagination/order key and behavior for partial rows. Identify existing service equivalents before proposing new files.",
		}},
		{ID: "T2", Title: "Implement the authorized, scoped feedback read service", DependsOn: []string{"T1"}, Requirements: []string{"R2", "R3", "R4"}, State: "pending", Details: []string{
			fmt.Sprintf("Reuse %s; implement the verified projection/mapping and bounded pagination in one service owner.", stores),
			accTaskDetail,
			"If verified policies cannot support the read, prepare a least-privilege backend policy/endpoint with rollback in the owning backend project; obtain scope approval before editing that project.",
			"Add service tests for mixed/partial submissions, duplicate prevention, stable pages, malformed data and denied access.",
		}},
		{ID: "T3", Title: "Build the feedback screen and connect the menu tile", DependsOn: []string{"T2"}, Requirements: []string{"R1", "R4"}, State: "pending", Details: []string{
			fmt.Sprintf("Integrate at %s using %s. Keep the tile consistent with the existing menu and gate it by the verified permission.", nav.Path, navSymbols),
			"Use the single read service; render rating and feedback without enabling mutation. Handle loading, empty, error/retry and session expiry states.",
			"Cancel/ignore obsolete requests after navigation or organization changes. Add widget tests for tile navigation, narrow screens and long feedback.",
		}},
		{ID: "T4", Title: "Verify isolation, regressions and deployment readiness", DependsOn: []string{"T3"}, Requirements: []string{"R1", "R2", "R3", "R4", "R5"}, State: "pending", Details: []string{
			"Test authorized reads and actual backend denial for anonymous, wrong-role and other-organization requests, including forged IDs.",
			"Check that the original user submission flow still works and that no reference-project source was modified.",
			"Run the project's existing analyzer/build and targeted tests. Record commands, results and unresolved gaps; never convert unrun checks into passing scores.",
			"Review schema/policy rollout and rollback if changed, and complete the separate Security and Code Review checklists with cited evidence.",
		}},
	}
	return &model.Plan{Requirements: requirements, Design: design, Tasks: tasks}
}
