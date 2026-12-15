package planning

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
)

type DraftNewFile struct {
	Path    string `json:"path"`
	Purpose string `json:"purpose"`
}

type DraftStep struct {
	Stage    string         `json:"stage"`
	Title    string         `json:"title"`
	FileIDs  []string       `json:"fileIds"`
	NewFiles []DraftNewFile `json:"newFiles"`
	Actions  []string       `json:"actions"`
}

type DraftPlan struct {
	Requirements []struct {
		Text       string `json:"text"`
		Acceptance string `json:"acceptance"`
	} `json:"requirements"`
	Design struct {
		Summary   string   `json:"summary"`
		Decisions []string `json:"decisions"`
		Risks     []string `json:"risks"`
	} `json:"design"`
	Steps []DraftStep `json:"steps"`
}

var (
	supaMigrationRe = regexp.MustCompile(`^supabase/migrations/[^/]+\.sql$`)
	retryAfterRe    = regexp.MustCompile(`(?i)retry.after`)
	atomicConcurRe  = regexp.MustCompile(`(?i)atomic|concurren`)
	pgSqlRpcRe      = regexp.MustCompile(`(?i)Postgres|SQL|\bRPC\b`)
)

func EvidenceCatalog(g model.Graph) []model.CatalogFile {
	var nodes []model.GraphNode
	for _, n := range g.Nodes {
		if g.Intent == "rate-limiting" && EndpointExcluded(g.Task, n.Path) {
			continue
		}
		nodes = append(nodes, n)
	}
	if g.DesignBrief != "" {
		sort.SliceStable(nodes, func(i, j int) bool {
			pi := strings.Index(g.DesignBrief, nodes[i].Path)
			pj := strings.Index(g.DesignBrief, nodes[j].Path)
			if pi < 0 {
				pi = 1 << 30
			}
			if pj < 0 {
				pj = 1 << 30
			}
			return pi < pj
		})
	}
	if len(nodes) > 16 {
		nodes = nodes[:16]
	}
	maxSyms := 8
	if g.PlanningSnapshot != nil {
		maxSyms = 20
	}
	out := make([]model.CatalogFile, len(nodes))
	for i, n := range nodes {
		syms := n.Symbols
		if len(syms) > maxSyms {
			syms = syms[:maxSyms]
		}
		facts := n.Facts
		if facts == nil {
			facts = []model.SourceFact{}
		}
		out[i] = model.CatalogFile{
			ID:      "F" + strconv.Itoa(i+1),
			Path:    n.Path,
			Kind:    n.EvidenceKind,
			Facts:   facts,
			Symbols: syms,
		}
	}
	return out
}

func CompilePlan(draft DraftPlan, g model.Graph, catalog []model.CatalogFile) (*model.Plan, error) {
	if len(catalog) == 0 {
		catalog = EvidenceCatalog(g)
	}
	if len(catalog) == 0 {
		return nil, errors.New("Indexed file evidence is required.")
	}
	if len(draft.Requirements) < 2 || len(draft.Requirements) > 4 {
		return nil, errors.New("Draft must contain 2-4 requirements.")
	}
	if len(draft.Design.Summary) < 10 || len(draft.Design.Summary) > 2000 || len(draft.Design.Decisions) < 2 || len(draft.Design.Decisions) > 8 || len(draft.Design.Risks) < 1 || len(draft.Design.Risks) > 8 {
		return nil, errors.New("Draft design violates bounds.")
	}
	if len(draft.Steps) < 2 || len(draft.Steps) > 5 {
		return nil, errors.New("Draft must contain 2-5 steps.")
	}

	byID := map[string]string{}
	catalogPaths := map[string]bool{}
	for _, f := range catalog {
		byID[f.ID] = f.Path
		catalogPaths[f.Path] = true
	}
	stageOrder := map[string]int{"foundation": 0, "storage": 1, "shared": 2, "implementation": 3}
	steps := append([]DraftStep{}, draft.Steps...)
	for _, s := range steps {
		if _, ok := stageOrder[s.Stage]; !ok {
			return nil, fmt.Errorf("Invalid step stage: %s", s.Stage)
		}
		if len(s.Title) < 3 || len(s.Title) > 180 || len(s.Actions) < 1 || len(s.Actions) > 5 || len(s.FileIDs) > 4 || len(s.NewFiles) > 3 {
			return nil, errors.New("Draft step violates bounds.")
		}
		for _, id := range s.FileIDs {
			if _, ok := byID[id]; !ok {
				return nil, fmt.Errorf("Unknown fileId: %s", id)
			}
		}
	}
	sort.SliceStable(steps, func(i, j int) bool {
		return stageOrder[steps[i].Stage] < stageOrder[steps[j].Stage]
	})

	refSeen := map[string]bool{}
	var references []string
	for _, s := range steps {
		for _, id := range s.FileIDs {
			p := byID[id]
			if !refSeen[p] {
				refSeen[p] = true
				references = append(references, p)
			}
		}
	}
	if len(references) == 0 {
		return nil, errors.New("Select at least one evidence file ID for integration.")
	}

	hasSupabase := false
	hasSupabaseFunctions := false
	for _, n := range g.Nodes {
		if strings.HasPrefix(n.Path, "supabase/") {
			hasSupabase = true
		}
		if strings.HasPrefix(n.Path, "supabase/functions/") {
			hasSupabaseFunctions = true
		}
	}

	proposed := map[string]bool{}
	titles := map[string]bool{}
	for _, s := range steps {
		title := strings.ToLower(strings.TrimSpace(s.Title))
		if titles[title] {
			return nil, errors.New("Duplicate task responsibilities: use one task per responsibility.")
		}
		titles[title] = true
		if s.Stage == "implementation" && len(s.FileIDs) == 0 {
			return nil, errors.New("Implementation steps must select existing file IDs.")
		}
		for _, f := range s.NewFiles {
			if !util.SafeProposedPath(f.Path) {
				return nil, errors.New("Proposed files must be safe project-relative source paths.")
			}
			if catalogPaths[f.Path] {
				return nil, errors.New("An existing evidence file cannot be declared NEW.")
			}
			if proposed[f.Path] {
				return nil, errors.New("Define each proposed file in one task; reuse it in later tasks.")
			}
			proposed[f.Path] = true
			if s.Stage == "storage" && hasSupabase && !supaMigrationRe.MatchString(f.Path) {
				return nil, errors.New("Supabase storage definitions belong in a NEW supabase/migrations/*.sql file.")
			}
		}
	}

	requirements := make([]model.Requirement, len(draft.Requirements))
	reqIDs := make([]string, len(draft.Requirements))
	for i, r := range draft.Requirements {
		id := "R" + strconv.Itoa(i+1)
		requirements[i] = model.Requirement{ID: id, Text: r.Text, Acceptance: r.Acceptance}
		reqIDs[i] = id
	}

	if g.Intent == "rate-limiting" {
		for _, p := range references {
			if strings.HasPrefix(p, "supabase/functions/") {
				rp, err := CompileSupabaseRatePlan(g, references)
				if err != nil {
					return nil, err
				}
				return ValidatePlan(rp, g)
			}
		}
	}

	tasks := make([]model.Task, 0, len(steps)+1)
	for i, s := range steps {
		deps := []string{}
		if i > 0 {
			deps = []string{"T" + strconv.Itoa(i)}
		}
		details := append([]string{}, s.Actions...)
		for _, f := range s.NewFiles {
			details = append(details, fmt.Sprintf("PROPOSED NEW %s: %s", f.Path, f.Purpose))
		}
		for _, id := range s.FileIDs {
			details = append(details, fmt.Sprintf("Grounded file: %s.", byID[id]))
		}
		tasks = append(tasks, model.Task{
			ID:           "T" + strconv.Itoa(i+1),
			Title:        s.Title,
			DependsOn:    deps,
			Requirements: reqIDs,
			Details:      details,
		})
	}
	verifyDetails := make([]string, 0, len(requirements)+2)
	for _, r := range requirements {
		verifyDetails = append(verifyDetails, r.ID+": "+r.Acceptance)
	}
	verifyDetails = append(verifyDetails,
		"Run relevant existing tests and add missing boundary/failure coverage. Record the actual commands and results; do not report unexecuted checks as passed.",
		"Complete the Security and Code Review checklists, including authorization, secrets, concurrency and semantic duplication. No deployment is authorized by this draft.",
	)
	tasks = append(tasks, model.Task{
		ID:           "T" + strconv.Itoa(len(tasks)+1),
		Title:        "Verify acceptance criteria, security and regression safety",
		DependsOn:    []string{tasks[len(tasks)-1].ID},
		Requirements: reqIDs,
		Details:      verifyDetails,
	})

	plan := &model.Plan{
		Requirements: requirements,
		Design: &model.Design{
			Summary:    draft.Design.Summary,
			Decisions:  draft.Design.Decisions,
			Risks:      draft.Design.Risks,
			References: references,
		},
		Tasks: tasks,
	}
	if _, err := ValidatePlan(plan, g); err != nil {
		return nil, err
	}
	if g.Intent == "rate-limiting" {
		b, _ := json.Marshal(plan)
		txt := string(b)
		if !strings.Contains(txt, "429") || !retryAfterRe.MatchString(txt) || !atomicConcurRe.MatchString(txt) {
			return nil, errors.New("Rate-limit plan must specify HTTP 429, Retry-After and atomic/concurrent quota enforcement.")
		}
		if hasSupabaseFunctions && pgSqlRpcRe.MatchString(txt) {
			hasMig := false
			for p := range proposed {
				if strings.HasPrefix(p, "supabase/migrations/") && strings.HasSuffix(p, ".sql") {
					hasMig = true
					break
				}
			}
			if !hasMig {
				return nil, errors.New("Declare a NEW SQL migration for the proposed Postgres table and RPC.")
			}
		}
	}
	return plan, nil
}
