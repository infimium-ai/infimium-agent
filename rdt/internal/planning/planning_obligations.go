package planning

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/infimium-ai/infimium-agent/rdt/internal/indexer"
	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
)

type ReadOwner struct {
	Path   string `json:"path"`
	Name   string `json:"name"`
	FileID string `json:"fileId,omitempty"`
	Kind   string `json:"kind,omitempty"`
}

type ObligationFlow struct {
	Action   string   `json:"action"`
	Scenario Scenario `json:"scenario"`
}

type PreparedTemporalEntry struct {
	RequirementID string         `json:"requirementId"`
	Pending       ObligationFlow `json:"pending"`
	Failed        ObligationFlow `json:"failed"`
	Superseded    ObligationFlow `json:"superseded"`
}

type CopyInteractionObj struct {
	RequirementID string   `json:"requirementId"`
	Action        string   `json:"action"`
	Scenario      Scenario `json:"scenario"`
}

type PreparedInteraction struct {
	CopyInFlight *CopyInteractionObj `json:"copyInFlight,omitempty"`
}

type PreparedObligations struct {
	Temporal    map[string]PreparedTemporalEntry `json:"temporal"`
	Access      map[string]ObligationFlow        `json:"access"`
	Interaction *PreparedInteraction             `json:"interaction,omitempty"`
}

type ObligationScope struct {
	AccessRequirements []model.Requirement
	TemporalRisks      []TemporalRisk
	CopyInteraction    bool
}

var (
	fromSelectRe       = regexp.MustCompile(`(?s)\.from\s*\(\s*['"]([^'"]+)['"]\s*\)\s*\.select\s*\(`)
	validIdentNameRe   = regexp.MustCompile(`^[_A-Za-z]\w{0,63}$`)
	widgetDataReturnRe = regexp.MustCompile(`(?:\breturn\s+|=>\s*)(?:this\.)?widget\.[A-Za-z_]\w*`)
	copyFirstPressRe   = regexp.MustCompile(`(?i)\b(?:first|initial)\b[^.;]{0,50}\b(?:tap|press|click)\b|\bfirst\s+Clipboard\.setData\s+invocation\b`)
	copyPendingRe      = regexp.MustCompile(`(?i)\b(?:in[- ]flight|pending)\b|\b(?:until|while)\b[^.;]{0,50}\b(?:first|initial)\s+(?:clipboard\s+)?(?:write|copy)\s+(?:settles?|completes?)\b`)
	copySettlesRe      = regexp.MustCompile(`(?i)\b(?:settles?|completes?|fails?|errors?)\b`)
	futureBoolGuardRe  = regexp.MustCompile(`(?i)Future\s*<\s*bool\s*>\s+(?:guard|flag)\b`)
	rapidSecondRe      = regexp.MustCompile(`(?i)\b(?:rapid|repeated|second|multiple|again)\b`)
	pendingBeforeRe    = regexp.MustCompile(`(?i)\b(?:pending|in[- ]flight|before\s+(?:the\s+)?first\s+(?:clipboard\s+)?(?:copy|write)\s+(?:settles?|completes?))\b`)
	singleWriteRe      = regexp.MustCompile(`(?i)\b(?:one|single|ignored|blocked|no duplicate)\b`)
	futureVoidAnyRe    = regexp.MustCompile(`\bFuture\s*<\s*void\s*>`)
	seqThenRe          = regexp.MustCompile(`(?i)\b(?:and\s+then|then|followed\s+by|subsequently)\b`)
	wordOrRe           = regexp.MustCompile(`(?i)\bor\b`)
	wordBothEachRe     = regexp.MustCompile(`(?i)\b(?:both|each)\b`)
	wordEachSepRe      = regexp.MustCompile(`(?i)\b(?:each|separately|independently)\b`)
)

func decodeWinBody(w SourceWindowEntry) string {
	if w.Encoding != "" {
		if dec, err := indexer.DecodeSourceWindow(indexer.EncodedSourceWindow{
			Body: w.Body, Encoding: w.Encoding, RemovedIndent: w.RemovedIndent, IndentedLines: w.IndentedLines, RawBodySha256: w.RawBodySha256,
		}); err == nil {
			return dec
		}
	}
	return w.Body
}

func CapturedReadOwners(evidence *SnapshotEvidence, catalog []model.CatalogFile) []ReadOwner {
	if evidence == nil {
		return nil
	}
	indexed := map[string]map[string]bool{}
	for _, f := range catalog {
		set := map[string]bool{}
		for _, s := range f.Symbols {
			set[s.Name] = true
		}
		indexed[f.Path] = set
	}
	for _, sp := range evidence.SourcePresence {
		if set, ok := indexed[sp.Path]; ok {
			for _, name := range sp.Names {
				set[name] = true
			}
		}
	}
	seen := map[string]bool{}
	out := []ReadOwner{}
	check := func(path, name, body string) {
		if !indexed[path][name] || !fromSelectRe.MatchString(body) {
			return
		}
		k := path + "\x00" + name
		if !seen[k] {
			seen[k] = true
			out = append(out, ReadOwner{Path: path, Name: name})
		}
	}
	for _, sym := range evidence.Symbols {
		check(sym.Path, sym.Name, sym.Body)
	}
	for _, w := range evidence.SourceWindows {
		nm := w.Caller
		if nm == "" {
			nm = w.Name
		}
		check(w.Path, nm, decodeWinBody(w))
	}
	return out
}

func AccessReadBodyRequests(evidence *SnapshotEvidence, catalog []model.CatalogFile, limit int) []ReadOwner {
	if limit <= 0 {
		limit = 2
	}
	complete := map[string]bool{}
	if evidence != nil {
		for _, s := range evidence.Symbols {
			if s.Completeness == "complete-symbol" {
				complete[s.Path+"\x00"+s.Name] = true
			}
		}
	}
	out := []ReadOwner{}
	for _, owner := range CapturedReadOwners(evidence, catalog) {
		if complete[owner.Path+"\x00"+owner.Name] {
			continue
		}
		owner.Kind = "body"
		out = append(out, owner)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func CapturedReadRelations(evidence *SnapshotEvidence, owners []ReadOwner, filterOwners bool) []string {
	if evidence == nil || (filterOwners && len(owners) == 0) {
		return []string{}
	}
	matchOwner := func(path, name string) bool {
		if !filterOwners || len(owners) == 0 {
			return true
		}
		for _, o := range owners {
			if o.Path == path && o.Name == name {
				return true
			}
		}
		return false
	}
	seen := map[string]bool{}
	out := []string{}
	scan := func(body string) {
		for _, m := range fromSelectRe.FindAllStringSubmatch(body, -1) {
			if !seen[m[1]] {
				seen[m[1]] = true
				out = append(out, m[1])
			}
		}
	}
	for _, s := range evidence.Symbols {
		if matchOwner(s.Path, s.Name) {
			scan(s.Body)
		}
	}
	for _, w := range evidence.SourceWindows {
		nm := w.Caller
		if nm == "" {
			nm = w.Name
		}
		if matchOwner(w.Path, nm) {
			scan(decodeWinBody(w))
		}
	}
	return out
}

func SourceDerivedAccessObligations(requirements []model.Requirement, evidence *SnapshotEvidence, owners []ReadOwner) *PreparedObligations {
	relations := CapturedReadRelations(evidence, owners, owners != nil)
	if len(relations) == 0 || len(relations) > 3 {
		return nil
	}
	for _, name := range relations {
		if !validIdentNameRe.MatchString(name) {
			return nil
		}
	}
	listed := strings.Join(relations, ", ")
	scope := "each of the " + listed + " relations"
	whenPrefix := "separate unauthorized"
	queryWord := "queries"
	readWord := "each read"
	if len(relations) == 1 {
		scope = "the " + listed + " relation"
		whenPrefix = "an unauthorized"
		queryWord = "query"
		readWord = "the read"
	}
	val := &PreparedObligations{
		Temporal: map[string]PreparedTemporalEntry{},
		Access:   map[string]ObligationFlow{},
	}
	for _, req := range requirements {
		val.Access[req.ID] = ObligationFlow{
			Action: fmt.Sprintf("Inspect the actual upstream data-read authorization policy for %s; identify the relation-owned enforcement boundary and repair it if missing. Test direct unauthorized reads without treating client query filters as access control.", scope),
			Scenario: Scenario{
				Given: "A caller without permission to read another vendor's order data.",
				When:  fmt.Sprintf("The caller sends %s backend SELECT %s to %s.", whenPrefix, queryWord, scope),
				Then:  fmt.Sprintf("The backend rejects %s and returns no protected order rows.", readWord),
			},
		}
	}
	if err := ValidatePreparedObligations(val, requirements, nil, requirements, evidence, PreparedObligationsContract{AccessReadOwners: owners, FilterAccessOwners: owners != nil}); err != nil {
		return nil
	}
	return val
}

func RequiresCopyInteraction(request string) bool {
	return copyWordRe.MatchString(request) && repeatedClicksRe.MatchString(request)
}

func ValidateCopyInteraction(ci *CopyInteractionObj, pathPrefix ...any) []ValidationIssue {
	var issues []ValidationIssue
	if ci == nil {
		return []ValidationIssue{{Code: "custom", Path: pathPrefix, Message: "Copy interaction obligation is required."}}
	}
	aPath := append(append([]any{}, pathPrefix...), "action")
	if len(ci.Action) < 40 {
		issues = append(issues, ValidationIssue{Code: "too_small", Type: "string", Path: aPath, Message: "action must be at least 40 characters."})
	}
	if len(ci.Action) > 350 {
		issues = append(issues, ValidationIssue{Code: "too_big", Type: "string", Maximum: 350, Path: aPath, Message: "action must be at most 350 characters."})
	}
	if !copyWordRe.MatchString(ci.Action) || !guardVerbRe.MatchString(ci.Action) || !copyPendingRe.MatchString(ci.Action) || !copyFirstPressRe.MatchString(ci.Action) || !copySettlesRe.MatchString(ci.Action) {
		issues = append(issues, ValidationIssue{Code: "custom", Path: aPath, Message: "Specify an owner-bound in-flight copy guard from the first press or first Clipboard.setData invocation until the write settles; disabling only after success cannot stop overlapping writes."})
	}
	if futureBoolGuardRe.MatchString(ci.Action) {
		issues = append(issues, ValidationIssue{Code: "custom", Path: aPath, Message: "Use a boolean in-flight flag for the pending write; Clipboard.setData returns Future<void>, not a Future<bool> guard."})
	}
	scPath := append(append([]any{}, pathPrefix...), "scenario")
	issues = append(issues, ValidateScenario(ci.Scenario, scPath...)...)
	ev := ci.Scenario.Given + " " + ci.Scenario.When
	if !rapidSecondRe.MatchString(ev) || !pendingBeforeRe.MatchString(ev) || !singleWriteRe.MatchString(ci.Scenario.Then) {
		issues = append(issues, ValidationIssue{Code: "custom", Path: scPath, Message: "Exercise a second press while the first clipboard write is pending and observe only one write."})
	}
	return issues
}

func SourceDerivedCopyObligation(requirements []model.Requirement, evidence *SnapshotEvidence, anchors []ReadOwner) *PreparedObligations {
	if evidence == nil || len(anchors) == 0 {
		return nil
	}
	hasWrite := false
	for _, row := range evidence.APIContracts {
		if row.QualifiedName == "Clipboard.setData" && futureVoidAnyRe.MatchString(row.ReturnType+" "+row.Signature) {
			hasWrite = true
			break
		}
	}
	if !hasWrite {
		return nil
	}
	owner := anchors[0]
	for _, a := range anchors {
		if a.Name == "build" {
			owner = a
			break
		}
	}
	var targetReq *model.Requirement
	for i := range requirements {
		if copyWordRe.MatchString(requirements[i].Text + " " + requirements[i].Behavior) {
			targetReq = &requirements[i]
			break
		}
	}
	if targetReq == nil {
		return nil
	}
	val := &PreparedObligations{
		Temporal: map[string]PreparedTemporalEntry{},
		Access:   map[string]ObligationFlow{},
		Interaction: &PreparedInteraction{
			CopyInFlight: &CopyInteractionObj{
				RequirementID: targetReq.ID,
				Action:        fmt.Sprintf("For the copy control rendered by %s, keep a boolean in-flight guard in its interaction state owner. Set it on the first press before awaiting Clipboard.setData; ignore repeated presses while pending, then clear it when the write settles so failure remains retryable.", owner.Name),
				Scenario: Scenario{
					Given: "The user starts copying the displayed order identifier.",
					When:  "A second rapid press occurs while the first clipboard write is pending.",
					Then:  "Only one clipboard write starts; the second press is ignored until the first write settles, after which another press can retry.",
				},
			},
		},
	}
	if err := ValidatePreparedObligations(val, []model.Requirement{*targetReq}, nil, nil, evidence, PreparedObligationsContract{CopyInteraction: true}); err != nil {
		return nil
	}
	return val
}

func ValidateAccessBoundaryFlow(flow ObligationFlow, pathPrefix ...any) []ValidationIssue {
	var issues []ValidationIssue
	aPath := append(append([]any{}, pathPrefix...), "action")
	if len(flow.Action) < 40 {
		issues = append(issues, ValidationIssue{Code: "too_small", Type: "string", Path: aPath, Message: "action must be at least 40 characters."})
	}
	if len(flow.Action) > 450 {
		issues = append(issues, ValidationIssue{Code: "too_big", Type: "string", Maximum: 450, Path: aPath, Message: "action must be at most 450 characters."})
	}
	if !HasBoundaryInspection(flow.Action) {
		issues = append(issues, ValidationIssue{Code: "custom", Path: aPath, Message: "Inspect the backend authorization policy or data-read boundary for the captured relation, then test unauthorized reads. A bare relation read boundary or a no-new-query UI check does not identify the inspected backend policy."})
	}
	scPath := append(append([]any{}, pathPrefix...), "scenario")
	issues = append(issues, ValidateScenario(flow.Scenario, scPath...)...)
	if !HasAdversarialAccessInput(flow.Scenario) {
		issues = append(issues, ValidationIssue{Code: "custom", Path: append(append([]any{}, scPath...), "given"), Message: "A denial scenario must contain an unauthorized, unauthenticated or forged/cross-tenant request in GIVEN or WHEN; an ordinary authorized success case is not a denial test."})
	}
	if !HasBackendAccessAttempt(flow.Scenario) {
		issues = append(issues, ValidationIssue{Code: "custom", Path: append(append([]any{}, scPath...), "when"), Message: "WHEN must send an unauthorized data-read request to the actual backend boundary. A clipboard operation, click or rendering widget-supplied data cannot trigger backend authorization; remove these local operations from this separate boundary test."})
	}
	if !HasAccessDenial(flow.Scenario) {
		issues = append(issues, ValidationIssue{Code: "custom", Path: append(append([]any{}, scPath...), "then"), Message: "A denial scenario THEN must specify observable rejection or no protected data returned."})
	}
	return issues
}

type PreparedObligationsContract struct {
	CurrentSelection   bool
	AccessReadOwners   []ReadOwner
	FilterAccessOwners bool
	CopyInteraction    bool
}

func ValidatePreparedObligations(val *PreparedObligations, requirements []model.Requirement, risks []TemporalRisk, accessReqs []model.Requirement, evidence *SnapshotEvidence, contract PreparedObligationsContract) error {
	if len(risks) > 4 {
		return errors.New("More than four temporal obligations require a narrower planning workflow.")
	}
	if val == nil {
		return errors.New("Prepared obligations are required.")
	}
	var issues []ValidationIssue
	reqSet := map[string]bool{}
	for _, r := range requirements {
		reqSet[r.ID] = true
	}
	riskByID := map[string]TemporalRisk{}
	for _, r := range risks {
		riskByID[r.ID] = r
		entry, ok := val.Temporal[r.ID]
		if !ok {
			issues = append(issues, ValidationIssue{Code: "custom", Path: []any{"temporal", r.ID}, Message: "Missing temporal obligation for " + r.ID})
			continue
		}
		if !reqSet[entry.RequirementID] {
			issues = append(issues, ValidationIssue{Code: "custom", Path: []any{"temporal", r.ID, "requirementId"}, Message: "Invalid requirementId for temporal obligation."})
		}
		for _, pair := range []struct {
			k string
			f ObligationFlow
		}{{"pending", entry.Pending}, {"failed", entry.Failed}, {"superseded", entry.Superseded}} {
			if len(pair.f.Action) < 20 || len(pair.f.Action) > 350 {
				issues = append(issues, ValidationIssue{Code: "too_big", Type: "string", Maximum: 350, Path: []any{"temporal", r.ID, pair.k, "action"}, Message: "Action must be 20-350 characters."})
			}
			issues = append(issues, ValidateScenario(pair.f.Scenario, "temporal", r.ID, pair.k, "scenario")...)
		}
	}
	for k := range val.Temporal {
		if _, ok := riskByID[k]; !ok {
			issues = append(issues, ValidationIssue{Code: "unrecognized_keys", Path: []any{"temporal", k}, Message: "Unknown temporal risk key: " + k})
		}
	}

	if len(risks) > 0 && len(issues) == 0 {
		var items []TraceItem
		for riskID, entry := range val.Temporal {
			risk := riskByID[riskID]
			items = append(items, TraceItem{
				ID:              entry.RequirementID,
				ExistingSymbols: []SymbolClaim{{FileID: risk.FileID, Name: risk.Reader}},
				Actions:         []string{entry.Pending.Action, entry.Failed.Action, entry.Superseded.Action},
				Scenarios:       []Scenario{entry.Pending.Scenario, entry.Failed.Scenario, entry.Superseded.Scenario},
				StateSafety: []StateSafetyRow{{
					RiskID:     riskID,
					Pending:    StateSafetyIndex{0, 0},
					Failed:     StateSafetyIndex{1, 1},
					Superseded: StateSafetyIndex{2, 2},
				}},
			})
		}
		if err := AssertTemporalCoverage(items, risks, TemporalCoverageOpts{RequireAll: true, CurrentSelection: contract.CurrentSelection}); err != nil {
			issues = append(issues, ValidationIssue{Code: "custom", Path: []any{"temporal"}, Message: err.Error()})
		}
	}

	accessReqSet := map[string]bool{}
	relations := CapturedReadRelations(evidence, contract.AccessReadOwners, contract.FilterAccessOwners)
	for _, req := range accessReqs {
		accessReqSet[req.ID] = true
		entry, ok := val.Access[req.ID]
		if !ok {
			issues = append(issues, ValidationIssue{Code: "custom", Path: []any{"access", req.ID}, Message: "Missing access obligation for " + req.ID})
			continue
		}
		issues = append(issues, ValidateAccessBoundaryFlow(entry, "access", req.ID)...)
		if err := AssertAuthorizationProvenance([]TraceItem{{ID: req.ID, Actions: []string{entry.Action}, Scenarios: []Scenario{entry.Scenario}}}, evidence); err != nil {
			issues = append(issues, ValidationIssue{Code: "custom", Path: []any{"access", req.ID}, Message: err.Error()})
		}
		for _, rel := range relations {
			if !strings.Contains(entry.Action, rel) || !strings.Contains(entry.Scenario.When, rel) {
				issues = append(issues, ValidationIssue{Code: "custom", Path: []any{"access", req.ID}, Message: fmt.Sprintf("Captured read relation %s must appear in the backend policy inspection and WHEN of the adversarial read scenario. Cover every captured branch, not only one successful lookup path.", rel)})
			}
		}
		if len(relations) > 1 {
			when := entry.Scenario.When
			sequential := false
			if len(relations) == 2 {
				p0, p1 := strings.Index(when, relations[0]), strings.Index(when, relations[1])
				n0, n1 := relations[0], relations[1]
				if p1 < p0 {
					p0, p1 = p1, p0
					n0, n1 = n1, n0
				}
				_ = n1
				if p0 >= 0 && p1 >= 0 && p0+len(n0) <= p1 {
					between := when[p0+len(n0) : p1]
					if seqThenRe.MatchString(between) && !wordOrRe.MatchString(between) && wordBothEachRe.MatchString(entry.Scenario.Then) {
						sequential = true
					}
				}
			}
			if !wordEachSepRe.MatchString(when) && !sequential {
				issues = append(issues, ValidationIssue{Code: "custom", Path: []any{"access", req.ID}, Message: "The adversarial backend read must exercise each captured relation separately; an A-or-B request does not cover both read branches."})
			}
		}
	}
	for k := range val.Access {
		if !accessReqSet[k] {
			issues = append(issues, ValidationIssue{Code: "unrecognized_keys", Path: []any{"access", k}, Message: "Unknown access obligation key: " + k})
		}
	}

	if contract.CopyInteraction {
		if val.Interaction == nil || val.Interaction.CopyInFlight == nil {
			issues = append(issues, ValidationIssue{Code: "custom", Path: []any{"interaction", "copyInFlight"}, Message: "Copy interaction obligation is required."})
		} else {
			if !reqSet[val.Interaction.CopyInFlight.RequirementID] {
				issues = append(issues, ValidationIssue{Code: "custom", Path: []any{"interaction", "copyInFlight", "requirementId"}, Message: "Invalid requirementId for copy interaction."})
			}
			issues = append(issues, ValidateCopyInteraction(val.Interaction.CopyInFlight, "interaction", "copyInFlight")...)
		}
	}
	if len(issues) > 0 {
		return &ValidationError{Issues: issues}
	}
	return nil
}

func ObligationRepairScope(prepared *PreparedObligations, requirements []model.Requirement, risks []TemporalRisk, repairIDs map[string]bool, copyInteraction bool) ObligationScope {
	selected := func(id string) bool {
		return prepared == nil || repairIDs == nil || repairIDs[id]
	}
	var acc []model.Requirement
	for _, r := range requirements {
		if RequiresAccessBoundary(r) && selected(r.ID) {
			acc = append(acc, r)
		}
	}
	var tRisks []TemporalRisk
	for _, risk := range risks {
		reqID := ""
		if prepared != nil {
			reqID = prepared.Temporal[risk.ID].RequirementID
		}
		if selected(reqID) {
			tRisks = append(tRisks, risk)
		}
	}
	ci := false
	if copyInteraction {
		ciReq := ""
		if prepared != nil && prepared.Interaction != nil && prepared.Interaction.CopyInFlight != nil {
			ciReq = prepared.Interaction.CopyInFlight.RequirementID
		}
		ci = selected(ciReq)
	}
	return ObligationScope{AccessRequirements: acc, TemporalRisks: tRisks, CopyInteraction: ci}
}

func PartitionObligationScope(scope ObligationScope) []ObligationScope {
	if !scope.CopyInteraction || len(scope.AccessRequirements) == 0 || len(scope.TemporalRisks) > 0 {
		return []ObligationScope{scope}
	}
	s1 := scope
	s1.CopyInteraction = false
	s2 := ObligationScope{CopyInteraction: true}
	return []ObligationScope{s1, s2}
}

func MergePreparedObligations(prepared, repaired *PreparedObligations, scope ObligationScope) (*PreparedObligations, error) {
	result := &PreparedObligations{
		Temporal: map[string]PreparedTemporalEntry{},
		Access:   map[string]ObligationFlow{},
	}
	if prepared != nil {
		for k, v := range prepared.Temporal {
			result.Temporal[k] = v
		}
		for k, v := range prepared.Access {
			result.Access[k] = v
		}
		if prepared.Interaction != nil {
			cp := *prepared.Interaction
			result.Interaction = &cp
		}
	}
	for _, r := range scope.TemporalRisks {
		delete(result.Temporal, r.ID)
	}
	for _, r := range scope.AccessRequirements {
		delete(result.Access, r.ID)
	}
	if repaired != nil {
		for k, v := range repaired.Temporal {
			result.Temporal[k] = v
		}
		for k, v := range repaired.Access {
			result.Access[k] = v
		}
	}
	if scope.CopyInteraction {
		if repaired == nil || repaired.Interaction == nil || repaired.Interaction.CopyInFlight == nil {
			return nil, errors.New("Copy interaction obligation missing from repair.")
		}
		cp := *repaired.Interaction
		result.Interaction = &cp
	}
	return result, nil
}

func PreparedObligationsForBatch(prepared *PreparedObligations, batch []model.Requirement) *PreparedObligations {
	ids := map[string]bool{}
	for _, r := range batch {
		ids[r.ID] = true
	}
	out := &PreparedObligations{
		Temporal: map[string]PreparedTemporalEntry{},
		Access:   map[string]ObligationFlow{},
	}
	if prepared == nil {
		return out
	}
	for k, v := range prepared.Temporal {
		if ids[v.RequirementID] {
			out.Temporal[k] = v
		}
	}
	for k, v := range prepared.Access {
		if ids[k] {
			out.Access[k] = v
		}
	}
	if prepared.Interaction != nil {
		if prepared.Interaction.CopyInFlight != nil && ids[prepared.Interaction.CopyInFlight.RequirementID] {
			cp := *prepared.Interaction
			out.Interaction = &cp
		} else {
			out.Interaction = &PreparedInteraction{}
		}
	}
	return out
}

func AttachPreparedObligations(items []TraceItem, prepared *PreparedObligations) []TraceItem {
	if prepared == nil {
		return items
	}
	out := make([]TraceItem, len(items))
	for i, item := range items {
		cp := item
		var rawSS []any
		for riskID, entry := range prepared.Temporal {
			if entry.RequirementID == item.ID {
				rawSS = append(rawSS, map[string]any{
					"riskId":     riskID,
					"pending":    entry.Pending,
					"failed":     entry.Failed,
					"superseded": entry.Superseded,
				})
			}
		}
		cp.RawStateSafety = rawSS
		if acc, ok := prepared.Access[item.ID]; ok {
			accCopy := acc
			cp.AccessBoundary = &accCopy
		}
		if prepared.Interaction != nil && prepared.Interaction.CopyInFlight != nil && prepared.Interaction.CopyInFlight.RequirementID == item.ID {
			ciCopy := *prepared.Interaction.CopyInFlight
			cp.CopyInteraction = &ciCopy
		}
		out[i] = cp
	}
	return out
}

func CompileObligationReferences(item TraceItem) (TraceItem, error) {
	if len(item.Actions) < 2 || len(item.Actions) > 6 {
		return TraceItem{}, errors.New("Item actions must have 2-6 entries before obligation compilation.")
	}
	if len(item.Scenarios) < 1 || len(item.Scenarios) > 6 {
		return TraceItem{}, errors.New("Item scenarios must have 1-6 entries before obligation compilation.")
	}
	if len(item.StateSafety) > 4 || len(item.RawStateSafety) > 4 {
		return TraceItem{}, errors.New("More than four temporal obligations require a narrower planning workflow.")
	}

	actions := append([]string{}, item.Actions...)
	scenarios := append([]Scenario{}, item.Scenarios...)
	address := func(flow ObligationFlow) StateSafetyIndex {
		ai := -1
		for i, a := range actions {
			if a == flow.Action {
				ai = i
				break
			}
		}
		if ai < 0 {
			ai = len(actions)
			actions = append(actions, flow.Action)
		}
		si := -1
		for i, s := range scenarios {
			if s == flow.Scenario {
				si = i
				break
			}
		}
		if si < 0 {
			si = len(scenarios)
			scenarios = append(scenarios, flow.Scenario)
		}
		return StateSafetyIndex{ActionIndex: ai, ScenarioIndex: si}
	}

	var compiledSS []StateSafetyRow
	if len(item.RawStateSafety) > 0 {
		for _, raw := range item.RawStateSafety {
			b, _ := json.Marshal(raw)
			var inline struct {
				RiskID     string         `json:"riskId"`
				Pending    ObligationFlow `json:"pending"`
				Failed     ObligationFlow `json:"failed"`
				Superseded ObligationFlow `json:"superseded"`
			}
			if json.Unmarshal(b, &inline) == nil && inline.Pending.Action != "" {
				compiledSS = append(compiledSS, StateSafetyRow{
					RiskID:     inline.RiskID,
					Pending:    address(inline.Pending),
					Failed:     address(inline.Failed),
					Superseded: address(inline.Superseded),
				})
			} else {
				var already StateSafetyRow
				if err := json.Unmarshal(b, &already); err != nil {
					return TraceItem{}, err
				}
				compiledSS = append(compiledSS, already)
			}
		}
	} else {
		compiledSS = item.StateSafety
	}

	hasAccess := false
	if item.AccessBoundary != nil {
		if issues := ValidateAccessBoundaryFlow(*item.AccessBoundary); len(issues) > 0 {
			return TraceItem{}, &ValidationError{Issues: issues}
		}
		address(*item.AccessBoundary)
		hasAccess = true
	}
	var copySafety *StateSafetyIndex
	if item.CopyInteraction != nil {
		if issues := ValidateCopyInteraction(item.CopyInteraction); len(issues) > 0 {
			return TraceItem{}, &ValidationError{Issues: issues}
		}
		idx := address(ObligationFlow{Action: item.CopyInteraction.Action, Scenario: item.CopyInteraction.Scenario})
		copySafety = &idx
	}

	bound := 6 + 3*len(compiledSS)
	if hasAccess {
		bound++
	}
	if copySafety != nil {
		bound++
	}
	if len(actions) > bound || len(scenarios) > bound || bound > 19 {
		return TraceItem{}, errors.New("Compiled obligations exceeded their bounded model-authored action/scenario budget.")
	}

	out := item
	out.Actions = actions
	out.Scenarios = scenarios
	out.StateSafety = compiledSS
	out.RawStateSafety = nil
	out.AccessBoundary = nil
	out.CopyInteraction = nil
	out.CopySafety = copySafety
	return out, nil
}

func AccessObligationEvidence(evidence *SnapshotEvidence, workflowOwners []ReadOwner) *SnapshotEvidence {
	if evidence == nil {
		return nil
	}
	ownerSet := map[string]bool{}
	var litRefs []map[string]any
	for _, sym := range evidence.Symbols {
		for _, res := range indexer.LiteralResources([]string{sym.Body}) {
			k, _ := json.Marshal([]string{sym.FileID, sym.Path, sym.Name})
			ownerSet[string(k)] = true
			litRefs = append(litRefs, map[string]any{
				"kind": res.Kind, "name": res.Name, "fileId": sym.FileID, "path": sym.Path, "owner": sym.Name,
				"lines": []int{sym.LineStart, sym.LineEnd},
			})
		}
	}
	for _, w := range evidence.SourceWindows {
		nm := w.Caller
		if nm == "" {
			nm = w.Name
		}
		for _, res := range indexer.LiteralResources([]string{decodeWinBody(w)}) {
			k, _ := json.Marshal([]string{w.FileID, w.Path, nm})
			ownerSet[string(k)] = true
			lines := w.Lines
			if len(lines) == 0 {
				lines = []int{w.LineStart, w.LineEnd}
			}
			litRefs = append(litRefs, map[string]any{
				"kind": res.Kind, "name": res.Name, "fileId": w.FileID, "path": w.Path, "owner": nm, "lines": lines,
			})
		}
	}
	wfPaths := map[string]bool{}
	wfIDs := map[string]bool{}
	for _, o := range workflowOwners {
		if o.Path != "" {
			wfPaths[o.Path] = true
		}
		if o.FileID != "" {
			wfIDs[o.FileID] = true
		}
	}
	loadedSet := map[string]bool{}
	for _, sym := range evidence.Symbols {
		if (wfPaths[sym.Path] || wfIDs[sym.FileID]) && widgetDataReturnRe.MatchString(sym.Body) {
			k, _ := json.Marshal([]string{sym.FileID, sym.Path, sym.Name})
			loadedSet[string(k)] = true
		}
	}
	matchKey := func(fid, path, name string) bool {
		k, _ := json.Marshal([]string{fid, path, name})
		return ownerSet[string(k)] || loadedSet[string(k)]
	}
	var keptSyms []indexer.EvidenceSymbol
	retained := map[string]bool{}
	var reqReview []map[string]any
	for _, sym := range evidence.Symbols {
		if matchKey(sym.FileID, sym.Path, sym.Name) {
			keptSyms = append(keptSyms, sym)
			k, _ := json.Marshal([]string{sym.FileID, sym.Path, sym.Name})
			retained[string(k)] = true
			reqReview = append(reqReview, map[string]any{"fileId": sym.FileID, "path": sym.Path, "name": sym.Name, "lineStart": sym.LineStart})
		}
	}
	var keptWins []SourceWindowEntry
	for _, w := range evidence.SourceWindows {
		nm := w.Caller
		if nm == "" {
			nm = w.Name
		}
		if matchKey(w.FileID, w.Path, nm) {
			keptWins = append(keptWins, w)
		}
	}
	avail := make([]AvailabilityEntry, len(evidence.Availability))
	for i, a := range evidence.Availability {
		k, _ := json.Marshal([]string{a.FileID, a.Path, a.Name})
		if retained[string(k)] {
			avail[i] = a
		} else {
			a.State = "body-not-in-packet"
			avail[i] = a
		}
	}
	lims := append([]string{}, evidence.Limitations...)
	if len(litRefs) == 0 {
		lims = append(lims, "No literal data-resource call was captured for this scope. Inspect the actual data-read boundary before naming a relation or asserting enforcement.")
	}
	cp := *evidence
	cp.Symbols = keptSyms
	cp.SourceWindows = keptWins
	cp.StateFlow = nil
	cp.APIContracts = nil
	cp.APIContractLimitations = nil
	cp.APIContractScope = ""
	cp.APIContractCoverage = ""
	cp.RequiredReviewOwners = reqReview
	cp.Availability = avail
	cp.Limitations = lims
	return &cp
}

func CopyObligationEvidence(evidence *SnapshotEvidence, anchors []ReadOwner) *SnapshotEvidence {
	if evidence == nil {
		return nil
	}
	owns := func(fid, path, name string) bool {
		for _, a := range anchors {
			if ((a.FileID != "" && a.FileID == fid) || (a.Path != "" && a.Path == path)) && a.Name == name {
				return true
			}
		}
		return false
	}
	pathSet := map[string]bool{}
	var reqReview []map[string]any
	for _, a := range anchors {
		if a.Path != "" {
			pathSet[a.Path] = true
		}
		reqReview = append(reqReview, map[string]any{"fileId": a.FileID, "path": a.Path, "name": a.Name})
	}
	var syms []indexer.EvidenceSymbol
	for _, s := range evidence.Symbols {
		if owns(s.FileID, s.Path, s.Name) {
			syms = append(syms, s)
		}
	}
	var wins []SourceWindowEntry
	for _, w := range evidence.SourceWindows {
		nm := w.Caller
		if nm == "" {
			nm = w.Name
		}
		if owns(w.FileID, w.Path, nm) {
			wins = append(wins, w)
		}
	}
	var apis []indexer.FlutterContract
	for _, c := range evidence.APIContracts {
		if c.QualifiedName == "Clipboard.setData" || c.QualifiedName == "Clipboard.getData" || c.QualifiedName == "ClipboardData.ClipboardData" {
			apis = append(apis, c)
		}
	}
	var avail []AvailabilityEntry
	for _, a := range evidence.Availability {
		if owns(a.FileID, a.Path, a.Name) {
			avail = append(avail, a)
		}
	}
	var presence []SourcePresenceEntry
	for _, p := range evidence.SourcePresence {
		if !pathSet[p.Path] {
			continue
		}
		var names []string
		for _, n := range p.Names {
			for _, a := range anchors {
				if a.Path == p.Path && a.Name == n {
					names = append(names, n)
					break
				}
			}
		}
		cp := p
		cp.Names = names
		presence = append(presence, cp)
	}
	out := *evidence
	out.Symbols = syms
	out.SourceWindows = wins
	out.Contracts = nil
	out.StateFlow = nil
	out.Authorization = nil
	out.APIContracts = apis
	out.Availability = avail
	out.SourcePresence = presence
	out.RequiredReviewOwners = reqReview
	return &out
}
