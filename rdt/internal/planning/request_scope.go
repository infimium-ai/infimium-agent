package planning

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
)

func RequestScope(task string) []model.Requirement {
	return util.RequestScope(task)
}

func NeedsScopePlanning(task string) bool {
	return util.NeedsScopePlanning(task)
}

func ValidateScope(plan *model.Plan, task string, intent *model.RequestIntent) error {
	if intent == nil && !NeedsScopePlanning(task) {
		return nil
	}
	var scope []model.Requirement
	if intent != nil {
		scope = intent.Requirements
	} else {
		scope = RequestScope(task)
	}
	if len(scope) > 20 {
		return errors.New("This request exceeds 20 independently stated requirements; split it into linked roadmaps. No requirements were dropped.")
	}
	for _, item := range scope {
		foundReq := false
		for _, r := range plan.Requirements {
			if r.ID == item.ID && r.Text == item.Text {
				foundReq = true
				break
			}
		}
		if !foundReq {
			preview := item.Text
			if len(preview) > 100 {
				preview = preview[:100]
			}
			return fmt.Errorf("Request coverage missing %s: %s", item.ID, preview)
		}
		foundTask := false
		for _, t := range plan.Tasks {
			if slices.Contains(t.Requirements, item.ID) {
				foundTask = true
				break
			}
		}
		if !foundTask {
			return fmt.Errorf("No implementation task covers %s.", item.ID)
		}
		foundDecision := false
		if plan.Design != nil {
			prefix := item.ID + ": "
			for _, d := range plan.Design.Decisions {
				if strings.HasPrefix(d, prefix) {
					foundDecision = true
					break
				}
			}
		}
		if !foundDecision {
			return fmt.Errorf("No design decision covers %s.", item.ID)
		}
	}
	return nil
}
