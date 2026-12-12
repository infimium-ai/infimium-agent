package planning

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/infimium-ai/infimium-agent/rdt/internal/indexer"
	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
)

type RetrievalRequest struct {
	Path      string `json:"path"`
	Name      string `json:"name"`
	LineStart int    `json:"lineStart,omitempty"`
	Kind      string `json:"kind"`
}

type RetrievalSymbol struct {
	ID        string `json:"id"`
	FileID    string `json:"fileId"`
	Name      string `json:"name"`
	LineStart int    `json:"lineStart"`
	Path      string `json:"path,omitempty"`
}

type RetrievalSelection struct {
	PrimarySymbolIDs       []string `json:"primarySymbolIds,omitempty"`
	ClarificationQuestions []string `json:"clarificationQuestions,omitempty"`
	Requests               []struct {
		SymbolID string `json:"symbolId"`
		Kind     string `json:"kind"`
	} `json:"requests"`
	Reason string `json:"reason"`
}

type PlanningWorkflow struct {
	Anchors []RetrievalSymbol `json:"anchors"`
	Paths   []string          `json:"paths"`
	Scope   string            `json:"scope"`
}

type RetrievalResult struct {
	SnapshotID  string                   `json:"snapshotId"`
	Symbols     []indexer.EvidenceSymbol `json:"symbols"`
	Windows     []SourceWindowEntry      `json:"windows"`
	StateFlow   []StateFlowLink          `json:"stateFlow"`
	Limitations []string                 `json:"limitations"`
	UsedChars   int                      `json:"usedChars"`
}

func MandatorySourceRequests(task string, evidence *SnapshotEvidence, catalog []model.CatalogFile) []RetrievalRequest {
	if evidence == nil {
		return nil
	}
	selected := map[string]bool{}
	for _, f := range catalog {
		selected[f.Path] = true
	}
	focus := map[string]bool{}
	for _, w := range util.Terms(task) {
		focus[w] = true
	}
	rank := func(name string) int {
		n := 0
		for _, w := range util.Terms(name) {
			if focus[w] {
				n++
			}
		}
		return n
	}
	var cands []indexer.EvidenceSymbol
	for _, s := range evidence.Symbols {
		if selected[s.Path] && s.Completeness == "prefix-only" {
			cands = append(cands, s)
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		ri, rj := rank(cands[i].Name), rank(cands[j].Name)
		if ri != rj {
			return ri > rj
		}
		return (cands[i].LineEnd - cands[i].LineStart) > (cands[j].LineEnd - cands[j].LineStart)
	})
	if len(cands) > 2 {
		cands = cands[:2]
	}
	out := make([]RetrievalRequest, len(cands))
	for i, s := range cands {
		out[i] = RetrievalRequest{Path: s.Path, Name: s.Name, LineStart: s.LineStart, Kind: "calls"}
	}
	return out
}

func CapturedCallerRequests(evidence *SnapshotEvidence, catalog []model.CatalogFile, limit int) ([]RetrievalRequest, error) {
	if limit == 0 {
		limit = 6
	}
	if limit < 1 || limit > 12 {
		return nil, errors.New("Invalid caller retrieval limit.")
	}
	if evidence == nil {
		return nil, nil
	}
	paths := map[string]bool{}
	for _, f := range catalog {
		paths[f.Path] = true
	}
	decls := map[string]map[string]bool{}
	for _, sp := range evidence.SourcePresence {
		set := map[string]bool{}
		for _, n := range sp.Names {
			set[n] = true
		}
		decls[sp.Path] = set
	}
	captured := map[string]bool{}
	for _, sym := range evidence.Symbols {
		captured[sym.Path+"\x00"+sym.Name] = true
	}
	seen := map[string]bool{}
	var out []RetrievalRequest
	for _, w := range evidence.SourceWindows {
		nm := w.Name
		if !paths[w.Path] || !decls[w.Path][nm] || captured[w.Path+"\x00"+nm] {
			continue
		}
		key := w.Path + "\x00" + nm
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, RetrievalRequest{Path: w.Path, Name: nm, Kind: "body"})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func RetrievalSymbols(catalog []model.CatalogFile) []RetrievalSymbol {
	seen := map[string]bool{}
	out := []RetrievalSymbol{}
	for _, f := range catalog {
		for _, s := range f.Symbols {
			if s.Line <= 0 {
				continue
			}
			id := fmt.Sprintf("%s:%s@%d", f.ID, s.Name, s.Line)
			if seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, RetrievalSymbol{ID: id, FileID: f.ID, Name: s.Name, LineStart: s.Line})
		}
	}
	return out
}

func SelectedSourceOwners(sourceRetrieval map[string]any, evidence *SnapshotEvidence, catalog []model.CatalogFile) []SymbolClaim {
	syms := map[string]RetrievalSymbol{}
	for _, s := range RetrievalSymbols(catalog) {
		syms[s.ID] = s
	}
	owners := map[string]string{}
	byID := map[string]model.CatalogFile{}
	for _, f := range catalog {
		owners[f.Path] = f.ID
		byID[f.ID] = f
	}
	seen := map[string]bool{}
	var out []SymbolClaim
	add := func(fid, name string) {
		k := fid + ":" + name
		if fid != "" && name != "" && !seen[k] {
			seen[k] = true
			out = append(out, SymbolClaim{FileID: fid, Name: name})
		}
	}
	if sourceRetrieval != nil {
		if reqs, ok := sourceRetrieval["requests"].([]any); ok {
			for _, raw := range reqs {
				if m, ok := raw.(map[string]any); ok {
					if sid, ok := m["symbolId"].(string); ok {
						if sym, ok := syms[sid]; ok {
							add(sym.FileID, sym.Name)
						}
					}
				}
			}
		}
	}
	if evidence != nil {
		for _, w := range evidence.SourceWindows {
			fid := owners[w.Path]
			f := byID[fid]
			for _, nm := range []string{w.Name, w.Callee} {
				if nm == "" {
					continue
				}
				for _, s := range f.Symbols {
					if s.Name == nm {
						add(fid, nm)
						break
					}
				}
			}
		}
	}
	return out
}

func CapturedBehavior(evidence *SnapshotEvidence, catalog []model.CatalogFile) map[string]any {
	owners := map[string]string{}
	for _, f := range catalog {
		owners[f.Path] = f.ID
	}
	decls := []map[string]any{}
	obs := []map[string]any{}
	if evidence != nil {
		for _, s := range evidence.Symbols {
			decls = append(decls, map[string]any{
				"fileId":       owners[s.Path],
				"name":         s.Name,
				"signature":    s.Signature,
				"completeness": s.Completeness,
			})
		}
		for _, w := range evidence.SourceWindows {
			row := map[string]any{
				"sourceId": w.ID,
				"fileId":   owners[w.Path],
				"caller":   w.Name,
				"lines":    []int{w.LineStart, w.LineEnd},
			}
			if w.Callee != "" {
				row["callee"] = w.Callee
			}
			obs = append(obs, row)
		}
	}
	return map[string]any{
		"kind":         "captured-before-state",
		"scope":        "Exact indexed declarations and captured call-site statements. Not complete semantics, runtime reachability or absence proof.",
		"declarations": decls,
		"observations": obs,
	}
}

func ResolveWorkflow(cand RetrievalSelection, symbols []RetrievalSymbol, catalog []model.CatalogFile, g model.Graph, requestedOwnerPaths []string) (*PlanningWorkflow, error) {
	byID := map[string]RetrievalSymbol{}
	for _, s := range symbols {
		byID[s.ID] = s
	}
	byFileID := map[string]model.CatalogFile{}
	for _, f := range catalog {
		byFileID[f.ID] = f
	}
	seenID := map[string]bool{}
	for _, id := range cand.PrimarySymbolIDs {
		seenID[id] = true
	}
	if len(cand.PrimarySymbolIDs) == 0 || len(seenID) != len(cand.PrimarySymbolIDs) {
		return nil, errors.New("Select unique indexed workflow anchors before designing the request.")
	}
	anchors := make([]RetrievalSymbol, len(cand.PrimarySymbolIDs))
	pathSet := map[string]bool{}
	var paths []string
	addPath := func(p string) {
		if p != "" && !pathSet[p] {
			pathSet[p] = true
			paths = append(paths, p)
		}
	}
	for i, id := range cand.PrimarySymbolIDs {
		sym, ok := byID[id]
		if !ok {
			return nil, errors.New("Workflow anchor is not owned by the selected snapshot.")
		}
		f, ok := byFileID[sym.FileID]
		if !ok {
			return nil, errors.New("Workflow anchor is not owned by the selected snapshot.")
		}
		sym.Path = f.Path
		anchors[i] = sym
		addPath(f.Path)
	}
	nodeByFile := map[string]model.GraphNode{}
	for _, n := range g.Nodes {
		nodeByFile[n.File] = n
	}
	for depth := 0; depth < 2; depth++ {
		frontier := map[string]bool{}
		for p := range pathSet {
			frontier[p] = true
		}
		for _, e := range g.Edges {
			from, ok1 := nodeByFile[e.From]
			to, ok2 := nodeByFile[e.To]
			if ok1 && ok2 && frontier[from.Path] {
				addPath(to.Path)
			}
		}
	}
	for _, p := range requestedOwnerPaths {
		addPath(p)
	}
	return &PlanningWorkflow{
		Anchors: anchors,
		Paths:   paths,
		Scope:   "Model-selected indexed workflow anchors plus captured import dependencies; not runtime reachability or complete semantics.",
	}, nil
}

func ResolveRetrieval(cand RetrievalSelection, symbols []RetrievalSymbol, catalog []model.CatalogFile) ([]RetrievalRequest, error) {
	byID := map[string]RetrievalSymbol{}
	for _, s := range symbols {
		byID[s.ID] = s
	}
	paths := map[string]string{}
	for _, f := range catalog {
		paths[f.ID] = f.Path
	}
	seen := map[string]bool{}
	out := make([]RetrievalRequest, 0, len(cand.Requests))
	for _, req := range cand.Requests {
		sym, ok := byID[req.SymbolID]
		p, hasP := paths[sym.FileID]
		key := req.SymbolID + ":" + req.Kind
		if !ok || !hasP || seen[key] {
			return nil, errors.New("Source request is unknown, ambiguously owned, or duplicated.")
		}
		seen[key] = true
		out = append(out, RetrievalRequest{Path: p, Name: sym.Name, LineStart: sym.LineStart, Kind: req.Kind})
	}
	return out, nil
}

func MergeRetrieval(evidence *SnapshotEvidence, retrieved *RetrievalResult) *SnapshotEvidence {
	if evidence == nil {
		evidence = &SnapshotEvidence{}
	}
	if retrieved == nil {
		return evidence
	}
	idKey := func(s indexer.EvidenceSymbol) string {
		return fmt.Sprintf("%s#%s#%d", s.Path, s.Name, s.LineStart)
	}
	order := []string{}
	byOwner := map[string]indexer.EvidenceSymbol{}
	for _, s := range evidence.Symbols {
		k := idKey(s)
		if _, ok := byOwner[k]; !ok {
			order = append(order, k)
		}
		byOwner[k] = s
	}
	for _, s := range retrieved.Symbols {
		k := idKey(s)
		if old, ok := byOwner[k]; !ok {
			order = append(order, k)
			byOwner[k] = s
		} else if len(s.Body) > len(old.Body) {
			byOwner[k] = s
		}
	}
	symbols := make([]indexer.EvidenceSymbol, len(order))
	for i, k := range order {
		symbols[i] = byOwner[k]
	}

	winOrder := []string{}
	winByID := map[string]SourceWindowEntry{}
	for _, w := range append(append([]SourceWindowEntry{}, evidence.SourceWindows...), retrieved.Windows...) {
		if _, ok := winByID[w.ID]; !ok {
			winOrder = append(winOrder, w.ID)
		}
		winByID[w.ID] = w
	}
	windows := make([]SourceWindowEntry, len(winOrder))
	for i, id := range winOrder {
		windows[i] = winByID[id]
	}

	sfOrder := []string{}
	sfMap := map[string]StateFlowLink{}
	for _, l := range append(append([]StateFlowLink{}, evidence.StateFlow...), retrieved.StateFlow...) {
		kb, _ := json.Marshal([]any{l.Path, l.Field, l.Reader, l.ReaderLine, l.Writer, l.WriterLine})
		k := string(kb)
		if _, ok := sfMap[k]; !ok {
			sfOrder = append(sfOrder, k)
		}
		sfMap[k] = l
	}
	stateFlow := make([]StateFlowLink, len(sfOrder))
	for i, k := range sfOrder {
		stateFlow[i] = sfMap[k]
	}

	avail := make([]AvailabilityEntry, len(evidence.Availability))
	for i, item := range evidence.Availability {
		var owned []indexer.EvidenceSymbol
		for _, s := range symbols {
			if s.Path == item.Path && s.Name == item.Name {
				owned = append(owned, s)
			}
		}
		if len(owned) == 1 {
			item.State = owned[0].Completeness
		}
		avail[i] = item
	}

	out := *evidence
	out.Symbols = symbols
	out.SourceWindows = windows
	out.StateFlow = stateFlow
	out.Availability = avail
	out.Limitations = append(append([]string{}, evidence.Limitations...), retrieved.Limitations...)
	return &out
}
