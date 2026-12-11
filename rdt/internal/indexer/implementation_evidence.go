package indexer

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
)

var supportedEvidenceExt = map[string]bool{
	".js": true, ".jsx": true, ".mjs": true, ".ts": true, ".tsx": true, ".py": true, ".dart": true,
}

type EvidenceSymbol struct {
	ID             string           `json:"id,omitempty"`
	FileID         string           `json:"fileId,omitempty"`
	Path           string           `json:"path"`
	Name           string           `json:"name"`
	Signature      string           `json:"signature,omitempty"`
	LineStart      int              `json:"lineStart,omitempty"`
	LineEnd        int              `json:"lineEnd,omitempty"`
	Lines          []int            `json:"lines,omitempty"`
	ExcerptEndLine int              `json:"excerptEndLine,omitempty"`
	SourceSha256   string           `json:"sourceSha256,omitempty"`
	Body           string           `json:"body"`
	Completeness   string           `json:"completeness"`
	IndexedCallers []map[string]any `json:"indexedCallers,omitempty"`
}

type ImplementationEvidenceResult struct {
	Symbols     []EvidenceSymbol `json:"symbols"`
	Limitations []string         `json:"limitations"`
}

type EvidenceOptions struct {
	Parser         *CodeParser
	MaxFiles       int
	MaxChars       int
	MaxSymbolChars int
	MaxFileBytes   int
}

func AssertEvidenceCurrent(project string, samples []EvidenceSymbol, maxFileBytes int) error {
	if len(samples) == 0 {
		return nil
	}
	if maxFileBytes <= 0 {
		maxFileBytes = 1048576
	}
	root, err := filepath.EvalSymlinks(project)
	if err != nil {
		return fmt.Errorf("Planning evidence changed or became unavailable: %s. Refresh the index and regenerate; the draft was not accepted.", samples[0].Path)
	}
	checked := map[string]string{}
	for _, sample := range samples {
		fail := func() error {
			return fmt.Errorf("Planning evidence changed or became unavailable: %s. Refresh the index and regenerate; the draft was not accepted.", sample.Path)
		}
		target, err := filepath.EvalSymlinks(filepath.Join(root, sample.Path))
		if err != nil || !util.Inside(root, target) {
			return fail()
		}
		hash, ok := checked[target]
		if !ok {
			st, err := os.Stat(target)
			if err != nil || !st.Mode().IsRegular() || st.Size() > int64(maxFileBytes) {
				return fail()
			}
			raw, err := os.ReadFile(target)
			if err != nil {
				return fail()
			}
			hash = util.SHA256Hex(raw)
			checked[target] = hash
		}
		if hash != sample.SourceSha256 {
			return fail()
		}
	}
	return nil
}

func CollectImplementationEvidence(graph model.Graph, opts ...EvidenceOptions) ImplementationEvidenceResult {
	parser := NewCodeParser()
	maxFiles := 4
	maxChars := 14000
	maxSymbolChars := 6000
	maxFileBytes := 1048576
	if len(opts) > 0 {
		if opts[0].Parser != nil {
			parser = opts[0].Parser
		}
		if opts[0].MaxFiles > 0 {
			maxFiles = opts[0].MaxFiles
		}
		if opts[0].MaxChars > 0 {
			maxChars = opts[0].MaxChars
		}
		if opts[0].MaxSymbolChars > 0 {
			maxSymbolChars = opts[0].MaxSymbolChars
		}
		if opts[0].MaxFileBytes > 0 {
			maxFileBytes = opts[0].MaxFileBytes
		}
	}

	symbols := []EvidenceSymbol{}
	limitations := []string{}
	root, err := filepath.EvalSymlinks(graph.Project)
	if err != nil {
		return ImplementationEvidenceResult{Symbols: symbols, Limitations: []string{"Selected project source is unavailable; implementation bodies were not verified."}}
	}

	words := util.Terms(graph.Task)
	relevance := func(text string) int {
		ts := util.Terms(text)
		set := make(map[string]bool, len(ts))
		for _, t := range ts {
			set[t] = true
		}
		n := 0
		for _, w := range words {
			if set[w] {
				n++
			}
		}
		return n
	}

	var matched []model.GraphNode
	for _, n := range graph.Nodes {
		if n.Matched && n.Path != "" {
			matched = append(matched, n)
		}
	}
	rootSet := map[string]bool{}
	for i := 0; i < len(matched) && i < 2; i++ {
		rootSet[filepath.Join(root, matched[i].Path)] = true
	}
	var deps []model.GraphNode
	for _, n := range graph.Nodes {
		if n.Matched || n.Path == "" {
			continue
		}
		target := filepath.Join(root, n.Path)
		for _, e := range graph.Edges {
			if rootSet[filepath.Join(root, relOrAbs(root, e.From))] && filepath.Join(root, relOrAbs(root, e.To)) == target {
				deps = append(deps, n)
				break
			}
		}
	}

	var ordered []model.GraphNode
	if len(matched) >= 2 {
		ordered = append(ordered, matched[:2]...)
		ordered = append(ordered, deps...)
		ordered = append(ordered, matched[2:]...)
	} else {
		ordered = append(ordered, matched...)
		ordered = append(ordered, deps...)
	}

	used := 0
	parsedFiles := 0
	seen := map[string]bool{}
	var queues [][]EvidenceSymbol

	for _, node := range ordered {
		if parsedFiles >= maxFiles || used >= maxChars {
			break
		}
		file, err := filepath.EvalSymlinks(filepath.Join(root, node.Path))
		if err != nil {
			limitations = append(limitations, fmt.Sprintf("Implementation unavailable for %s; do not infer its behavior from its name.", node.Path))
			continue
		}
		if !util.Inside(root, file) || !supportedEvidenceExt[strings.ToLower(filepath.Ext(file))] || seen[file] {
			limitations = append(limitations, fmt.Sprintf("Implementation expansion skipped for %s: unsupported, duplicate or outside selected project.", node.Path))
			continue
		}
		seen[file] = true
		st, err := os.Stat(file)
		if err != nil || !st.Mode().IsRegular() || st.Size() > int64(maxFileBytes) {
			limitations = append(limitations, fmt.Sprintf("Implementation expansion skipped for %s: file size/type limit.", node.Path))
			continue
		}
		parsedFiles++
		before, err := os.ReadFile(file)
		if err != nil {
			limitations = append(limitations, fmt.Sprintf("Implementation unavailable for %s; do not infer its behavior from its name.", node.Path))
			continue
		}
		indexedNames := map[string]bool{}
		indexedOrder := map[string]int{}
		for idx, s := range node.Symbols {
			indexedNames[s.Name] = true
			if _, ok := indexedOrder[s.Name]; !ok {
				indexedOrder[s.Name] = idx
			}
		}
		allParsed := parser.ParseFile(file)
		var parsed []model.CodeSymbol
		for _, sym := range allParsed {
			if indexedNames[sym.Name] && sym.Type != "class" {
				parsed = append(parsed, sym)
			}
		}
		after, err := os.ReadFile(file)
		if err != nil || !bytes.Equal(before, after) {
			limitations = append(limitations, fmt.Sprintf("Source changed during expansion: %s; bodies omitted.", node.Path))
			continue
		}
		hash := util.SHA256Hex(after)
		ext := strings.ToLower(filepath.Ext(file))
		priority := func(sym model.CodeSymbol) int {
			if ext == ".dart" && sym.Type == "method" && len(sym.Name) > 0 && sym.Name[0] >= 'A' && sym.Name[0] <= 'Z' {
				return -1
			}
			return relevance(sym.Name)
		}
		var candidates []model.CodeSymbol
		for _, sym := range parsed {
			if sym.BodyText != "" {
				candidates = append(candidates, sym)
			}
		}
		sort.Slice(candidates, func(i, j int) bool {
			pi, pj := priority(candidates[i]), priority(candidates[j])
			if pi != pj {
				return pi > pj
			}
			li := len(candidates[i].Name) > 0 && candidates[i].Name[0] >= 'a' && candidates[i].Name[0] <= 'z'
			lj := len(candidates[j].Name) > 0 && candidates[j].Name[0] >= 'a' && candidates[j].Name[0] <= 'z'
			if li != lj {
				return li
			}
			if len(candidates[i].BodyText) != len(candidates[j].BodyText) {
				return len(candidates[i].BodyText) < len(candidates[j].BodyText)
			}
			return indexedOrder[candidates[i].Name] < indexedOrder[candidates[j].Name]
		})
		var q []EvidenceSymbol
		for _, sym := range candidates {
			q = append(q, EvidenceSymbol{
				Path:         node.Path,
				Name:         sym.Name,
				LineStart:    sym.LineStart,
				LineEnd:      sym.LineEnd,
				SourceSha256: hash,
				Body:         sym.BodyText,
			})
		}
		queues = append(queues, q)
		if len(parsed) == 0 {
			limitations = append(limitations, fmt.Sprintf("No indexed non-class implementations could be parsed in %s.", node.Path))
		}
	}

	for {
		anyLeft := false
		for i := range queues {
			if len(queues[i]) == 0 {
				continue
			}
			anyLeft = true
			sample := queues[i][0]
			queues[i] = queues[i][1:]
			if len(sample.Body) > maxSymbolChars && maxSymbolChars >= 128 {
				prefix := sample.Body[:maxSymbolChars]
				if nl := strings.LastIndexByte(prefix, '\n'); nl > 0 {
					sample.Body = prefix[:nl]
				} else {
					sample.Body = prefix
				}
				sample.Completeness = "prefix-only"
				sample.ExcerptEndLine = sample.LineStart + strings.Count(sample.Body, "\n")
				limitations = append(limitations, fmt.Sprintf("Partial source: %s#%s ends at line %d; later statements are omitted. Do not infer complete behavior from this excerpt.", sample.Path, sample.Name, sample.ExcerptEndLine))
			}
			if len(sample.Body) > maxSymbolChars || used+len(sample.Body) > maxChars {
				limitations = append(limitations, fmt.Sprintf("Body omitted by evidence budget: %s#%s. Its behavior is not established by its signature.", sample.Path, sample.Name))
				continue
			}
			if sample.Completeness == "" {
				sample.Completeness = "complete-symbol"
			}
			symbols = append(symbols, sample)
			used += len(sample.Body)
		}
		if !anyLeft {
			break
		}
	}
	limitations = append(limitations, "Bounded current-source sample of indexed symbols only; omitted bodies, imports and runtime behavior remain unverified.")
	return ImplementationEvidenceResult{Symbols: symbols, Limitations: limitations}
}

func relOrAbs(root, p string) string {
	if filepath.IsAbs(p) {
		if rel, err := filepath.Rel(root, p); err == nil {
			return rel
		}
	}
	return p
}
