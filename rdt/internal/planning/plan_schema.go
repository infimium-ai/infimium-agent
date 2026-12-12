package planning

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
)

var (
	reqIDRe          = regexp.MustCompile(`^R\d+$`)
	taskIDRe         = regexp.MustCompile(`^T\d+$`)
	reqPrefixRe      = regexp.MustCompile(`^R\d+:\s*`)
	wsRunRe          = regexp.MustCompile(`\s+`)
	placeholderRe    = regexp.MustCompile(`(?i)\b(?:TODO|TBD)\b|following content\s*:\s*(?:\.{3}|\x{2026})`)
	existingSymbolRe = regexp.MustCompile(`(?i)\b(?:update|modify|reuse|call|invoke)\s+(?:the\s+)?` + "`" + `([A-Za-z_$][\w$]*)` + "`" + `\s+(?:method|function|class)\b`)
	sqlInHandlerRe   = regexp.MustCompile(`(?i)(?:create|implement)\b.*(?:Postgres.*table|atomic RPC).*\bin\s+supabase/functions/.*\.ts\b`)
)

func ValidatePlanSchema(plan *model.Plan) error {
	if plan == nil {
		return errors.New("A refined plan is required.")
	}
	if len(plan.Requirements) < 1 || len(plan.Requirements) > 20 {
		return errors.New("Plan must have 1-20 requirements.")
	}
	for _, r := range plan.Requirements {
		if !reqIDRe.MatchString(r.ID) {
			return fmt.Errorf("Invalid requirement ID: %s", r.ID)
		}
		if len(r.Text) < 3 || len(r.Text) > 1000 {
			return fmt.Errorf("%s: requirement text must be 3-1000 characters.", r.ID)
		}
		if len(r.Acceptance) < 10 || len(r.Acceptance) > 2000 {
			return fmt.Errorf("%s: requirement acceptance must be 10-2000 characters.", r.ID)
		}
	}
	if plan.Design != nil {
		if len(plan.Design.Summary) < 10 || len(plan.Design.Summary) > 4000 {
			return errors.New("Design summary must be 10-4000 characters.")
		}
		if len(plan.Design.Decisions) > 20 || len(plan.Design.Risks) > 20 || len(plan.Design.References) > 40 {
			return errors.New("Design lists exceed maximum bounds.")
		}
		for _, d := range plan.Design.Decisions {
			if len(d) < 3 || len(d) > 1000 {
				return errors.New("Design decision must be 3-1000 characters.")
			}
		}
		for _, r := range plan.Design.Risks {
			if len(r) < 3 || len(r) > 1000 {
				return errors.New("Design risk must be 3-1000 characters.")
			}
		}
		for _, ref := range plan.Design.References {
			if len(ref) > 1000 {
				return errors.New("Design reference exceeds 1000 characters.")
			}
		}
	}
	if len(plan.Tasks) < 1 || len(plan.Tasks) > 30 {
		return errors.New("Plan must have 1-30 tasks.")
	}
	for _, t := range plan.Tasks {
		if !taskIDRe.MatchString(t.ID) {
			return fmt.Errorf("Invalid task ID: %s", t.ID)
		}
		if len(t.Title) < 3 || len(t.Title) > 200 {
			return fmt.Errorf("%s: task title must be 3-200 characters.", t.ID)
		}
		if len(t.DependsOn) > 30 {
			return fmt.Errorf("%s: too many dependencies.", t.ID)
		}
		for _, d := range t.DependsOn {
			if !taskIDRe.MatchString(d) {
				return fmt.Errorf("%s: invalid dependency ID %s.", t.ID, d)
			}
		}
		if len(t.Requirements) < 1 || len(t.Requirements) > 20 {
			return fmt.Errorf("%s: task must reference 1-20 requirements.", t.ID)
		}
		for _, r := range t.Requirements {
			if !reqIDRe.MatchString(r) {
				return fmt.Errorf("%s: invalid requirement reference %s.", t.ID, r)
			}
		}
		if len(t.Details) < 1 || len(t.Details) > 30 {
			return fmt.Errorf("%s: task must have 1-30 details.", t.ID)
		}
		for _, det := range t.Details {
			if len(det) < 3 || len(det) > 1000 {
				return fmt.Errorf("%s: task detail must be 3-1000 characters.", t.ID)
			}
		}
	}
	return nil
}

func ValidatePlanContent(plan *model.Plan) error {
	if plan.Design != nil {
		seen := map[string]bool{}
		for _, d := range plan.Design.Decisions {
			norm := wsRunRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(reqPrefixRe.ReplaceAllString(d, ""))), " ")
			if seen[norm] {
				return errors.New("Duplicate design decisions: each requirement needs its own design, or an explicit reference to shared work.")
			}
			seen[norm] = true
		}
	}
	for _, t := range plan.Tasks {
		for _, det := range t.Details {
			if placeholderRe.MatchString(det) {
				return fmt.Errorf("%s: placeholder task content is not an implementation plan.", t.ID)
			}
		}
	}
	return nil
}

func ValidateArchitecture(plan *model.Plan, g model.Graph) error {
	symbols := map[string]bool{}
	for _, n := range g.Nodes {
		for _, s := range n.Symbols {
			symbols[s.Name] = true
		}
	}
	var descriptions []string
	if plan.Design != nil {
		descriptions = append(descriptions, plan.Design.Decisions...)
	}
	for _, t := range plan.Tasks {
		descriptions = append(descriptions, t.Details...)
	}
	for _, desc := range descriptions {
		for _, m := range existingSymbolRe.FindAllStringSubmatch(desc, -1) {
			name := m[1]
			if !symbols[name] && symbols["_"+name] {
				return fmt.Errorf("Use the exact indexed symbol _%s; %s is not the indexed existing method. If introducing a new API, label it proposed instead of claiming it exists.", name, name)
			}
		}
	}
	if g.Intent == "rate-limiting" {
		for _, t := range plan.Tasks {
			for _, det := range t.Details {
				if sqlInHandlerRe.MatchString(det) {
					return errors.New("Define the new Postgres table and RPC in a NEW supabase/migrations/*.sql migration, not a TypeScript handler. Put storage first, shared helper second, handler wiring third, tests last.")
				}
			}
		}
	}
	return nil
}

func ValidatePlan(plan *model.Plan, g model.Graph) (*model.Plan, error) {
	if err := ValidatePlanSchema(plan); err != nil {
		return nil, err
	}
	if err := ValidatePlanContent(plan); err != nil {
		return nil, err
	}
	if err := ValidateArchitecture(plan, g); err != nil {
		return nil, err
	}
	if err := ValidateScope(plan, g.Task, g.RequestIntent); err != nil {
		return nil, err
	}
	taskMap := map[string]model.Task{}
	for _, t := range plan.Tasks {
		if _, dup := taskMap[t.ID]; dup {
			return nil, errors.New("Duplicate IDs.")
		}
		taskMap[t.ID] = t
	}
	reqSet := map[string]bool{}
	for _, r := range plan.Requirements {
		if reqSet[r.ID] {
			return nil, errors.New("Duplicate IDs.")
		}
		reqSet[r.ID] = true
	}
	paths := map[string]bool{}
	for _, n := range g.Nodes {
		paths[n.Path] = true
	}
	if plan.Design != nil {
		for _, ref := range plan.Design.References {
			if !paths[ref] {
				return nil, errors.New("Design reference is not present in indexed evidence.")
			}
		}
	}
	for _, t := range plan.Tasks {
		for _, dep := range t.DependsOn {
			if _, ok := taskMap[dep]; !ok {
				return nil, errors.New("Unknown task or requirement reference.")
			}
		}
		for _, r := range t.Requirements {
			if !reqSet[r] {
				return nil, errors.New("Unknown task or requirement reference.")
			}
		}
	}
	visiting := map[string]bool{}
	visited := map[string]bool{}
	var visit func(id string) error
	visit = func(id string) error {
		if visiting[id] {
			return errors.New("Task dependency cycle.")
		}
		if visited[id] {
			return nil
		}
		visiting[id] = true
		for _, dep := range taskMap[id].DependsOn {
			if err := visit(dep); err != nil {
				return err
			}
		}
		delete(visiting, id)
		visited[id] = true
		return nil
	}
	for _, t := range plan.Tasks {
		if err := visit(t.ID); err != nil {
			return nil, err
		}
	}
	return plan, nil
}
