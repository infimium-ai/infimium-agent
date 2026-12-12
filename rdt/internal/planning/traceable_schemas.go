package planning

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dlclark/regexp2"
	"github.com/infimium-ai/infimium-agent/rdt/internal/indexer"
	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
	"github.com/infimium-ai/infimium-agent/rdt/internal/ollama"
	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
)

const ReviewReasonMax = 900

var (
	nonAlnumRe         = regexp.MustCompile(`[^a-z0-9]+`)
	fencedJSONRe       = regexp.MustCompile("(?s)^```(?:json)?\\s*\\n(.*?)\\n```$")
	backtickIdentRe    = regexp.MustCompile("`([A-Za-z_$][\\w$]*)`")
	embeddedPathRe     = regexp.MustCompile(`\b(package:)?((?:[A-Za-z_][\w.-]*/)+[\w.-]+\.(?:tsx?|jsx?|dart|py|rs|go|java|sql|json|ya?ml|css|html|vue|svelte))\b`)
	genericActionRe    = regexp.MustCompile(`(?i)^(?:inspect|review|verify|update|preserve) (?:the )?(?:symbol|code|behavior)[.!]?$`)
	vacuousOutcomeRe   = regexp.MustCompile(`(?i)works (?:correctly|as expected)|meets (?:the )?requirements`)
	planReqWordRe      = regexp.MustCompile(`(?i)\b(?:plan|schedule|roadmap)\b`)
	futureTestsRe      = regexp.MustCompile(`(?i)\b(?:tests?|checks?)\s+(?:are |will be )?(?:planned|scheduled|to be added)\b`)
	passDefectReasonRe = regexp.MustCompile(`(?i)\b(?:candidate|plan|design|proposed actions?)\b[^.;\n]{0,100}\b(?:fails? to|does not (?:specify|define|handle|wire|preserve|satisfy|meet)|omits? (?:required|necessary|planned)|contradicts? (?:the |a )?(?:request|requirement|planned))\b`)
	expectCodeChangeRe = regexp.MustCompile(`(?i)(?:evidence|codebase) (?:does not|doesn't) (?:show|demonstrate) (?:any )?(?:actual )?code changes|not modified in (?:the )?(?:provided|current) evidence`)
	existingSymPathRe  = regexp.MustCompile(`\.existingSymbols\.(\d+)\.action$`)
	uncheckedCoordsRe  = regexp.MustCompile(`(?i)\(\s*lines?\s+\d|\b(?:at|on|from|source|code)\s+lines?\s+\d`)
	currentAbsenceRe   = regexp.MustCompile(`(?i)\b(?:existing|current|captured)\s+(?:code|implementation|source)\b[^.;]{0,160}\b(?:lacks?|missing|does not (?:contain|include|implement|support|track)|not implemented)\b`)
	implAbsenceRe      = regexp.MustCompile(`(?i)\b(?:missing|no)\b[^.;]{0,100}\b(?:implementation|implemented)\b`)
	plannedMechGapRe   = regexp.MustCompile(`(?i)\b(?:proposed (?:actions?|design|steps?)|plan)\b[^.;]{0,120}\b(?:defines? no|omits?|lacks?|does not (?:define|specify|plan))\b`)
	ownerAbsenceRe     = regexp.MustCompile(`(?i)\bF\d+\b[^.;]{0,120}\b(?:no|lacks?|missing|does not contain)\b[^.;]{0,60}\b(?:implementation|logic|method|helper|function|export)\b`)
	futureAbsenceRe    = regexp.MustCompile(`(?i)\b(?:planned|proposed)\b[^.;]{0,160}\b(?:not (?:yet )?implemented|no code change exists yet)\b`)
	capturedAbsenceRe  = regexp.MustCompile(`(?i)\b(?:source body\s+S\d+|(?:build|render|load|save|export) method\s+(?:in\s+F\d+\s+)?S\d+)\b[^.;]{0,160}\b(?:contains? no|has no|shows? no|does not (?:contain|include)|lacks?)\b`)
	verifyWordRe       = regexp.MustCompile(`(?i)\bverify\b`)
	partialDefectRe    = regexp.MustCompile(`(?i)\b(?:prefix-only|omitted|does not show|not confirmed|not visible|provided snippet)\b`)
	missingBodyDefRe   = regexp.MustCompile(`(?i)\b(?:prefix-only|body-not-in-packet|(?:body|source|snippet)[^.;]{0,60}omitted)\b`)
	fileOwnerSuffixes  = map[string]bool{"page": true, "screen": true, "service": true, "controller": true, "component": true}
	formatTerms        = map[string]bool{"csv": true, "excel": true, "xlsx": true, "xls": true, "xl": true, "pdf": true, "json": true, "xml": true}
)

func normalizeProse(val string) string {
	return strings.TrimSpace(nonAlnumRe.ReplaceAllString(strings.ToLower(val), " "))
}

func MatchesRequestedOperation(name string, words map[string]bool) bool {
	named := util.Terms(name)
	focus := map[string]bool{}
	var joined []string
	for w := range words {
		focus[w] = true
		joined = append(joined, w)
	}
	for _, w := range util.Terms(strings.Join(joined, " ")) {
		focus[w] = true
	}
	var reqFmts, namedFmts []string
	for w := range focus {
		if formatTerms[w] {
			reqFmts = append(reqFmts, w)
		}
	}
	for _, w := range named {
		if formatTerms[w] {
			namedFmts = append(namedFmts, w)
		}
	}
	if len(reqFmts) > 0 && len(namedFmts) > 0 {
		matchFmt := false
		for _, w := range namedFmts {
			if focus[w] {
				matchFmt = true
				break
			}
		}
		if !matchFmt {
			return false
		}
	}
	for _, w := range named {
		if focus[w] {
			return true
		}
	}
	return false
}

func NamedPlanningOwners(g model.Graph, request string) []string {
	if request == "" {
		request = g.Task
	}
	words := util.Terms(request)
	var out []string
	for _, n := range g.Nodes {
		base := filepath.Base(n.Path)
		if dot := strings.LastIndexByte(base, '.'); dot >= 0 {
			base = base[:dot]
		}
		var name []string
		for _, w := range util.Terms(base) {
			if !fileOwnerSuffixes[w] {
				name = append(name, w)
			}
		}
		if len(name) < 2 {
			continue
		}
		for i := 0; i+len(name) <= len(words); i++ {
			ok := true
			for off, w := range name {
				if words[i+off] != w {
					ok = false
					break
				}
			}
			if ok {
				out = append(out, n.Path)
				break
			}
		}
	}
	return out
}

func selectPlanningCatalog(g model.Graph, requirements []model.Requirement) []model.CatalogFile {
	if len(g.PlanningOwnerPaths) > 0 {
		allowed := toStrSet(g.PlanningOwnerPaths)
		var nodes []model.GraphNode
		for _, n := range g.Nodes {
			if allowed[n.Path] {
				nodes = append(nodes, n)
			}
		}
		cp := g
		cp.Nodes = nodes
		return EvidenceCatalog(cp)
	}
	if g.PlanningSnapshot != nil && len(requirements) <= 4 {
		firstText := g.Task
		if len(requirements) > 0 {
			firstText = requirements[0].Text
		}
		focus := toStrSet(util.Terms(firstText))
		scoreNode := func(n model.GraphNode) int {
			pTerms := toStrSet(util.Terms(n.Path))
			var sNames []string
			for _, s := range n.Symbols {
				sNames = append(sNames, s.Name)
			}
			sTerms := toStrSet(util.Terms(strings.Join(sNames, " ")))
			sc := 0
			for term := range focus {
				if pTerms[term] {
					sc += 3
				}
				if sTerms[term] {
					sc++
				}
			}
			return sc
		}
		type scoredNode struct {
			node  model.GraphNode
			score int
		}
		var ranked []scoredNode
		for _, n := range g.Nodes {
			if n.Matched {
				ranked = append(ranked, scoredNode{n, scoreNode(n)})
			}
		}
		sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].score > ranked[j].score })
		best := 0
		if len(ranked) > 0 {
			best = ranked[0].score
		}
		named := toStrSet(NamedPlanningOwners(g, ""))
		var primary []model.GraphNode
		for _, r := range ranked {
			if len(named) > 0 {
				if named[r.node.Path] {
					primary = append(primary, r.node)
				}
			} else if float64(r.score) >= max(1.0, float64(best)*0.65) {
				primary = append(primary, r.node)
			}
			if len(primary) >= 3 {
				break
			}
		}
		if len(primary) > 0 {
			primFiles := map[string]bool{}
			for _, n := range primary {
				primFiles[n.File] = true
			}
			connected := map[string]bool{}
			for _, e := range g.Edges {
				if primFiles[e.From] {
					connected[e.To] = true
				}
			}
			var rest []scoredNode
			for _, n := range g.Nodes {
				if !primFiles[n.File] && connected[n.File] && (len(named) > 0 || scoreNode(n) > 0) {
					rest = append(rest, scoredNode{n, scoreNode(n)})
				}
			}
			sort.SliceStable(rest, func(i, j int) bool { return rest[i].score > rest[j].score })
			limit := 3
			if len(named) > 0 {
				limit = 6
			}
			if len(rest) > limit {
				rest = rest[:limit]
			}
			combined := append([]model.GraphNode{}, primary...)
			for _, r := range rest {
				n := r.node
				n.Matched = false
				combined = append(combined, n)
			}
			cp := g
			cp.Nodes = combined
			return EvidenceCatalog(cp)
		}
	}
	if len(requirements) > 2 {
		return EvidenceCatalog(g)
	}
	reqTerms := toStrSet(util.Terms(g.Task))
	var matches, nonMatches []model.GraphNode
	for _, n := range g.Nodes {
		if n.Matched {
			matches = append(matches, n)
		} else {
			nonMatches = append(nonMatches, n)
		}
	}
	if len(matches) == 0 {
		return EvidenceCatalog(g)
	}
	type relNode struct {
		node  model.GraphNode
		score int
	}
	var related []relNode
	for _, n := range nonMatches {
		var sNames []string
		for _, s := range n.Symbols {
			sNames = append(sNames, s.Name)
		}
		wSet := toStrSet(util.Terms(n.Path + " " + strings.Join(sNames, " ")))
		sc := 0
		for t := range reqTerms {
			if wSet[t] {
				sc++
			}
		}
		if sc > 0 {
			related = append(related, relNode{n, sc})
		}
	}
	sort.SliceStable(related, func(i, j int) bool { return related[i].score > related[j].score })
	selected := append([]model.GraphNode{}, matches...)
	for _, r := range related {
		selected = append(selected, r.node)
	}
	if len(selected) > 8 {
		selected = selected[:8]
	}
	cp := g
	cp.Nodes = selected
	return EvidenceCatalog(cp)
}

func PlanningCatalog(g model.Graph, evidence *SnapshotEvidence, requirements []model.Requirement) []model.CatalogFile {
	if len(requirements) == 0 {
		requirements = IntentRequirements(g)
	}
	selected := selectPlanningCatalog(g, requirements)
	if g.PlanningSnapshot == nil || evidence == nil {
		return selected
	}
	captured := map[string]map[string]bool{}
	for _, s := range evidence.Symbols {
		if captured[s.Path] == nil {
			captured[s.Path] = map[string]bool{}
		}
		captured[s.Path][s.Name] = true
	}
	out := make([]model.CatalogFile, len(selected))
	for i, f := range selected {
		bodyNames := captured[f.Path]
		var retained []model.SymbolRef
		for _, s := range f.Symbols {
			if bodyNames[s.Name] {
				retained = append(retained, s)
			}
		}
		for _, src := range evidence.Symbols {
			if src.Path == f.Path && src.LineStart > 0 {
				exists := false
				for _, r := range retained {
					if r.Name == src.Name && r.Line == src.LineStart {
						exists = true
						break
					}
				}
				if !exists {
					retained = append(retained, model.SymbolRef{Name: src.Name, Line: src.LineStart, Signature: src.Signature})
				}
			}
		}
		obsCalls := map[string]bool{}
		for _, w := range evidence.SourceWindows {
			if w.Path == f.Path && w.Callee != "" {
				obsCalls[w.Callee] = true
			}
		}
		var extras []model.SymbolRef
		for _, s := range f.Symbols {
			if !bodyNames[s.Name] && (g.PlanningEngine != EvidenceEngine || obsCalls[s.Name]) {
				extras = append(extras, s)
				break
			}
		}
		combined := append(retained, extras...)
		omitted := len(f.Symbols) - len(combined)
		if omitted < 0 {
			omitted = 0
		}
		f.Symbols = combined
		f.OmittedSymbolCount = omitted
		out[i] = f
	}
	return out
}

type TraceSymbol struct {
	ID     string `json:"id"`
	FileID string `json:"fileId"`
	Name   string `json:"name"`
}

func TraceSymbols(catalog []model.CatalogFile) []TraceSymbol {
	out := []TraceSymbol{}
	for _, f := range catalog {
		seen := map[string]bool{}
		for _, s := range f.Symbols {
			if seen[s.Name] {
				continue
			}
			seen[s.Name] = true
			out = append(out, TraceSymbol{ID: f.ID + ":" + s.Name, FileID: f.ID, Name: s.Name})
		}
	}
	return out
}

func ResolveTraceSymbols(items []TraceItem, catalog []model.CatalogFile) ([]TraceItem, error) {
	byID := map[string]TraceSymbol{}
	for _, s := range TraceSymbols(catalog) {
		byID[s.ID] = s
	}
	out := make([]TraceItem, len(items))
	for i, item := range items {
		resolved := make([]SymbolClaim, len(item.ExistingSymbols))
		for j, claim := range item.ExistingSymbols {
			owner, ok := byID[claim.SymbolID]
			if !ok {
				return nil, fmt.Errorf("%s: unknown server-owned symbol ID.", item.ID)
			}
			if !strings.Contains(claim.Action, owner.Name) {
				return nil, fmt.Errorf("%s: %s resolves to %s in %s. Its action must explicitly name that symbol and describe its actual responsibility, not another API.", item.ID, claim.SymbolID, owner.Name, owner.FileID)
			}
			resolved[j] = SymbolClaim{FileID: owner.FileID, Name: owner.Name, Action: claim.Action}
		}
		item.ExistingSymbols = resolved
		out[i] = item
	}
	return out, nil
}

func CompileSymbolInstructions(items []TraceItem, catalog []model.CatalogFile) ([]TraceItem, error) {
	byID := map[string]TraceSymbol{}
	for _, s := range TraceSymbols(catalog) {
		byID[s.ID] = s
	}
	allowedFiles := map[string]bool{}
	for _, f := range catalog {
		allowedFiles[f.ID] = true
	}
	validOps := map[string]bool{"modify": true, "reuse": true, "preserve": true, "verify": true}
	out := make([]TraceItem, len(items))
	for i, item := range items {
		for _, fid := range item.FileIDs {
			if !allowedFiles[fid] {
				return nil, fmt.Errorf("%s: unknown indexed file ID.", item.ID)
			}
		}
		resolved := make([]SymbolClaim, len(item.ExistingSymbols))
		for j, claim := range item.ExistingSymbols {
			owner, ok := byID[claim.SymbolID]
			if !ok {
				return nil, fmt.Errorf("%s: unknown server-owned symbol ID %s. Use only a supplied symbolOwnership ID.", item.ID, claim.SymbolID)
			}
			if !validOps[claim.Operation] || len(claim.Instruction) < 20 || len(claim.Instruction) > 300 || strings.Contains(claim.Instruction, "\n") {
				return nil, &ValidationError{Issues: []ValidationIssue{{Code: "too_big", Type: "string", Maximum: 300, Path: []any{"existingSymbols", j, "instruction"}, Message: "Invalid symbol operation or instruction."}}}
			}
			resolved[j] = SymbolClaim{FileID: owner.FileID, Name: owner.Name, Action: fmt.Sprintf("%s: %s - %s", owner.Name, claim.Operation, claim.Instruction)}
		}
		fileSet := map[string]bool{}
		var fileIDs []string
		for _, fid := range item.FileIDs {
			if !fileSet[fid] {
				fileSet[fid] = true
				fileIDs = append(fileIDs, fid)
			}
		}
		for _, c := range resolved {
			if !fileSet[c.FileID] {
				fileSet[c.FileID] = true
				fileIDs = append(fileIDs, c.FileID)
			}
		}
		if len(fileIDs) > 6 {
			return nil, fmt.Errorf("%s: resolved symbol owners exceed the six-file design budget.", item.ID)
		}
		item.FileIDs = fileIDs
		item.ExistingSymbols = resolved
		compiled, err := CompileObligationReferences(item)
		if err != nil {
			return nil, err
		}
		out[i] = compiled
	}
	return out, nil
}

type ValidateTraceOptions struct {
	AllowShared   bool
	ProposedPaths []string
	Request       string
}

func ValidateTrace(items []TraceItem, requirements []model.Requirement, catalog []model.CatalogFile, previous []TraceItem, opts ValidateTraceOptions) error {
	idSet := map[string]bool{}
	for _, it := range items {
		idSet[it.ID] = true
	}
	if len(idSet) != len(requirements) {
		return errors.New("Each requested requirement ID must occur exactly once.")
	}
	for _, req := range requirements {
		if !idSet[req.ID] {
			return errors.New("Each requested requirement ID must occur exactly once.")
		}
	}

	var issues []string
	reject := func(msg string) { issues = append(issues, msg) }
	files := map[string]model.CatalogFile{}
	symOwners := map[string]map[string]bool{}
	declaredPaths := map[string]bool{}
	for _, f := range catalog {
		files[f.ID] = f
		declaredPaths[f.Path] = true
		for _, s := range f.Symbols {
			if symOwners[s.Name] == nil {
				symOwners[s.Name] = map[string]bool{}
			}
			symOwners[s.Name][f.ID] = true
		}
	}
	for _, p := range opts.ProposedPaths {
		declaredPaths[p] = true
	}
	proposed := map[string]bool{}
	for _, it := range previous {
		for _, f := range it.NewFiles {
			proposed[f.Path] = true
			declaredPaths[f.Path] = true
		}
	}
	for _, it := range items {
		for _, f := range it.NewFiles {
			declaredPaths[f.Path] = true
		}
	}

	deps := map[string][]string{}
	for _, it := range append(append([]TraceItem{}, previous...), items...) {
		deps[it.ID] = it.DependsOn
	}
	visiting := map[string]bool{}
	visited := map[string]bool{}
	var visit func(id string, trail []string) error
	visit = func(id string, trail []string) error {
		if visiting[id] {
			return fmt.Errorf("Task dependency cycle: %s. Use only actual prerequisites; preservation and verification are not mutual implementation dependencies.", strings.Join(append(trail, id), " -> "))
		}
		if visited[id] {
			return nil
		}
		dList, ok := deps[id]
		if !ok {
			return nil
		}
		visiting[id] = true
		for _, d := range dList {
			if err := visit(d, append(trail, id)); err != nil {
				return err
			}
		}
		delete(visiting, id)
		visited[id] = true
		return nil
	}
	for id := range deps {
		if err := visit(id, nil); err != nil {
			return err
		}
	}

	reqByID := map[string]model.Requirement{}
	for _, r := range requirements {
		reqByID[r.ID] = r
	}

	for idx, item := range items {
		req := reqByID[item.ID]
		if err := AssertAccessBoundaryPlan(item, req); err != nil {
			reject(err.Error())
		}
		if err := AssertCopyFailureScenario(item, req); err != nil {
			reject(err.Error())
		}
		if err := AssertPreservationScenarios(item, req); err != nil {
			reject(err.Error())
		}
		if slices.Contains(item.DependsOn, item.ID) {
			reject(item.ID + ": a requirement cannot depend on itself.")
		}
		for _, claim := range item.ExistingSymbols {
			f, ok := files[claim.FileID]
			hasSym := false
			if ok {
				for _, s := range f.Symbols {
					if s.Name == claim.Name {
						hasSym = true
						break
					}
				}
			}
			if !slices.Contains(item.FileIDs, claim.FileID) || !hasSym {
				reject(fmt.Sprintf("%s: existing symbol %s is not indexed in the selected owner %s. Label new APIs proposed, not existing.", item.ID, claim.Name, claim.FileID))
			}
			if len(strings.TrimSpace(claim.Action)) < 20 {
				reject(fmt.Sprintf("%s: design relies on %s, but no task action integrates, inspects or explicitly preserves it.", item.ID, claim.Name))
			} else if genericActionRe.MatchString(strings.TrimSpace(claim.Action)) {
				reject(fmt.Sprintf("%s: %s needs a concrete action, not a generic placeholder.", item.ID, claim.Name))
			}
		}
		for _, f := range item.NewFiles {
			if !util.SafeProposedPath(f.Path) {
				reject(fmt.Sprintf("%s: unsafe proposed file path %s.", item.ID, f.Path))
			}
			existsInCat := false
			for _, known := range catalog {
				if known.Path == f.Path {
					existsInCat = true
					break
				}
			}
			if existsInCat || proposed[f.Path] {
				reject(fmt.Sprintf("%s: proposed file already exists or is owned by another requirement; reuse it: %s.", item.ID, f.Path))
			}
			proposed[f.Path] = true
			esc := regexp.QuoteMeta(filepath.Base(f.Path))
			exFileRe := regexp.MustCompile(`(?i)\bexisting(?:\s+test)?\s+file\b[^.;\n]{0,100}\b` + esc + `\b`)
			for _, a := range item.Actions {
				if exFileRe.MatchString(a) {
					reject(fmt.Sprintf("%s: %s is proposed new, but an action calls it an existing file. Keep before-state facts separate from proposed work.", item.ID, f.Path))
					break
				}
			}
		}
		for _, sc := range item.Scenarios {
			if normalizeProse(sc.Then) == normalizeProse(req.Text) ||
				normalizeProse(sc.Given) == normalizeProse(sc.Then) ||
				vacuousOutcomeRe.MatchString(sc.Then) ||
				(!planReqWordRe.MatchString(req.Text) && futureTestsRe.MatchString(sc.Then)) {
				reject(item.ID + ": expected outcome must specify observable behavior, not repeat the request, promise future tests or claim it works.")
			}
		}
		earlierAll := append(append([]TraceItem{}, previous...), items[:idx]...)
		for _, earlier := range earlierAll {
			dupActs := 0
			for _, a := range item.Actions {
				na := normalizeProse(a)
				for _, oa := range earlier.Actions {
					if normalizeProse(oa) == na {
						dupActs++
						break
					}
				}
			}
			if normalizeProse(item.Design) == normalizeProse(earlier.Design) || (!opts.AllowShared && dupActs >= 2) {
				reject(fmt.Sprintf("%s: duplicate responsibility from %s; reuse shared work and specify distinct behavior.", item.ID, earlier.ID))
			}
		}
		rawJSON, _ := json.Marshal(item)
		itemStr := string(rawJSON)
		for _, m := range backtickIdentRe.FindAllStringSubmatch(itemStr, -1) {
			if owners := symOwners[m[1]]; len(owners) > 0 {
				hasOwner := false
				for _, fid := range item.FileIDs {
					if owners[fid] {
						hasOwner = true
						break
					}
				}
				if !hasOwner {
					reject(fmt.Sprintf("%s: referenced indexed symbol %s belongs to an undeclared owner. Include its real file ID or remove the unsupported integration.", item.ID, m[1]))
				}
			}
		}
		for _, fid := range fileIDTokenRe.FindAllString(itemStr, -1) {
			if _, ok := files[fid]; !ok {
				reject(fmt.Sprintf("%s: unknown file ID %s.", item.ID, fid))
			}
		}
		for _, m := range embeddedPathRe.FindAllStringSubmatch(itemStr, -1) {
			if m[1] != "" && strings.HasSuffix(m[2], ".dart") {
				continue
			}
			if !declaredPaths[m[2]] {
				reject(fmt.Sprintf("%s: path %s is neither indexed nor an explicitly proposed new file.", item.ID, m[2]))
			}
		}
	}

	if err := AssertDartHelperPlacement(items, catalog); err != nil {
		reject(err.Error())
	}
	reqText := opts.Request
	if reqText == "" {
		parts := make([]string, len(requirements))
		for i, r := range requirements {
			parts[i] = r.Text
		}
		reqText = strings.Join(parts, " ")
	}
	if err := AssertPlanCoherence(append(append([]TraceItem{}, previous...), items...), reqText); err != nil {
		reject(err.Error())
	}
	if len(issues) > 0 {
		seen := map[string]bool{}
		var uniq []string
		for _, iss := range issues {
			if !seen[iss] {
				seen[iss] = true
				uniq = append(uniq, iss)
			}
		}
		return errors.New(strings.Join(uniq, "\n"))
	}
	return nil
}

func CompileTrace(items []TraceItem, g model.Graph, evidence *SnapshotEvidence, catalog []model.CatalogFile, work *WorkGraph) (*model.Plan, error) {
	requirements := IntentRequirements(g)
	if g.PlanningEngine == EvidenceEngine && RequiresCopyInteraction(g.Task) {
		var owners []TraceItem
		for _, it := range items {
			if it.CopySafety != nil {
				owners = append(owners, it)
			}
		}
		if len(owners) != 1 {
			return nil, errors.New("Copy interaction must have exactly one validated in-flight action and rapid-second-press scenario.")
		}
		it := owners[0]
		ref := it.CopySafety
		if ref.ActionIndex < 0 || ref.ActionIndex >= len(it.Actions) || ref.ScenarioIndex < 0 || ref.ScenarioIndex >= len(it.Scenarios) {
			return nil, errors.New("Copy interaction references absent action or scenario.")
		}
		if iss := ValidateCopyInteraction(&CopyInteractionObj{RequirementID: it.ID, Action: it.Actions[ref.ActionIndex], Scenario: it.Scenarios[ref.ScenarioIndex]}); len(iss) > 0 {
			return nil, &ValidationError{Issues: iss}
		}
	}
	hasSS := false
	for _, it := range items {
		if len(it.StateSafety) > 0 {
			hasSS = true
			break
		}
	}
	if hasSS && evidence != nil {
		if err := AssertTemporalCoverage(items, TemporalObligations(evidence.StateFlow, catalog), TemporalCoverageOpts{RequireAll: false, CurrentSelection: RequiresCurrentSelection(g.Task)}); err != nil {
			return nil, err
		}
	}
	if err := ValidateTrace(items, requirements, catalog, nil, ValidateTraceOptions{AllowShared: work != nil, Request: g.Task}); err != nil {
		return nil, err
	}
	for _, it := range items {
		for _, f := range it.NewFiles {
			if _, err := os.Stat(filepath.Join(g.Project, f.Path)); err == nil {
				return nil, fmt.Errorf("%s: proposed NEW file already exists on disk: %s. Retrieve its indexed evidence before planning changes.", it.ID, f.Path)
			}
		}
	}

	byID := map[string]TraceItem{}
	for _, it := range items {
		byID[it.ID] = it
	}
	paths := map[string]string{}
	for _, f := range catalog {
		paths[f.ID] = f.Path
	}
	attach := func(v string) string {
		return fileIDTokenRe.ReplaceAllStringFunc(v, func(id string) string {
			if p, ok := paths[id]; ok {
				return p
			}
			return id
		})
	}
	scenarioText := func(s Scenario) string {
		return fmt.Sprintf("Given %s When %s Then %s", s.Given, s.When, s.Then)
	}
	stageRanks := map[string]int{"foundation": 0, "data": 1, "service": 2, "ui": 3, "verification": 4}
	ordered := append([]TraceItem{}, items...)
	sort.Slice(ordered, func(i, j int) bool {
		if stageRanks[ordered[i].Stage] != stageRanks[ordered[j].Stage] {
			return stageRanks[ordered[i].Stage] < stageRanks[ordered[j].Stage]
		}
		ni, _ := strconv.Atoi(ordered[i].ID[1:])
		nj, _ := strconv.Atoi(ordered[j].ID[1:])
		return ni < nj
	})
	taskIDs := map[string]string{}
	for i, it := range ordered {
		taskIDs[it.ID] = "T" + strconv.Itoa(i+1)
	}

	var tasks []model.Task
	var err error
	if work != nil {
		tasks, err = CompileWorkGraph(*work, ActionCatalog(items, catalog), requirements, catalog)
		if err != nil {
			return nil, err
		}
	} else {
		tasks = make([]model.Task, len(ordered))
		for i, it := range ordered {
			deps := []string{}
			if len(it.DependsOn) > 0 {
				for _, d := range it.DependsOn {
					deps = append(deps, taskIDs[d])
				}
			} else if i > 0 {
				deps = []string{"T" + strconv.Itoa(i)}
			}
			var details []string
			for _, a := range it.Actions {
				details = append(details, attach(a))
			}
			for _, c := range it.ExistingSymbols {
				details = append(details, fmt.Sprintf("%s (%s): %s", c.Name, paths[c.FileID], attach(c.Action)))
			}
			for _, f := range it.NewFiles {
				details = append(details, fmt.Sprintf("PROPOSED NEW %s: %s", f.Path, f.Purpose))
			}
			ownerPaths := make([]string, len(it.FileIDs))
			for j, fid := range it.FileIDs {
				ownerPaths[j] = paths[fid]
			}
			details = append(details, "Grounded owners: "+strings.Join(ownerPaths, ", ")+".")
			for _, s := range it.Scenarios {
				details = append(details, "Verify: "+attach(scenarioText(s)))
			}
			tasks[i] = model.Task{
				ID: "T" + strconv.Itoa(i+1), Title: it.Title, DependsOn: deps, Requirements: []string{it.ID}, Details: details,
			}
		}
	}

	dependedOn := map[string]bool{}
	for _, t := range tasks {
		for _, d := range t.DependsOn {
			dependedOn[d] = true
		}
	}
	var leafTasks []string
	for _, t := range tasks {
		if !dependedOn[t.ID] {
			leafTasks = append(leafTasks, t.ID)
		}
	}
	allReqIDs := make([]string, len(requirements))
	for i, r := range requirements {
		allReqIDs[i] = r.ID
	}
	tasks = append(tasks, model.Task{
		ID:           "T" + strconv.Itoa(len(tasks)+1),
		Title:        "Validate the integrated acceptance scenarios",
		DependsOn:    leafTasks,
		Requirements: allReqIDs,
		Details: []string{
			"Execute the acceptance scenarios for every requirement after implementation and record actual commands and results. No tests have been run by this planning stage.",
			"Obtain user approval before implementation. Automated Security, Code Review and Test Suite are unavailable in this edition; no release approval is implied.",
		},
	})

	reqs := make([]model.Requirement, len(requirements))
	decisions := make([]string, len(requirements))
	for i, r := range requirements {
		it := byID[r.ID]
		scTexts := make([]string, len(it.Scenarios))
		for j, s := range it.Scenarios {
			scTexts[j] = attach(scenarioText(s))
		}
		reqs[i] = model.Requirement{ID: r.ID, Text: r.Text, Acceptance: strings.Join(scTexts, "\n")}
		ownerPaths := make([]string, len(it.FileIDs))
		for j, fid := range it.FileIDs {
			ownerPaths[j] = paths[fid]
		}
		decisions[i] = fmt.Sprintf("%s: %s Owners: %s.", r.ID, attach(it.Design), strings.Join(ownerPaths, ", "))
	}
	refSeen := map[string]bool{}
	var refs []string
	var risks []string
	for _, it := range items {
		for _, fid := range it.FileIDs {
			p := paths[fid]
			if p != "" && !refSeen[p] {
				refSeen[p] = true
				refs = append(refs, p)
			}
		}
		if len(it.Limitations) > 0 {
			attachedLims := make([]string, len(it.Limitations))
			for j, l := range it.Limitations {
				attachedLims[j] = attach(l)
			}
			risks = append(risks, it.ID+": "+strings.Join(attachedLims, " "))
		}
	}
	if risks == nil {
		risks = []string{}
	}
	outcome := requirements[0].Text
	if g.RequestIntent != nil && g.RequestIntent.Outcome != "" {
		outcome = g.RequestIntent.Outcome
	}

	plan, err := ValidatePlan(&model.Plan{
		Requirements: reqs,
		Design: &model.Design{
			Summary:    "Proposed design: " + outcome,
			Decisions:  decisions,
			References: refs,
			Risks:      risks,
		},
		Tasks: tasks,
	}, g)
	if err != nil {
		return nil, err
	}
	if g.Intent == "rate-limiting" {
		implBytes, _ := json.Marshal(map[string]any{"design": plan.Design, "tasks": plan.Tasks[:len(plan.Tasks)-1]})
		implStr := string(implBytes)
		if !strings.Contains(implStr, "429") || !retryAfterRe.MatchString(implStr) || !atomicConcurRe.MatchString(implStr) {
			return nil, errors.New("Rate-limit design and actions must include HTTP 429, Retry-After and atomic/concurrent quota enforcement.")
		}
		hasSupa := false
		for _, n := range g.Nodes {
			if strings.HasPrefix(n.Path, "supabase/functions/") {
				hasSupa = true
				break
			}
		}
		if hasSupa && pgSqlRpcRe.MatchString(implStr) {
			hasMig := false
			for _, it := range items {
				for _, f := range it.NewFiles {
					if supaMigrationRe.MatchString(f.Path) {
						hasMig = true
						break
					}
				}
			}
			if !hasMig {
				return nil, errors.New("Declare a NEW SQL migration for proposed Supabase quota storage; never place SQL definitions inside a TypeScript handler.")
			}
		}
	}
	return plan, nil
}

func ParsePlanningJSON(response string, out any) error {
	content := strings.TrimSpace(response)
	if m := fencedJSONRe.FindStringSubmatch(content); len(m) == 2 {
		content = m[1]
	}
	return json.Unmarshal([]byte(content), out)
}

func CompactDecoderSchema(format map[string]any) map[string]any {
	b, _ := json.Marshal(format)
	var cloned map[string]any
	_ = json.Unmarshal(b, &cloned)

	counts := map[string]int{}
	defs := map[string]any{}
	if existing, ok := cloned["definitions"].(map[string]any); ok {
		for k, v := range existing {
			defs[k] = v
		}
	}
	eligible := func(v map[string]any) bool {
		if _, hasRef := v["$ref"]; hasRef {
			return false
		}
		_, hasType := v["type"]
		_, hasEnum := v["enum"]
		if !hasType && !hasEnum {
			return false
		}
		jb, _ := json.Marshal(v)
		return len(jb) > 180
	}
	var scan func(v any)
	scan = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if eligible(x) {
				jb, _ := json.Marshal(x)
				counts[string(jb)]++
			}
			for _, child := range x {
				scan(child)
			}
		case []any:
			for _, child := range x {
				scan(child)
			}
		}
	}
	for k, v := range cloned {
		if k != "definitions" {
			scan(v)
		}
	}
	refs := map[string]string{}
	var rewrite func(v any) any
	rewrite = func(v any) any {
		switch x := v.(type) {
		case []any:
			out := make([]any, len(x))
			for i, child := range x {
				out[i] = rewrite(child)
			}
			return out
		case map[string]any:
			jb, _ := json.Marshal(x)
			key := string(jb)
			if eligible(x) && counts[key] > 1 {
				if name, ok := refs[key]; ok {
					return map[string]any{"$ref": "#/definitions/" + name}
				}
				name := "sharedContract" + strconv.Itoa(len(refs)+1)
				refs[key] = name
				rebuilt := make(map[string]any, len(x))
				for k, child := range x {
					rebuilt[k] = rewrite(child)
				}
				defs[name] = rebuilt
				return map[string]any{"$ref": "#/definitions/" + name}
			}
			out := make(map[string]any, len(x))
			for k, child := range x {
				out[k] = rewrite(child)
			}
			return out
		default:
			return v
		}
	}
	res := map[string]any{}
	for k, v := range cloned {
		if k != "definitions" {
			res[k] = rewrite(v)
		}
	}
	if len(defs) > 0 {
		res["definitions"] = defs
	}
	return res
}

func CompletionDecoderSchema(format any) any {
	switch x := format.(type) {
	case []any:
		out := make([]any, len(x))
		for i, v := range x {
			out[i] = CompletionDecoderSchema(v)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, v := range x {
			out[k] = CompletionDecoderSchema(v)
		}
		if out["type"] == "string" {
			if _, hasEnum := out["enum"]; !hasEnum {
				if _, hasConst := out["const"]; !hasConst {
					switch ml := out["maxLength"].(type) {
					case int:
						if ml >= 250 {
							delete(out, "maxLength")
						}
					case float64:
						if ml >= 250 {
							delete(out, "maxLength")
						}
					}
				}
			}
		}
		return out
	default:
		return format
	}
}

type StructuredCallOptions struct {
	Client            ollama.HTTPDoer
	TimeoutMs         int
	DeadlineAt        int64
	Thinking          bool
	ConstrainedAnswer bool
	Reasoning         *ollama.ReasoningStats
	Catalog           []model.CatalogFile
	ReasonedRepair    bool
	Cache             *StageCache
	Stage             string
	ForceFresh        bool
	Grounded          bool
	StrictReview      bool
	RequestTask       string
	SourceEvidence    *SnapshotEvidence
	EvidenceContext   map[string]any
	PrepareOnly       bool
	ReviewAnchors     []SymbolClaim
}

type fieldRepairPatchResp struct {
	Replacements map[string]string `json:"replacements"`
}

func StructuredCall[T any](ctx context.Context, modelName string, schema map[string]any, prompt string, opts StructuredCallOptions, validate func(T) error) (T, error) {
	var zero T
	format := CompactDecoderSchema(schema)
	stage := opts.Stage
	if stage == "" {
		stage = "structured"
	}
	var decoder any = format
	if stage != "api-contract-repair" && stage != "schema-prose-repair" {
		decoder = CompletionDecoderSchema(format)
	}
	formatBytes, _ := json.Marshal(format)
	base := prompt + "\nReturn only JSON matching this schema: " + string(formatBytes)
	reasoningBudget := ollama.ReasoningBudgetForStage(stage)
	cacheKey := map[string]any{
		"stage":             stage,
		"model":             modelName,
		"base":              base,
		"thinking":          opts.Thinking,
		"constrainedAnswer": opts.ConstrainedAnswer,
		"reasoningBudget":   reasoningBudget,
		"sampling": map[string]any{
			"reasoning": ollama.QwenSampling(modelName, true),
			"answer":    ollama.QwenSampling(modelName, false),
		},
	}
	if opts.Cache != nil && !opts.ForceFresh {
		if saved, ok := opts.Cache.Get(cacheKey); ok {
			var parsed T
			if err := json.Unmarshal(saved, &parsed); err == nil {
				if validate == nil || validate(parsed) == nil {
					if opts.Reasoning != nil {
						opts.Reasoning.CacheHits++
					}
					return parsed, nil
				}
			}
		}
	}

	var counter *ollama.Counter
	if ollama.IsQwenModel(modelName) && !strings.HasSuffix(modelName, ":fixture") {
		c, err := ollama.TokenCounter(modelName)
		if err != nil {
			return zero, err
		}
		counter = c
	}

	timeoutMs := opts.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = 240000
	}

	feedback := ""
	repairThinking := opts.Thinking && opts.ReasonedRepair

	acceptReasoned := func(resp string) bool {
		if len(resp) > 60000 {
			return false
		}
		var parsed T
		if err := ParsePlanningJSON(resp, &parsed); err != nil {
			return false
		}
		if validate != nil && validate(parsed) != nil {
			return false
		}
		return true
	}

	for attempt := 0; attempt < 2; attempt++ {
		remaining := timeoutMs
		if opts.DeadlineAt > 0 {
			rem := int(opts.DeadlineAt - time.Now().UnixMilli())
			if rem < remaining {
				remaining = rem
			}
		}
		if remaining <= 0 {
			return zero, ollama.NewPlanningStageError("generation-timeout", "Planning job time budget exhausted; no draft was accepted. Retry or split the request.", nil)
		}
		input := base + feedback
		if counter == nil && opts.DeadlineAt > 0 && len(input) > 42000 {
			return zero, errors.New("Planning context exceeds the safe local-model budget. Split this request or reduce unrelated evidence; no truncated context was sent.")
		}
		reasonedAttempt := opts.Thinking && (attempt == 0 || repairThinking)
		var body *ollama.GenerateResponse
		var err error
		if counter != nil {
			body, err = ollama.BoundedQwenGeneration(ctx, ollama.BoundedQwenParams{
				Model:                modelName,
				Prompt:               input,
				Format:               decoder,
				Counter:              counter,
				Thinking:             reasonedAttempt,
				ReasoningBudget:      reasoningBudget,
				ConstrainedAnswer:    opts.ConstrainedAnswer,
				AcceptReasonedAnswer: acceptReasoned,
				Reasoning:            opts.Reasoning,
				Stage:                stage,
				Client:               opts.Client,
				TimeoutMs:            remaining,
				DeadlineAt:           opts.DeadlineAt,
			})
		} else {
			thinkVal := reasonedAttempt
			genOpts := ollama.QwenSampling(modelName, reasonedAttempt)
			if reasonedAttempt {
				genOpts["num_predict"] = 5000
			} else {
				genOpts["num_predict"] = 3500
			}
			genOpts["num_ctx"] = 16384
			req := ollama.GenerateRequest{
				Model:   modelName,
				Stream:  false,
				Think:   &thinkVal,
				Prompt:  input,
				Options: genOpts,
			}
			if !reasonedAttempt {
				req.Format = decoder
			}
			body, err = ollama.LocalGeneration(ctx, req, ollama.LocalGenOptions{
				Client:    opts.Client,
				TimeoutMs: remaining,
				Stage:     stage,
			})
		}
		if err != nil {
			return zero, err
		}
		if reasonedAttempt && strings.TrimSpace(body.Thinking) == "" {
			return zero, errors.New("The planning backend did not return requested reasoning. Check the local model/runtime; no unreasoned result was accepted.")
		}
		if reasonedAttempt && opts.Reasoning != nil && counter == nil {
			opts.Reasoning.ObservedCalls++
		}

		var parseErr error
		var parsed T
		if body.DoneReason == "length" || len(body.Response) > 60000 {
			parseErr = errors.New("Output incomplete; shorten descriptions but retain every requirement.")
		} else if err := ParsePlanningJSON(body.Response, &parsed); err != nil {
			parseErr = err
		} else if validate != nil {
			parseErr = validate(parsed)
		}

		if parseErr == nil {
			opts.Cache.Set(cacheKey, parsed)
			return parsed, nil
		}

		var pse *ollama.PlanningStageError
		if errors.As(parseErr, &pse) {
			return zero, pse
		}
		if attempt == 1 {
			msg := parseErr.Error()
			if len(msg) > 800 {
				msg = msg[:800]
			}
			rre := &RejectedReviewError{Message: "Planning contract failed after repair: " + msg}
			if opts.ConstrainedAnswer {
				var fa FieldAssessment
				if ParsePlanningJSON(body.Response, &fa) == nil {
					rre.RejectedReview = &fa
				}
			}
			var irp *InvalidReviewPremiseError
			if errors.As(parseErr, &irp) {
				rre.InvalidReviewFindingKeys = irp.InvalidReviewFindingKeys
			}
			return zero, rre
		}

		// Targeted field repair for bounded string/API contract issues
		if stage != "api-contract-repair" && stage != "schema-prose-repair" {
			var rawPayload any
			if ParsePlanningJSON(body.Response, &rawPayload) == nil {
				fields := FieldRepairSpec(parseErr, rawPayload)
				if len(fields) > 0 {
					apiRepair := false
					for _, f := range fields {
						if f.Contract != nil || f.Platform != nil {
							apiRepair = true
							break
						}
					}
					if stage == "design" || stage == "design-obligations" || !apiRepair {
						semRepair := apiRepair && opts.Thinking
						repStage := "schema-prose-repair"
						if apiRepair {
							repStage = "api-contract-repair"
						}
						patches, pErr := StructuredCall[fieldRepairPatchResp](ctx, modelName, FieldRepairJSONSchema(fields), FieldRepairPrompt(fields), StructuredCallOptions{
							Client:         opts.Client,
							TimeoutMs:      timeoutMs,
							DeadlineAt:     opts.DeadlineAt,
							Thinking:       semRepair,
							ReasonedRepair: semRepair,
							Reasoning:      opts.Reasoning,
							Stage:          repStage,
							ForceFresh:     true,
						}, func(pr fieldRepairPatchResp) error {
							repaired, err := ApplyFieldRepairs(rawPayload, fields, pr.Replacements)
							if err != nil {
								return err
							}
							rb, _ := json.Marshal(repaired)
							var check T
							if err := json.Unmarshal(rb, &check); err != nil {
								return err
							}
							if validate != nil {
								return validate(check)
							}
							return nil
						})
						if pErr == nil {
							repaired, err := ApplyFieldRepairs(rawPayload, fields, patches.Replacements)
							if err == nil {
								rb, _ := json.Marshal(repaired)
								var finalParsed T
								if json.Unmarshal(rb, &finalParsed) == nil && (validate == nil || validate(finalParsed) == nil) {
									opts.Cache.Set(cacheKey, finalParsed)
									return finalParsed, nil
								}
							}
						}
					}
				}
			}
		}

		errMsg := parseErr.Error()
		if len(errMsg) > 2000 {
			errMsg = errMsg[:2000]
		}
		feedback = "\nPrevious response was rejected. Produce a complete corrected response; do not drop a requirement. " + errMsg
	}
	return zero, errors.New("Structured call exhausted attempts.")
}

// Review & assessment structures

type FieldAssessmentRequirement struct {
	ID      string          `json:"id"`
	Reason  string          `json:"reason"`
	Verdict string          `json:"verdict"`
	Issues  []ReviewFinding `json:"issues"`
}

type FieldAssessment struct {
	Requirements       []FieldAssessmentRequirement `json:"requirements"`
	CrossCuttingIssues []ReviewFinding              `json:"crossCuttingIssues"`
}

type ResolvedAssessmentRequirement struct {
	ID      string   `json:"id"`
	Reason  string   `json:"reason"`
	Verdict string   `json:"verdict"`
	Issues  []string `json:"issues"`
}

type SourceCitation struct {
	CandidateFieldID string `json:"candidateFieldId"`
	SourceID         string `json:"sourceId"`
	FileID           string `json:"fileId"`
	Name             string `json:"name"`
	LineStart        int    `json:"lineStart"`
	LineEnd          int    `json:"lineEnd"`
	Quote            string `json:"quote"`
}

type ResolvedAssessment struct {
	Requirements       []ResolvedAssessmentRequirement `json:"requirements"`
	CrossCuttingIssues []string                        `json:"crossCuttingIssues"`
	FieldEvidence      *FieldAssessment                `json:"fieldEvidence,omitempty"`
	SourceCitations    []SourceCitation                `json:"sourceCitations,omitempty"`
	RetrievalTargets   []map[string]string             `json:"retrievalTargets,omitempty"`
}

type ReviewField struct {
	ID          string   `json:"id"`
	Path        string   `json:"path,omitempty"`
	Requirement string   `json:"requirement"`
	Value       string   `json:"value"`
	Aliases     []string `json:"aliases,omitempty"`
}

func ReviewFields(items []TraceItem, compact bool) []ReviewField {
	var fields []ReviewField
	seen := map[string]int{}
	add := func(reqID, path, val string) {
		if len(val) < 10 {
			return
		}
		k := reqID + "\x00" + val
		if idx, ok := seen[k]; ok {
			fields[idx].Aliases = append(fields[idx].Aliases, path)
			return
		}
		seen[k] = len(fields)
		fields = append(fields, ReviewField{ID: path, Requirement: reqID, Value: val})
	}
	for _, it := range items {
		add(it.ID, it.ID+".design", it.Design)
		add(it.ID, it.ID+".title", it.Title)
		for i, a := range it.Actions {
			add(it.ID, fmt.Sprintf("%s.actions.%d", it.ID, i), a)
		}
		for i, s := range it.ExistingSymbols {
			add(it.ID, fmt.Sprintf("%s.existingSymbols.%d.action", it.ID, i), s.Action)
		}
		for i, f := range it.NewFiles {
			add(it.ID, fmt.Sprintf("%s.newFiles.%d.path", it.ID, i), f.Path)
			add(it.ID, fmt.Sprintf("%s.newFiles.%d.purpose", it.ID, i), f.Purpose)
		}
		for i, sc := range it.Scenarios {
			add(it.ID, fmt.Sprintf("%s.scenarios.%d.given", it.ID, i), sc.Given)
			add(it.ID, fmt.Sprintf("%s.scenarios.%d.when", it.ID, i), sc.When)
			add(it.ID, fmt.Sprintf("%s.scenarios.%d.then", it.ID, i), sc.Then)
		}
		for i, l := range it.Limitations {
			add(it.ID, fmt.Sprintf("%s.limitations.%d", it.ID, i), l)
		}
	}
	for _, it := range items {
		for ti, task := range it.ExecutionTasks {
			add(it.ID, fmt.Sprintf("%s.executionTasks.%d.title", it.ID, ti), task.Title)
			for di, det := range task.Details {
				covered := false
				if di < len(task.DetailSourceTexts) && task.DetailSourceTexts[di] == det && di < len(task.DetailFieldPaths) && len(task.DetailFieldPaths[di]) > 0 {
					allRef := true
					for _, ref := range task.DetailFieldPaths[di] {
						found := false
						for _, f := range fields {
							if f.Requirement == it.ID && (f.ID == ref || slices.Contains(f.Aliases, ref)) {
								found = true
								break
							}
						}
						if !found {
							allRef = false
							break
						}
					}
					covered = allRef
				}
				if !covered {
					add(it.ID, fmt.Sprintf("%s.executionTasks.%d.details.%d", it.ID, ti, di), det)
				}
			}
		}
	}
	if compact {
		for i := range fields {
			fields[i].Path = fields[i].ID
			fields[i].ID = "C" + strconv.Itoa(i+1)
		}
	}
	return fields
}

func CompileReviewItems(items []TraceItem, plan *model.Plan, catalog []model.CatalogFile) []TraceItem {
	paths := map[string]string{}
	for _, f := range catalog {
		paths[f.ID] = f.Path
	}
	attach := func(v string) string {
		return fileIDTokenRe.ReplaceAllStringFunc(v, func(id string) string {
			if p, ok := paths[id]; ok {
				return p
			}
			return id
		})
	}
	type origin struct {
		value string
		paths []string
	}
	var origins []origin
	for _, it := range items {
		for i, a := range it.Actions {
			origins = append(origins, origin{attach(a), []string{fmt.Sprintf("%s.actions.%d", it.ID, i)}})
		}
		for i, c := range it.ExistingSymbols {
			origins = append(origins, origin{attach(fmt.Sprintf("%s (%s): %s", c.Name, paths[c.FileID], c.Action)), []string{fmt.Sprintf("%s.existingSymbols.%d.action", it.ID, i)}})
		}
		for i, f := range it.NewFiles {
			origins = append(origins, origin{attach(fmt.Sprintf("PROPOSED NEW %s: %s", f.Path, f.Purpose)), []string{fmt.Sprintf("%s.newFiles.%d.path", it.ID, i), fmt.Sprintf("%s.newFiles.%d.purpose", it.ID, i)}})
		}
		for i, sc := range it.Scenarios {
			origins = append(origins, origin{attach(fmt.Sprintf("Verify: Given %s When %s Then %s", sc.Given, sc.When, sc.Then)), []string{fmt.Sprintf("%s.scenarios.%d.given", it.ID, i), fmt.Sprintf("%s.scenarios.%d.when", it.ID, i), fmt.Sprintf("%s.scenarios.%d.then", it.ID, i)}})
		}
	}
	execTasks := plan.Tasks
	if len(execTasks) > 0 {
		execTasks = execTasks[:len(execTasks)-1]
	}
	out := make([]TraceItem, len(items))
	for i, it := range items {
		var rTasks []ReviewExecTask
		for _, t := range execTasks {
			if !slices.Contains(t.Requirements, it.ID) {
				continue
			}
			dfp := make([][]string, len(t.Details))
			for j, det := range t.Details {
				for _, o := range origins {
					if o.value == det {
						dfp[j] = append(dfp[j], o.paths...)
					}
				}
			}
			rTasks = append(rTasks, ReviewExecTask{
				ID: t.ID, Title: t.Title, DependsOn: t.DependsOn, Requirements: t.Requirements,
				Details: t.Details, DetailSourceTexts: append([]string{}, t.Details...), DetailFieldPaths: dfp,
			})
		}
		it.ExecutionTasks = rTasks
		out[i] = it
	}
	return out
}

type SourceReviewEntry struct {
	indexer.EvidenceSymbol
	EvidenceID string `json:"evidenceId"`
}

func SourceReviewCatalog(evidence *SnapshotEvidence) []SourceReviewEntry {
	if evidence == nil {
		return nil
	}
	out := make([]SourceReviewEntry, len(evidence.Symbols))
	for i, s := range evidence.Symbols {
		out[i] = SourceReviewEntry{EvidenceSymbol: s, EvidenceID: "S" + strconv.Itoa(i+1)}
	}
	return out
}

type SourceReviewSpan struct {
	ID        string `json:"id"`
	SourceID  string `json:"sourceId"`
	LineStart int    `json:"lineStart"`
	LineEnd   int    `json:"lineEnd"`
}

func SourceReviewSpans(evidence *SnapshotEvidence, compactProofs bool) []SourceReviewSpan {
	var spans []SourceReviewSpan
	for _, src := range SourceReviewCatalog(evidence) {
		if src.Completeness != "complete-symbol" {
			continue
		}
		lines := strings.Split(src.Body, "\n")
		for start := 1; start <= len(lines); start += 8 {
			end := min(start+7, len(lines))
			spans = append(spans, SourceReviewSpan{
				ID:        fmt.Sprintf("%s:%d-%d", src.EvidenceID, start, end),
				SourceID:  src.EvidenceID,
				LineStart: start,
				LineEnd:   end,
			})
		}
	}
	if compactProofs {
		for i := range spans {
			spans[i].ID = "P" + strconv.Itoa(i+1)
		}
	}
	return spans
}

func RenderReviewSources(evidence *SnapshotEvidence, compactProofs bool) map[string]any {
	sources := SourceReviewCatalog(evidence)
	cat := make([]map[string]any, len(sources))
	bodies := make([]string, len(sources))
	for i, s := range sources {
		cat[i] = map[string]any{
			"evidenceId":   s.EvidenceID,
			"fileId":       s.FileID,
			"name":         s.Name,
			"completeness": s.Completeness,
			"lineCount":    len(strings.Split(s.Body, "\n")),
		}
		bodies[i] = fmt.Sprintf("SOURCE BODY %s (unchanged source; 1-based relative lines):\n%s\nEND SOURCE BODY %s", s.EvidenceID, s.Body, s.EvidenceID)
	}
	spans := SourceReviewSpans(evidence, compactProofs)
	rows := make([][]any, len(spans))
	for i, sp := range spans {
		rows[i] = []any{sp.ID, sp.SourceID, sp.LineStart, sp.LineEnd}
	}
	return map[string]any{
		"catalog": cat,
		"bodies":  strings.Join(bodies, "\n"),
		"proofs":  map[string]any{"columns": []string{"id", "sourceId", "lineStart", "lineEnd"}, "rows": rows},
	}
}

func proofBelongsToField(field ReviewField, source SourceReviewEntry, evidence *SnapshotEvidence, items []TraceItem) bool {
	catalog := SourceReviewCatalog(evidence)
	p := field.Path
	if p == "" {
		p = field.ID
	}
	var owner *SymbolClaim
	if m := existingSymPathRe.FindStringSubmatch(p); m != nil {
		idx, _ := strconv.Atoi(m[1])
		for _, it := range items {
			if it.ID == field.Requirement && idx < len(it.ExistingSymbols) {
				c := it.ExistingSymbols[idx]
				owner = &c
				break
			}
		}
	}
	nameCount := map[string]map[string]bool{}
	for _, c := range catalog {
		if nameCount[c.Name] == nil {
			nameCount[c.Name] = map[string]bool{}
		}
		nameCount[c.Name][c.FileID] = true
	}
	var matchedNames []SourceReviewEntry
	for _, cand := range catalog {
		re := regexp2.MustCompile(`(?<![A-Za-z0-9_$])`+regexp.QuoteMeta(cand.Name)+`(?![A-Za-z0-9_$])`, regexp2.None)
		if ok, _ := re.MatchString(field.Value); !ok {
			continue
		}
		if owner != nil && owner.Name == cand.Name {
			if owner.FileID == cand.FileID {
				matchedNames = append(matchedNames, cand)
			}
		} else if len(nameCount[cand.Name]) == 1 {
			matchedNames = append(matchedNames, cand)
		}
	}
	unambigCallee := len(nameCount[source.Name]) == 1
	calleeCallRe := regexp2.MustCompile(`(?<![A-Za-z0-9_$])`+regexp.QuoteMeta(source.Name)+`\s*\(`, regexp2.None)
	for _, cand := range matchedNames {
		if cand.EvidenceID == source.EvidenceID {
			return true
		}
		if unambigCallee && cand.Name != source.Name && cand.Completeness == "complete-symbol" {
			if ok, _ := calleeCallRe.MatchString(cand.Body); ok {
				return true
			}
		}
	}
	return false
}

func FieldGapOwners(field ReviewField, evidence *SnapshotEvidence, items []TraceItem) []map[string]string {
	if evidence == nil {
		return nil
	}
	p := field.Path
	if p == "" {
		p = field.ID
	}
	var item *TraceItem
	for i := range items {
		if items[i].ID == field.Requirement {
			item = &items[i]
			break
		}
	}
	var owner *SymbolClaim
	if m := existingSymPathRe.FindStringSubmatch(p); m != nil && item != nil {
		idx, _ := strconv.Atoi(m[1])
		if idx < len(item.ExistingSymbols) {
			c := item.ExistingSymbols[idx]
			owner = &c
		}
	}
	inventory := append([]AvailabilityEntry{}, evidence.Availability...)
	complete := map[string]bool{}
	for _, s := range evidence.Symbols {
		inventory = append(inventory, AvailabilityEntry{FileID: s.FileID, Name: s.Name, State: s.Completeness})
		if s.Completeness == "complete-symbol" {
			complete[s.FileID+":"+s.Name] = true
		}
	}
	seen := map[string]bool{}
	var out []map[string]string
	for _, src := range inventory {
		if (src.State != "prefix-only" && src.State != "body-not-in-packet" && src.State != "budget-excluded") || complete[src.FileID+":"+src.Name] || src.FileID == "" || src.Name == "" {
			continue
		}
		re := regexp2.MustCompile(`(?<![A-Za-z0-9_$])`+regexp.QuoteMeta(src.Name)+`(?![A-Za-z0-9_$])`, regexp2.None)
		if ok, _ := re.MatchString(field.Value); !ok {
			continue
		}
		keep := false
		if owner != nil && owner.Name == src.Name {
			keep = owner.FileID == src.FileID
		} else if item != nil {
			cands := map[string]bool{}
			for _, other := range inventory {
				if other.Name == src.Name && slices.Contains(item.FileIDs, other.FileID) {
					cands[other.FileID] = true
				}
			}
			keep = len(cands) == 1 && cands[src.FileID]
		}
		k := src.FileID + ":" + src.Name
		if keep && !seen[k] {
			seen[k] = true
			out = append(out, map[string]string{"fileId": src.FileID, "name": src.Name})
		}
	}
	return out
}

type PairedReviewTarget struct {
	ID               string
	CandidateFieldID string
	Basis            string
	RetrievalTargets []map[string]string
}

func PairedReviewTargets(items []TraceItem, evidence *SnapshotEvidence, compactProofs bool) []PairedReviewTarget {
	sources := map[string]SourceReviewEntry{}
	for _, s := range SourceReviewCatalog(evidence) {
		sources[s.EvidenceID] = s
	}
	spans := SourceReviewSpans(evidence, compactProofs)
	var out []PairedReviewTarget
	for _, field := range ReviewFields(items, true) {
		out = append(out, PairedReviewTarget{ID: field.ID + "/candidate", CandidateFieldID: field.ID, Basis: "candidate-contradiction"})
		if gaps := FieldGapOwners(field, evidence, items); len(gaps) > 0 {
			out = append(out, PairedReviewTarget{ID: field.ID + "/gap", CandidateFieldID: field.ID, Basis: "evidence-gap", RetrievalTargets: gaps})
		}
		for _, sp := range spans {
			if src, ok := sources[sp.SourceID]; ok && proofBelongsToField(field, src, evidence, items) {
				out = append(out, PairedReviewTarget{ID: field.ID + "/" + sp.ID, CandidateFieldID: field.ID, Basis: "source-contradiction@" + sp.ID})
			}
		}
	}
	return out
}

func ValidateAssessment(a *ResolvedAssessment, requirements []model.Requirement) error {
	seen := map[string]bool{}
	for _, r := range a.Requirements {
		seen[r.ID] = true
	}
	if len(seen) != len(requirements) {
		return errors.New("Reviewer must assess every requirement exactly once.")
	}
	for _, item := range a.Requirements {
		if (item.Verdict == "pass") != (len(item.Issues) == 0) {
			return errors.New("Review verdict contradicts its issues.")
		}
		if item.Verdict == "pass" && passDefectReasonRe.MatchString(item.Reason) {
			return errors.New("Invalid review premise: pass verdict describes an unresolved planned-mechanism defect. Report a grounded failed finding or explain why that mechanism is covered; an empty issue list is not a quality pass.")
		}
	}
	judgments := append([]string{}, a.CrossCuttingIssues...)
	for _, item := range a.Requirements {
		judgments = append(judgments, item.Reason)
		judgments = append(judgments, item.Issues...)
	}
	for _, j := range judgments {
		if expectCodeChangeRe.MatchString(j) {
			return errors.New("Invalid planning review: no implementation changes are expected yet. Judge whether the PROPOSED actions are sufficient and feasible, not whether they already appear in current source. Identify a concrete defect in the proposed design/actions or return no observed defect.")
		}
	}
	return nil
}

func ResolveFieldAssessment(assessment FieldAssessment, requirements []model.Requirement, items []TraceItem, sourceEvidence *SnapshotEvidence, citationHandles, pairedProofs, compactProofs bool) (*ResolvedAssessment, error) {
	targets := map[string]PairedReviewTarget{}
	for _, t := range PairedReviewTargets(items, sourceEvidence, compactProofs) {
		targets[t.ID] = t
	}
	if pairedProofs {
		var allIssues []ReviewFinding
		for _, r := range assessment.Requirements {
			allIssues = append(allIssues, r.Issues...)
		}
		allIssues = append(allIssues, assessment.CrossCuttingIssues...)
		for _, iss := range allIssues {
			if strings.HasSuffix(iss.TargetID, "/gap") {
				if _, ok := targets[iss.TargetID]; !ok {
					return nil, NewInvalidReviewPremise("Invalid review premise: an evidence gap must identify an omitted or partial existing indexed dependency owned by the candidate field. Missing future implementation, tests or planned mechanisms are candidate defects, not source retrieval requests. Select an eligible candidate/proof target and retain any real proposed-plan defect.", iss)
				}
			}
		}
	}

	fields := map[string]ReviewField{}
	for _, f := range ReviewFields(items, citationHandles) {
		fields[f.ID] = f
	}
	sources := map[string]SourceReviewEntry{}
	for _, s := range SourceReviewCatalog(sourceEvidence) {
		sources[s.EvidenceID] = s
	}
	spans := map[string]SourceReviewSpan{}
	for _, sp := range SourceReviewSpans(sourceEvidence, compactProofs) {
		spans[sp.ID] = sp
	}

	var sourceCitations []SourceCitation
	retrievalTargets := map[string]map[string]string{}
	missingOwners := map[string]map[string]string{}

	var allIssues []ReviewFinding
	for _, r := range assessment.Requirements {
		allIssues = append(allIssues, r.Issues...)
	}
	allIssues = append(allIssues, assessment.CrossCuttingIssues...)
	for _, iss := range allIssues {
		if pairedProofs {
			if t, ok := targets[iss.TargetID]; ok {
				iss.CandidateFieldID = t.CandidateFieldID
				iss.Basis = t.Basis
				if iss.Basis == "evidence-gap" {
					for _, o := range t.RetrievalTargets {
						retrievalTargets[o["fileId"]+":"+o["name"]] = o
					}
				}
			}
		}
		if iss.Basis == "candidate-contradiction" && sourceEvidence != nil && missingBodyDefRe.MatchString(iss.Defect) {
			for _, src := range sources {
				if src.Completeness != "complete-symbol" {
					nRe := regexp2.MustCompile(`(?<![A-Za-z0-9_$])`+regexp.QuoteMeta(src.Name)+`(?![A-Za-z0-9_$])`, regexp2.None)
					idRe := regexp.MustCompile(`\b` + regexp.QuoteMeta(src.EvidenceID) + `\b`)
					if ok, _ := nRe.MatchString(iss.Defect); ok || idRe.MatchString(iss.Defect) {
						missingOwners[src.FileID+":"+src.Name] = map[string]string{"fileId": src.FileID, "name": src.Name}
					}
				}
			}
		}
	}
	if len(missingOwners) > 0 {
		err := ollama.NewPlanningStageError("needs-evidence", "Reviewer needs complete captured source before treating packet omissions as candidate contradictions.", nil)
		for _, o := range missingOwners {
			err.RetrievalTargets = append(err.RetrievalTargets, o)
		}
		return nil, err
	}

	resolveIssue := func(iss ReviewFinding, reqID string) (string, error) {
		orig := iss
		if pairedProofs {
			t, ok := targets[iss.TargetID]
			if !ok {
				return "", fmt.Errorf("Unknown paired targetId: %s", iss.TargetID)
			}
			iss.CandidateFieldID = t.CandidateFieldID
			iss.Basis = t.Basis
		}
		field, ok := fields[iss.CandidateFieldID]
		if !ok || (reqID != "" && field.Requirement != reqID) {
			return "", errors.New("Reviewer field ID is not owned by the assessed requirement. Use a cross-cutting finding for another owner.")
		}
		if IsReviewNonFinding(iss) {
			return "", errors.New("Invalid review finding: positive observations and N/A are not defects or falsifying event sequences. Return no finding when no concrete defect is observed; do not replace a real defect with a positive observation.")
		}
		fp := field.Path
		if fp == "" {
			fp = field.ID
		}
		if m := existingSymPathRe.FindStringSubmatch(fp); m != nil {
			idx, _ := strconv.Atoi(m[1])
			var boundOwner string
			for _, it := range items {
				if it.ID == field.Requirement && idx < len(it.ExistingSymbols) {
					boundOwner = it.ExistingSymbols[idx].FileID
					break
				}
			}
			alleged := fileIDTokenRe.FindAllString(iss.Defect+" "+iss.Counterexample, -1)
			if boundOwner != "" && len(alleged) > 0 && !slices.Contains(alleged, boundOwner) {
				return "", errors.New("Invalid review finding: the alleged file owner differs from the selected candidate symbol owner. Audit the exact binding, not a same-named alternative. Cross-file defects must explain the actual selected owner and proposed call path.")
			}
		}
		if citationHandles && (uncheckedCoordsRe.MatchString(iss.Defect) || uncheckedCoordsRe.MatchString(iss.Counterexample)) {
			return "", errors.New("Unchecked source coordinates in review prose. Select the closed field/source targetId; the server supplies all citation coordinates and exact quotations. Do not invent or repeat line numbers in defect or counterexample.")
		}
		sourceBasis := iss.Basis == "source-contradiction" || strings.HasPrefix(iss.Basis, "source-contradiction@")
		if sourceEvidence != nil && !sourceBasis {
			for _, v := range []string{iss.Defect, iss.Counterexample} {
				if currentAbsenceRe.MatchString(v) || (implAbsenceRe.MatchString(v) && !plannedMechGapRe.MatchString(v)) || ownerAbsenceRe.MatchString(v) || futureAbsenceRe.MatchString(v) || capturedAbsenceRe.MatchString(v) {
					return "", NewInvalidReviewPremise("Invalid review premise: an uncited absence in current implementation is not a proposed-plan contradiction. This is BEFORE implementation; requested additions need not already exist. Identify a concrete contradiction or missing mechanism in the proposed actions, or select eligible complete source proof. Omitted source is not missing implementation.", orig)
				}
			}
		}
		if sourceEvidence != nil && !sourceBasis && iss.Basis == "candidate-contradiction" && verifyWordRe.MatchString(field.Value) && partialDefectRe.MatchString(iss.Defect) {
			return "", NewInvalidReviewPremise("Invalid review premise: a verification action cannot be contradicted solely because the current source packet does not establish its result. Identify a conflict among proposed actions, or cite eligible complete source proof for a source contradiction.", orig)
		}
		if citationHandles && strings.HasPrefix(iss.Basis, "source-contradiction@") {
			spID := strings.TrimPrefix(iss.Basis, "source-contradiction@")
			sp, ok := spans[spID]
			src, okSrc := sources[sp.SourceID]
			if !ok || !okSrc || src.Completeness != "complete-symbol" {
				return "", errors.New("A source contradiction requires a complete captured symbol body. Partial or unavailable bodies establish an evidence gap, not an implementation defect.")
			}
			if !proofBelongsToField(field, src, sourceEvidence, items) {
				return "", errors.New("The selected proof belongs to another symbol, not the cited candidate field or a call in its complete captured implementation. Select relevant proof; do not use an unrelated complete helper to allege missing behavior in a partial body.")
			}
			lines := strings.Split(src.Body, "\n")
			if sp.LineEnd < sp.LineStart || sp.LineEnd > len(lines) || sp.LineEnd-sp.LineStart > 7 {
				return "", errors.New("Reviewer source range is outside its selected complete symbol body or exceeds eight lines. Use the supplied relative line numbers; never invent a quotation.")
			}
			sourceCitations = append(sourceCitations, SourceCitation{
				CandidateFieldID: iss.CandidateFieldID,
				SourceID:         src.EvidenceID,
				FileID:           src.FileID,
				Name:             src.Name,
				LineStart:        sp.LineStart,
				LineEnd:          sp.LineEnd,
				Quote:            strings.Join(lines[sp.LineStart-1:sp.LineEnd], "\n"),
			})
		}
		if sourceEvidence != nil {
			var fids []string
			for _, it := range items {
				if it.ID == field.Requirement {
					fids = it.FileIDs
					break
				}
			}
			if err := AssertSourceAvailabilityProvenance([]TraceItem{{ID: field.Requirement, FileIDs: fids, Design: iss.Defect, Actions: []string{iss.Counterexample}}}, sourceEvidence, nil); err != nil {
				return "", err
			}
		}
		defect := iss.Defect
		if iss.Basis == "evidence-gap" {
			defect = "Unresolved evidence (not a proven implementation defect): " + defect
		}
		return fmt.Sprintf("Candidate: %s Defect: %s Counterexample: %s", field.Value, defect, iss.Counterexample), nil
	}

	resolvedReqs := make([]ResolvedAssessmentRequirement, len(assessment.Requirements))
	for i, r := range assessment.Requirements {
		issues := make([]string, len(r.Issues))
		for j, iss := range r.Issues {
			s, err := resolveIssue(iss, r.ID)
			if err != nil {
				return nil, err
			}
			issues[j] = s
		}
		resolvedReqs[i] = ResolvedAssessmentRequirement{ID: r.ID, Reason: r.Reason, Verdict: r.Verdict, Issues: issues}
	}
	cc := make([]string, len(assessment.CrossCuttingIssues))
	for i, iss := range assessment.CrossCuttingIssues {
		s, err := resolveIssue(iss, "")
		if err != nil {
			return nil, err
		}
		cc[i] = s
	}
	res := &ResolvedAssessment{
		Requirements:       resolvedReqs,
		CrossCuttingIssues: cc,
		FieldEvidence:      &assessment,
		SourceCitations:    sourceCitations,
	}
	if len(retrievalTargets) > 0 {
		for _, rt := range retrievalTargets {
			res.RetrievalTargets = append(res.RetrievalTargets, rt)
		}
	}
	if err := ValidateAssessment(res, requirements); err != nil {
		return nil, err
	}
	return res, nil
}
