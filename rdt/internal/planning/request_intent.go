package planning

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/dlclark/regexp2"
	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
)

var (
	typoCorrections = map[string]string{
		"nortification": "notification",
		"notificaton":   "notification",
		"notifcation":   "notification",
		"implimentation": "implementation",
		"impliment":     "implement",
		"schdeule":      "schedule",
		"schdeuled":     "scheduled",
	}
	addVerbRe          = regexp.MustCompile(`(?i)\b(?:add|implement|create|build|introduce)\b`)
	filterWordRe       = regexp.MustCompile(`(?i)\bfilter(?:s|ing)?\b`)
	filterCriteriaRe   = regexp.MustCompile(`(?i)\b(?:by|between|where|matching|contains|equals|criteria|range|date|dates|status|category|price|amount|vendor|customer|name|id)\b`)
	multiSpaceRe       = regexp.MustCompile(`[ \t]+`)
	tripleNewlineRe    = regexp.MustCompile(`\n{3,}`)
	alphaWordRe        = regexp.MustCompile(`(?i)\b[a-z]+\b`)
	nonEmptyLineRe     = regexp.MustCompile(`[^\r\n]+`)
	sentenceBoundaryRe = regexp2.MustCompile(`(?<=[.!?])\s+`, regexp2.None)
)

func RequiredProductQuestions(request string) []string {
	text := strings.TrimSpace(request)
	if len(strings.Fields(text)) > 9 || strings.Contains(text, "\n") {
		return nil
	}
	if !addVerbRe.MatchString(text) || !filterWordRe.MatchString(text) {
		return nil
	}
	if filterCriteriaRe.MatchString(text) {
		return nil
	}
	return []string{"Which criteria should the filter use? Describe the intended filtering behavior so Infimium does not choose it for you."}
}

func RefinePrompt(original string) (*model.PromptRefinement, error) {
	if len(strings.TrimSpace(original)) < 3 || len(original) > 8000 {
		return nil, errors.New("Describe the request in 3-8000 characters.")
	}
	normalized := strings.ReplaceAll(original, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	for i, l := range lines {
		lines[i] = multiSpaceRe.ReplaceAllString(strings.TrimSpace(l), " ")
	}
	joined := tripleNewlineRe.ReplaceAllString(strings.Join(lines, "\n"), "\n\n")
	refined := strings.TrimSpace(alphaWordRe.ReplaceAllStringFunc(joined, func(w string) string {
		if corr, ok := typoCorrections[strings.ToLower(w)]; ok {
			return corr
		}
		return w
	}))
	return &model.PromptRefinement{
		Version:     1,
		Original:    original,
		Refined:     refined,
		Changed:     refined != original,
		Policy:      "Spelling and formatting only; original wording remains authoritative.",
		RequestHash: util.SHA256String(original),
	}, nil
}

func hasLetterOrNumber(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return true
		}
	}
	return false
}

func IntentSources(original string) ([]model.IntentSource, error) {
	if _, err := RefinePrompt(original); err != nil {
		return nil, err
	}
	spans := []model.IntentSource{}
	for _, line := range nonEmptyLineRe.FindAllString(original, -1) {
		if strings.TrimSpace(line) == "User clarification:" {
			continue
		}
		parts := splitSentences(line)
		for _, part := range parts {
			src := strings.TrimSpace(part)
			if !hasLetterOrNumber(src) {
				continue
			}
			if len(src) > 1000 {
				return nil, errors.New("A request statement exceeds 1000 characters; split it into explicit sentences or bullets.")
			}
			spans = append(spans, model.IntentSource{
				ID:     "P" + strconv.Itoa(len(spans)+1),
				Source: src,
			})
		}
	}
	if len(spans) == 0 || len(spans) > 20 {
		return nil, errors.New("Use 1..20 explicit request statements; split larger work into linked roadmaps.")
	}
	return spans, nil
}

func splitSentences(line string) []string {
	runes := []rune(line)
	var parts []string
	last := 0
	m, _ := sentenceBoundaryRe.FindStringMatch(line)
	for m != nil {
		parts = append(parts, string(runes[last:m.Index]))
		last = m.Index + m.Length
		m, _ = sentenceBoundaryRe.FindNextMatch(m)
	}
	parts = append(parts, string(runes[last:]))
	return parts
}

type SourceIntentCandidate struct {
	Outcome      string `json:"outcome"`
	Requirements []struct {
		SourceID string `json:"sourceId"`
		Behavior string `json:"behavior"`
	} `json:"requirements"`
}

type IntentCandidate struct {
	Outcome      string `json:"outcome"`
	Requirements []struct {
		Source   string `json:"source"`
		Behavior string `json:"behavior"`
	} `json:"requirements"`
}

func SourceIntentJSONSchema(spans []model.IntentSource) map[string]any {
	ids := make([]string, len(spans))
	for i, s := range spans {
		ids[i] = s.ID
	}
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"outcome", "requirements"},
		"properties": map[string]any{
			"outcome": map[string]any{"type": "string", "minLength": 10, "maxLength": 450},
			"requirements": map[string]any{
				"type":     "array",
				"minItems": len(spans),
				"maxItems": len(spans),
				"items": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"sourceId", "behavior"},
					"properties": map[string]any{
						"sourceId": map[string]any{"type": "string", "enum": ids},
						"behavior": map[string]any{"type": "string", "minLength": 10, "maxLength": 500},
					},
				},
			},
		},
	}
}

func ResolveSourceIntent(cand SourceIntentCandidate, original string, spans []model.IntentSource) (*model.RequestIntent, error) {
	if len(spans) == 0 {
		var err error
		spans, err = IntentSources(original)
		if err != nil {
			return nil, err
		}
	}
	if len(cand.Outcome) < 10 || len(cand.Outcome) > 450 {
		return nil, errors.New("outcome must be 10-450 characters.")
	}
	if len(cand.Requirements) != len(spans) {
		return nil, errors.New("Each immutable request source ID must be explained exactly once.")
	}
	validIDs := map[string]bool{}
	for _, s := range spans {
		validIDs[s.ID] = true
	}
	behaviors := map[string]string{}
	for _, r := range cand.Requirements {
		if !validIDs[r.SourceID] {
			return nil, fmt.Errorf("Unknown sourceId %s.", r.SourceID)
		}
		if len(r.Behavior) < 10 || len(r.Behavior) > 500 {
			return nil, errors.New("behavior must be 10-500 characters.")
		}
		if _, dup := behaviors[r.SourceID]; dup {
			return nil, errors.New("Each immutable request source ID must be explained exactly once.")
		}
		behaviors[r.SourceID] = r.Behavior
	}
	if len(behaviors) != len(spans) {
		return nil, errors.New("Each immutable request source ID must be explained exactly once.")
	}
	ic := IntentCandidate{Outcome: cand.Outcome}
	for _, s := range spans {
		ic.Requirements = append(ic.Requirements, struct {
			Source   string `json:"source"`
			Behavior string `json:"behavior"`
		}{Source: s.Source, Behavior: behaviors[s.ID]})
	}
	validated, err := ValidateIntent(ic, original)
	if err != nil {
		return nil, err
	}
	validated.Sources = spans
	return validated, nil
}

func ValidateIntent(cand IntentCandidate, original string) (*model.RequestIntent, error) {
	if len(cand.Outcome) < 10 || len(cand.Outcome) > 450 {
		return nil, errors.New("outcome must be 10-450 characters.")
	}
	if len(cand.Requirements) < 1 || len(cand.Requirements) > 20 {
		return nil, errors.New("requirements must have 1-20 items.")
	}
	covered := make([]bool, len(original))
	for _, req := range cand.Requirements {
		if len(req.Source) < 3 || len(req.Source) > 1000 || len(req.Behavior) < 10 || len(req.Behavior) > 500 {
			return nil, errors.New("Invalid requirement source or behavior length.")
		}
		start := findUncoveredSubstring(original, req.Source, covered)
		if start < 0 {
			return nil, errors.New("Intent requirement must cite an exact, non-overlapping source statement from the current request.")
		}
		for i := start; i < start+len(req.Source); i++ {
			covered[i] = true
		}
	}
	marker := "User clarification:"
	searchFrom := 0
	for {
		idx := strings.Index(original[searchFrom:], marker)
		if idx < 0 {
			break
		}
		abs := searchFrom + idx
		for i := abs; i < abs+len(marker); i++ {
			covered[i] = true
		}
		searchFrom = abs + len(marker)
	}
	for i, r := range original {
		if (unicode.IsLetter(r) || unicode.IsNumber(r)) && !covered[i] {
			return nil, errors.New("Intent extraction dropped part of the original request. Every requested behavior and constraint must be retained.")
		}
	}
	reqs := make([]model.Requirement, len(cand.Requirements))
	for i, r := range cand.Requirements {
		reqs[i] = model.Requirement{
			ID:       "R" + strconv.Itoa(i+1),
			Text:     r.Source,
			Behavior: r.Behavior,
		}
	}
	return &model.RequestIntent{
		Version:      1,
		Original:     original,
		Outcome:      cand.Outcome,
		Requirements: reqs,
	}, nil
}

func findUncoveredSubstring(haystack, needle string, covered []bool) int {
	offset := 0
	for {
		idx := strings.Index(haystack[offset:], needle)
		if idx < 0 {
			return -1
		}
		start := offset + idx
		overlap := false
		for i := start; i < start+len(needle); i++ {
			if covered[i] {
				overlap = true
				break
			}
		}
		if !overlap {
			return start
		}
		offset = start + 1
	}
}

func FallbackIntent(original string) (*model.RequestIntent, error) {
	prompt, err := RefinePrompt(original)
	if err != nil {
		return nil, err
	}
	scope := RequestScope(original)
	for i := range scope {
		scope[i].Behavior = scope[i].Text
	}
	return &model.RequestIntent{
		Version:      1,
		Original:     original,
		Outcome:      prompt.Refined,
		Requirements: scope,
		Prompt:       prompt,
	}, nil
}

func IntentRequirements(g model.Graph) []model.Requirement {
	if g.RequestIntent != nil && len(g.RequestIntent.Requirements) > 0 {
		return g.RequestIntent.Requirements
	}
	return RequestScope(g.Task)
}
