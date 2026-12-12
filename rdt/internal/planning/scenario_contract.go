package planning

import (
	"fmt"
	"regexp"
	"strings"
)

type Scenario struct {
	Given string `json:"given"`
	When  string `json:"when"`
	Then  string `json:"then"`
}

type FieldBounds struct {
	Minimum int
	Maximum int
}

var ScenarioFieldBounds = map[string]FieldBounds{
	"given": {Minimum: 10, Maximum: 250},
	"when":  {Minimum: 10, Maximum: 250},
	"then":  {Minimum: 15, Maximum: 350},
}

var (
	scenarioMetaRe       = regexp.MustCompile(`(?i)\b(?:scenario|test case|acceptance test)\s+(?:must|should|needs? to|is required to)\s+(?:exercise|verify|cover|test|check|demonstrate)\b|^\s*(?:verify|ensure|write|add|define|include)\b`)
	scenarioWhenClauseRe = regexp.MustCompile(`[.;]\s*`)
	scenarioWhenImperRe  = regexp.MustCompile(`(?i)^\s*(?:await|handle|catch|implement|branch)\b`)
)

// ValidationIssue mirrors a ZodIssue so field-repair and contract diagnostics work identically.
type ValidationIssue struct {
	Code        string
	Path        []any
	Message     string
	Type        string
	Maximum     int
	Received    string
	FieldRepair *FieldRepairMeta
}

type FieldRepairMeta struct {
	Contract any
	Platform any
}

type ValidationError struct {
	Issues []ValidationIssue
}

func (e *ValidationError) Error() string {
	parts := make([]string, len(e.Issues))
	for i, iss := range e.Issues {
		pathParts := make([]string, len(iss.Path))
		for j, p := range iss.Path {
			pathParts[j] = fmt.Sprint(p)
		}
		if len(pathParts) > 0 {
			parts[i] = strings.Join(pathParts, ".") + ": " + iss.Message
		} else {
			parts[i] = iss.Message
		}
	}
	return strings.Join(parts, "; ")
}

func ValidateScenario(s Scenario, pathPrefix ...any) []ValidationIssue {
	var issues []ValidationIssue
	check := func(key, val string) {
		b := ScenarioFieldBounds[key]
		p := append(append([]any{}, pathPrefix...), key)
		if len(val) < b.Minimum {
			issues = append(issues, ValidationIssue{Code: "too_small", Type: "string", Path: p, Message: fmt.Sprintf("String must contain at least %d character(s)", b.Minimum)})
		}
		if len(val) > b.Maximum {
			issues = append(issues, ValidationIssue{Code: "too_big", Type: "string", Maximum: b.Maximum, Path: p, Message: fmt.Sprintf("String must contain at most %d character(s)", b.Maximum)})
		}
		if scenarioMetaRe.MatchString(val) {
			issues = append(issues, ValidationIssue{Code: "custom", Path: p, Message: "Provide a concrete GIVEN setup, WHEN event, or THEN observable result, not instructions to write or verify a scenario."})
		}
		if key == "when" {
			for _, clause := range scenarioWhenClauseRe.Split(val, -1) {
				if scenarioWhenImperRe.MatchString(clause) {
					issues = append(issues, ValidationIssue{Code: "custom", Path: p, Message: "WHEN must describe an operation or event that occurs, not instructions to await, catch or handle it."})
					break
				}
			}
		}
	}
	check("given", s.Given)
	check("when", s.When)
	check("then", s.Then)
	return issues
}

func ScenarioJSONSchema() map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"given", "when", "then"},
		"properties": map[string]any{
			"given": map[string]any{"type": "string", "minLength": 10, "maxLength": 250},
			"when":  map[string]any{"type": "string", "minLength": 10, "maxLength": 250},
			"then":  map[string]any{"type": "string", "minLength": 15, "maxLength": 350},
		},
	}
}
