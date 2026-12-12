package planning

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
)

type ActionItem struct {
	ID           string   `json:"id"`
	Text         string   `json:"text"`
	Requirements []string `json:"requirements"`
	FileIDs      []string `json:"fileIds"`
}

type WorkUnit struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	ActionIDs []string `json:"actionIds,omitempty"`
	DependsOn []string `json:"dependsOn"`
}

type WorkGraph struct {
	Units []WorkUnit `json:"units"`
}

type WorkAssignment struct {
	Units       []WorkUnit        `json:"units"`
	Assignments map[string]string `json:"assignments"`
}

var (
	preservePrefixRe = regexp.MustCompile(`(?i)^.+?: preserve - `)
	fileIDTokenRe    = regexp.MustCompile(`\bF\d+\b`)
)

func SharedDesignWork(items []TraceItem) []map[string]any {
	out := make([]map[string]any, len(items))
	for i, item := range items {
		out[i] = map[string]any{
			"requirementId":         item.ID,
			"responsibility":        item.Title,
			"ownerInstructions":     item.ExistingSymbols,
			"implementationActions": item.Actions,
			"proposedFiles":         item.NewFiles,
		}
	}
	return out
}

func ActionCatalog(items []TraceItem, catalog []model.CatalogFile) []ActionItem {
	paths := map[string]string{}
	for _, f := range catalog {
		paths[f.ID] = f.Path
	}
	sharedOrder := []string{}
	shared := map[string]*ActionItem{}
	add := func(item TraceItem, value string) {
		owners := append([]string{}, item.FileIDs...)
		sort.Strings(owners)
		norm := wsRunRe.ReplaceAllString(strings.TrimSpace(value), " ")
		kb, _ := json.Marshal([]any{owners, norm})
		key := string(kb)
		act, ok := shared[key]
		if !ok {
			act = &ActionItem{
				ID:           "A" + strconv.Itoa(len(shared)+1),
				Text:         value,
				Requirements: []string{},
				FileIDs:      owners,
			}
			shared[key] = act
			sharedOrder = append(sharedOrder, key)
		}
		if !slices.Contains(act.Requirements, item.ID) {
			act.Requirements = append(act.Requirements, item.ID)
		}
	}

	type presEntry struct{ req, val string }
	type presGroup struct {
		fileID, name string
		entries      []presEntry
	}
	presOrder := []string{}
	preservations := map[string]*presGroup{}

	for _, item := range items {
		for _, v := range item.Actions {
			add(item, v)
		}
		for _, claim := range item.ExistingSymbols {
			val := claim.Name + " (" + paths[claim.FileID] + "): " + claim.Action
			if !preservePrefixRe.MatchString(claim.Action) {
				add(item, val)
				continue
			}
			kb, _ := json.Marshal([]string{claim.FileID, claim.Name})
			k := string(kb)
			g, ok := preservations[k]
			if !ok {
				g = &presGroup{fileID: claim.FileID, name: claim.Name}
				preservations[k] = g
				presOrder = append(presOrder, k)
			}
			g.entries = append(g.entries, presEntry{req: item.ID, val: val})
		}
		for _, f := range item.NewFiles {
			add(item, fmt.Sprintf("PROPOSED NEW %s: %s", f.Path, f.Purpose))
		}
		for _, sc := range item.Scenarios {
			add(item, fmt.Sprintf("Verify: Given %s When %s Then %s", sc.Given, sc.When, sc.Then))
		}
	}

	for _, k := range presOrder {
		g := preservations[k]
		seen := map[string]bool{}
		var unique []presEntry
		for _, e := range g.entries {
			ek := e.req + "\x00" + e.val
			if !seen[ek] {
				seen[ek] = true
				unique = append(unique, e)
			}
		}
		var val string
		if len(unique) == 1 {
			val = unique[0].val
		} else {
			parts := make([]string, len(unique))
			for i, u := range unique {
				parts[i] = u.req + ": " + u.val
			}
			val = "Preserve " + g.name + " (" + paths[g.fileID] + ") across requirements: " + strings.Join(parts, " | ")
		}
		reqSeen := map[string]bool{}
		reqs := []string{}
		for _, u := range unique {
			if !reqSeen[u.req] {
				reqSeen[u.req] = true
				reqs = append(reqs, u.req)
			}
		}
		pkb, _ := json.Marshal([]string{"preserve", g.fileID, g.name})
		pk := string(pkb)
		shared[pk] = &ActionItem{
			ID:           "A" + strconv.Itoa(len(shared)+1),
			Text:         val,
			Requirements: reqs,
			FileIDs:      []string{g.fileID},
		}
		sharedOrder = append(sharedOrder, pk)
	}

	out := make([]ActionItem, len(sharedOrder))
	for i, k := range sharedOrder {
		out[i] = *shared[k]
	}
	return out
}

func WorkAssignmentJSONSchema(actions []ActionItem) (map[string]any, error) {
	if len(actions) == 0 {
		return nil, errors.New("A unique nonempty action catalog is required.")
	}
	seen := map[string]bool{}
	for _, a := range actions {
		if seen[a.ID] {
			return nil, errors.New("A unique nonempty action catalog is required.")
		}
		seen[a.ID] = true
	}
	wIDs := make([]string, 29)
	for i := range wIDs {
		wIDs[i] = "W" + strconv.Itoa(i+1)
	}
	assignProps := map[string]any{}
	assignReq := make([]string, len(actions))
	for i, a := range actions {
		assignReq[i] = a.ID
		assignProps[a.ID] = map[string]any{"type": "string", "enum": wIDs}
	}
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"units", "assignments"},
		"properties": map[string]any{
			"units": map[string]any{
				"type":     "array",
				"minItems": 1,
				"maxItems": 29,
				"items": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"id", "title", "dependsOn"},
					"properties": map[string]any{
						"id":        map[string]any{"type": "string", "enum": wIDs},
						"title":     map[string]any{"type": "string", "minLength": 10, "maxLength": 100, "description": "Complete concise task title; no dangling preposition."},
						"dependsOn": map[string]any{"type": "array", "maxItems": 28, "items": map[string]any{"type": "string", "enum": wIDs}},
					},
				},
			},
			"assignments": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             assignReq,
				"properties":           assignProps,
			},
		},
	}, nil
}

func ResolveWorkAssignments(cand WorkAssignment, actions []ActionItem, requirements []model.Requirement, catalog []model.CatalogFile) (*WorkGraph, error) {
	if len(cand.Units) < 1 || len(cand.Units) > 29 {
		return nil, errors.New("Work units must have 1-29 items.")
	}
	units := map[string]bool{}
	for _, u := range cand.Units {
		if len(u.Title) < 10 || len(u.Title) > 100 {
			return nil, fmt.Errorf("Unit %s title must be 10-100 characters.", u.ID)
		}
		units[u.ID] = true
	}
	usedUnits := map[string]bool{}
	for actionID, unitID := range cand.Assignments {
		if !units[unitID] {
			return nil, fmt.Errorf("Action %s is assigned to undeclared work unit %s.", actionID, unitID)
		}
		usedUnits[unitID] = true
	}
	var empty []string
	for _, u := range cand.Units {
		if !usedUnits[u.ID] {
			empty = append(empty, u.ID)
		}
	}
	if len(empty) > 0 {
		return nil, fmt.Errorf("Empty work units: %s. Every declared unit must own at least one supplied action. Correct assignments or remove empty units and their dependency references; preserve every supplied action exactly once. Do not redesign the actions.", strings.Join(empty, ", "))
	}
	wg := &WorkGraph{Units: make([]WorkUnit, len(cand.Units))}
	for i, u := range cand.Units {
		var aIDs []string
		for _, a := range actions {
			if cand.Assignments[a.ID] == u.ID {
				aIDs = append(aIDs, a.ID)
			}
		}
		u.ActionIDs = aIDs
		wg.Units[i] = u
	}
	if _, err := CompileWorkGraph(*wg, actions, requirements, catalog); err != nil {
		return nil, err
	}
	return wg, nil
}

func CompileWorkGraph(work WorkGraph, actions []ActionItem, requirements []model.Requirement, catalog []model.CatalogFile) ([]model.Task, error) {
	if len(work.Units) < 1 || len(work.Units) > 29 {
		return nil, errors.New("Work graph must have 1-29 units.")
	}
	units := map[string]WorkUnit{}
	titles := map[string]bool{}
	for _, u := range work.Units {
		if _, dup := units[u.ID]; dup {
			return nil, errors.New("Duplicate work-unit ID.")
		}
		units[u.ID] = u
		lt := strings.ToLower(strings.TrimSpace(u.Title))
		if titles[lt] {
			return nil, errors.New("Duplicate work-unit responsibility title.")
		}
		titles[lt] = true
		if len(u.ActionIDs) < 1 || len(u.ActionIDs) > 30 {
			return nil, fmt.Errorf("Work unit %s must own 1-30 actions.", u.ID)
		}
	}

	byAction := map[string]ActionItem{}
	for _, a := range actions {
		byAction[a.ID] = a
	}
	assigned := map[string]bool{}
	visiting := map[string]bool{}
	orderedSet := map[string]bool{}
	var ordered []string

	var visit func(id string) error
	visit = func(id string) error {
		if visiting[id] {
			return errors.New("Work-unit dependency cycle.")
		}
		if orderedSet[id] {
			return nil
		}
		unit, ok := units[id]
		if !ok {
			return fmt.Errorf("Unknown work prerequisite %s.", id)
		}
		depSeen := map[string]bool{}
		for _, dep := range unit.DependsOn {
			if depSeen[dep] {
				return errors.New("Duplicate work prerequisite.")
			}
			depSeen[dep] = true
		}
		visiting[id] = true
		for _, dep := range unit.DependsOn {
			if err := visit(dep); err != nil {
				return err
			}
		}
		delete(visiting, id)
		orderedSet[id] = true
		ordered = append(ordered, id)
		return nil
	}

	for _, u := range work.Units {
		for _, aid := range u.ActionIDs {
			if _, ok := byAction[aid]; !ok {
				return nil, fmt.Errorf("Unknown action %s.", aid)
			}
			if assigned[aid] {
				return nil, fmt.Errorf("Shared action %s must execute exactly once.", aid)
			}
			assigned[aid] = true
		}
		if err := visit(u.ID); err != nil {
			return nil, err
		}
	}

	var missing []string
	for _, a := range actions {
		if !assigned[a.ID] {
			missing = append(missing, a.ID)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("Work decomposition omitted generated design, symbol, new-file or acceptance actions: %s. Assign these IDs exactly once without removing any already assigned action.", strings.Join(missing, ", "))
	}

	taskIDs := map[string]string{}
	for i, id := range ordered {
		taskIDs[id] = "T" + strconv.Itoa(i+1)
	}
	paths := map[string]string{}
	for _, f := range catalog {
		paths[f.ID] = f.Path
	}

	tasks := make([]model.Task, len(ordered))
	for i, id := range ordered {
		unit := units[id]
		deps := make([]string, len(unit.DependsOn))
		for j, d := range unit.DependsOn {
			deps[j] = taskIDs[d]
		}
		reqSeen := map[string]bool{}
		reqs := []string{}
		details := make([]string, len(unit.ActionIDs))
		for j, aid := range unit.ActionIDs {
			act := byAction[aid]
			for _, r := range act.Requirements {
				if !reqSeen[r] {
					reqSeen[r] = true
					reqs = append(reqs, r)
				}
			}
			details[j] = fileIDTokenRe.ReplaceAllStringFunc(act.Text, func(fid string) string {
				if p, ok := paths[fid]; ok {
					return p
				}
				return fid
			})
		}
		tasks[i] = model.Task{
			ID:           taskIDs[id],
			Title:        unit.Title,
			DependsOn:    deps,
			Requirements: reqs,
			Details:      details,
		}
	}

	for _, req := range requirements {
		covered := false
		for _, t := range tasks {
			if slices.Contains(t.Requirements, req.ID) {
				covered = true
				break
			}
		}
		if !covered {
			return nil, fmt.Errorf("No task covers %s.", req.ID)
		}
	}
	return tasks, nil
}
