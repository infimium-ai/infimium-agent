package planning

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
)

type StateSafetyIndex struct {
	ActionIndex   int `json:"actionIndex"`
	ScenarioIndex int `json:"scenarioIndex"`
}

type StateSafetyRow struct {
	RiskID     string           `json:"riskId"`
	Pending    StateSafetyIndex `json:"pending"`
	Failed     StateSafetyIndex `json:"failed"`
	Superseded StateSafetyIndex `json:"superseded"`
}

type StateFlowLink struct {
	FileID         string `json:"fileId,omitempty"`
	Path           string `json:"path,omitempty"`
	Field          string `json:"field"`
	Reader         string `json:"reader"`
	ReaderLine     int    `json:"readerLine"`
	Writer         string `json:"writer"`
	WriterLine     int    `json:"writerLine"`
	WriterHasAwait bool   `json:"writerHasAwait,omitempty"`
	Interpretation string `json:"interpretation,omitempty"`
}

type TemporalRisk struct {
	ID             string `json:"id"`
	FileID         string `json:"fileId"`
	Reader         string `json:"reader"`
	Writer         string `json:"writer"`
	Field          string `json:"field"`
	Interpretation string `json:"interpretation"`
}

type TemporalContractError struct {
	ContractIssues []string
}

func (e *TemporalContractError) Error() string {
	return strings.Join(e.ContractIssues, "\n")
}

var (
	currentSelectionRe = regexp.MustCompile(`(?i)\b(?:current|selected|active)\b[^.;\n]{0,60}\b(?:filter|query|date|range|selection|account|tenant|vendor)\b|\b(?:filter|query|date|range|selection)\b[^.;\n]{0,40}\b(?:current|selected|active)\b`)
	temporalEventRes   = map[string]*regexp.Regexp{
		"pending":    regexp.MustCompile(`(?i)\bpending|in.flight|still (?:loading|running)|before .*complet|while .*load`),
		"failed":     regexp.MustCompile(`(?i)\bfail\w*|\berror\b|\breject\w*`),
		"superseded": regexp.MustCompile(`(?i)out.of.order|\bstale\b|older .*response|newer .*response|\b(?:first|second) .*request|supersed`),
	}
	csSplitRe      = regexp.MustCompile(`(?i)[.;\n]|\b(?:and|but)\b`)
	csStaleRe      = regexp.MustCompile(`(?i)\b(?:last|previous|prior|older|old|stale)\b[^.;]{0,55}\b(?:data|result|snapshot|response|rows|_snap)\b|\b(?:data|result|snapshot|response|rows|_snap)\b[^.;]{0,40}\b(?:last|previous|prior|older|old|stale)\b`)
	csDisallowRe   = regexp.MustCompile(`(?i)\b(?:no|not|never|cannot|can't|without|discard\w*|ignor\w*|reject\w*|prevent\w*|block\w*)\b`)
	csAltRe        = regexp.MustCompile(`(?i)\beither\b|\bor uses\b|\bmay export\b`)
	csSupersededRe = regexp.MustCompile(`(?i)\b(?:discard\w*|ignor\w*|cannot|can't|never|not replace|not overwrite|prevent\w*|reject\w*)\b`)
	csBlockRe      = regexp.MustCompile(`(?i)\b(?:block\w*|disabl\w*|wait\w*|no\b|cannot|can't|not\b|prevent\w*|reject\w*)\b`)
	csIdentityRe   = regexp.MustCompile(`(?i)\b(?:generation|version|identity|token|request.id|query.key|current.request|current.query|selected.range)\b`)
	csSafeguardRe  = regexp.MustCompile(`(?i)\b(?:guard|gate|compar\w*|match\w*|invalidat\w*|discard\w*|ignor\w*|block\w*|disabl\w*|prevent\w*)\b`)
)

func RequiresCurrentSelection(request string) bool {
	return currentSelectionRe.MatchString(request)
}

func TemporalObligations(stateFlow []StateFlowLink, catalog []model.CatalogFile) []TemporalRisk {
	files := map[string]string{}
	for _, f := range catalog {
		files[f.Path] = f.ID
	}
	seen := map[string]bool{}
	out := []TemporalRisk{}
	for _, link := range stateFlow {
		if !link.WriterHasAwait {
			continue
		}
		fileID := link.FileID
		if fileID == "" {
			fileID = files[link.Path]
		}
		if fileID == "" {
			continue
		}
		id := fmt.Sprintf("%s:%s@%d:%s:%s@%d", fileID, link.Reader, link.ReaderLine, link.Field, link.Writer, link.WriterLine)
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, TemporalRisk{
			ID:             id,
			FileID:         fileID,
			Reader:         link.Reader,
			Writer:         link.Writer,
			Field:          link.Field,
			Interpretation: "Captured field reference and assignment in a writer containing await. This identifies a temporal review obligation, not a proven race or missing guard.",
		})
	}
	return out
}

type SymbolClaim struct {
	FileID      string `json:"fileId,omitempty"`
	SymbolID    string `json:"symbolId,omitempty"`
	Name        string `json:"name,omitempty"`
	Action      string `json:"action,omitempty"`
	Operation   string `json:"operation,omitempty"`
	Instruction string `json:"instruction,omitempty"`
}

type TraceItem struct {
	ID              string              `json:"id"`
	Design          string              `json:"design"`
	FileIDs         []string            `json:"fileIds"`
	ExistingSymbols []SymbolClaim       `json:"existingSymbols"`
	NewFiles        []DraftNewFile      `json:"newFiles"`
	Stage           string              `json:"stage"`
	DependsOn       []string            `json:"dependsOn"`
	Title           string              `json:"title"`
	Actions         []string            `json:"actions"`
	Scenarios       []Scenario          `json:"scenarios"`
	Limitations     []string            `json:"limitations"`
	StateSafety     []StateSafetyRow    `json:"stateSafety,omitempty"`
	RawStateSafety  []any               `json:"-"`
	AccessBoundary  *ObligationFlow     `json:"accessBoundary,omitempty"`
	CopyInteraction *CopyInteractionObj `json:"copyInteraction,omitempty"`
	CopySafety      *StateSafetyIndex   `json:"copySafety,omitempty"`
	ExecutionTasks  []ReviewExecTask    `json:"executionTasks,omitempty"`
}

type ReviewExecTask struct {
	ID                string     `json:"id"`
	Title             string     `json:"title"`
	DependsOn         []string   `json:"dependsOn"`
	Requirements      []string   `json:"requirements"`
	Details           []string   `json:"details"`
	DetailSourceTexts []string   `json:"detailSourceTexts,omitempty"`
	DetailFieldPaths  [][]string `json:"detailFieldPaths,omitempty"`
}

type TemporalCoverageOpts struct {
	RequireAll       bool
	CurrentSelection bool
}

func AssertTemporalCoverage(items []TraceItem, risks []TemporalRisk, opts TemporalCoverageOpts) error {
	byID := map[string]TemporalRisk{}
	for _, r := range risks {
		byID[r.ID] = r
	}
	covered := map[string]bool{}
	var issues []string

	for _, item := range items {
		for _, row := range item.StateSafety {
			risk, ok := byID[row.RiskID]
			if !ok || covered[row.RiskID] {
				issues = append(issues, "Temporal coverage must reference a unique captured async-state obligation.")
				continue
			}
			hasBoundOwner := false
			for _, owner := range item.ExistingSymbols {
				if owner.FileID == risk.FileID && (owner.Name == risk.Reader || owner.Name == risk.Writer) {
					hasBoundOwner = true
					break
				}
			}
			if !hasBoundOwner {
				issues = append(issues, fmt.Sprintf("%s: temporal coverage has no bound reader or writer owner.", item.ID))
			}
			scSet := map[int]bool{
				row.Pending.ScenarioIndex:    true,
				row.Failed.ScenarioIndex:     true,
				row.Superseded.ScenarioIndex: true,
			}
			if len(scSet) != 3 {
				issues = append(issues, fmt.Sprintf("%s: pending, failed and superseded flows need separate observable event sequences.", item.ID))
			}
			stateMap := []struct {
				name string
				idx  StateSafetyIndex
			}{
				{"pending", row.Pending},
				{"failed", row.Failed},
				{"superseded", row.Superseded},
			}
			for _, st := range stateMap {
				if st.idx.ActionIndex < 0 || st.idx.ActionIndex >= len(item.Actions) || st.idx.ScenarioIndex < 0 || st.idx.ScenarioIndex >= len(item.Scenarios) {
					issues = append(issues, fmt.Sprintf("%s: %s coverage references an absent action or scenario.", item.ID, st.name))
					continue
				}
				action := item.Actions[st.idx.ActionIndex]
				scenario := item.Scenarios[st.idx.ScenarioIndex]
				if !temporalEventRes[st.name].MatchString(scenario.Given + " " + scenario.When) {
					issues = append(issues, fmt.Sprintf("%s: %s coverage must exercise that event in Given/When, not just mention it in Then.", item.ID, st.name))
				}
				if !strings.Contains(action, risk.Field) && !strings.Contains(action, risk.Reader) && !strings.Contains(action, risk.Writer) {
					issues = append(issues, fmt.Sprintf("%s: %s action must address the captured field, reader or writer, not a generic preservation promise.", item.ID, st.name))
				}
				if opts.CurrentSelection {
					issues = append(issues, currentSelectionIssues(item.ID, st.name, action, scenario)...)
				}
			}
			covered[row.RiskID] = true
		}
	}
	if opts.RequireAll {
		for _, r := range risks {
			if !covered[r.ID] {
				issues = append(issues, fmt.Sprintf("Missing async-state lifecycle coverage for %s: bind concrete actions and separate pending, failed and superseded response scenarios. Existing non-null state is not evidence of freshness.", r.ID))
			}
		}
	}
	if len(issues) > 0 {
		seen := map[string]bool{}
		unique := []string{}
		for _, iss := range issues {
			if !seen[iss] {
				seen[iss] = true
				unique = append(unique, iss)
			}
		}
		return &TemporalContractError{ContractIssues: unique}
	}
	return nil
}

func currentSelectionIssues(id, state, action string, scenario Scenario) []string {
	var issues []string
	outcome := scenario.Then
	for _, s := range csSplitRe.Split(outcome, -1) {
		trimmed := strings.TrimSpace(s)
		if trimmed != "" && csStaleRe.MatchString(trimmed) && !csDisallowRe.MatchString(trimmed) {
			issues = append(issues, fmt.Sprintf("%s: %s outcome permits prior/stale results despite the requested current selection. Previously valid data is not necessarily valid for the selected query.", id, state))
			break
		}
	}
	if csAltRe.MatchString(outcome) {
		issues = append(issues, fmt.Sprintf("%s: %s needs a single observable freshness contract, not alternatives that allow stale results.", id, state))
	}
	if state == "superseded" && !csSupersededRe.MatchString(outcome) {
		issues = append(issues, fmt.Sprintf("%s: superseded response must not publish over the current selection.", id))
	}
	if state != "superseded" && !csBlockRe.MatchString(outcome) {
		issues = append(issues, fmt.Sprintf("%s: %s must prevent consumption of a result that is not valid for the current selection.", id, state))
	}
	if !csIdentityRe.MatchString(action) || !csSafeguardRe.MatchString(action) {
		issues = append(issues, fmt.Sprintf("%s: %s action needs a concrete request/query identity safeguard, not only verifying that a loader eventually completes.", id, state))
	}
	return issues
}
