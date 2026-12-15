package graph

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
)

type SymbolRow struct {
	SymbolName string
	FilePath   string
	LineStart  int
}

type RankedSymbol struct {
	SymbolRow
	Score           int
	MatchedTerms    []string
	DirectTerms     []string
	Signature       string
	IsTest          bool
	EvidenceKind    string
	Role            string
	Facts           []model.SourceFact
	SelectedSymbols []SymbolRow
}

var (
	factExtRe     = regexp.MustCompile(`\.(?:[cm]?[jt]sx?|dart|py|go|rs)$`)
	commentLineRe = regexp.MustCompile(`^\s*(?://|\*|#)`)
	testOrFixRe   = regexp.MustCompile(`(?:^|/)(?:test|tests|__tests__|fixtures)/`)
	integDirRe    = regexp.MustCompile(`(?:^|/)(?:supabase/functions|api|routes|handlers|controllers|middleware)/`)
	integEntryRe  = regexp.MustCompile(`(?:^|/)(?:server|app|index)\.[cm]?[jt]s$`)
	httpFactRe    = regexp.MustCompile(`^HTTP (?:request entry point|route registration)$`)

	factPatterns = []struct {
		fact string
		re   *regexp.Regexp
	}{
		{"HTTP request entry point", regexp.MustCompile(`\b(?:Deno\.)?serve\s*\(\s*(?:async\s*)?\(?\s*(?:req|request)\b`)},
		{"HTTP route registration", regexp.MustCompile(`\b(?:app|router)\.(?:get|post|put|delete|patch|all|use)\s*\(`)},
		{"HTTP request entry point", regexp.MustCompile(`\b(?:createServer|onRequest|onCall)\s*\(`)},
		{"HTTP method handling", regexp.MustCompile(`\b(?:req|request)\.method\b`)},
		{"Request JSON parsing", regexp.MustCompile(`\b(?:req|request)\.json\s*\(`)},
		{"Request header access (authentication must be verified)", regexp.MustCompile(`\b(?:req|request)\.headers\.(?:get|has)\s*\(`)},
		{"Supabase client initialization", regexp.MustCompile(`\bcreateClient\s*\(`)},
		{"Outbound HTTP request", regexp.MustCompile(`\bfetch\s*\(`)},
		{"Notification send operation", regexp.MustCompile(`\b(?:sendFcm|sendFcmToTokens)\s*\(`)},
		{"Unauthorized response handling", regexp.MustCompile(`status\s*:\s*(?:401|403)\b`)},
		{"Existing HTTP 429 handling", regexp.MustCompile(`status\s*:\s*429\b`)},
	}
)

func SourceFacts(root, file string) []model.SourceFact {
	real, err := filepath.EvalSymlinks(file)
	if err != nil {
		return []model.SourceFact{}
	}
	if !util.Inside(root, real) || !factExtRe.MatchString(filepath.Ext(real)) {
		return []model.SourceFact{}
	}
	st, err := os.Stat(real)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 128*1024 {
		return []model.SourceFact{}
	}
	raw, err := os.ReadFile(real)
	if err != nil {
		return []model.SourceFact{}
	}
	lines := strings.Split(string(raw), "\n")
	out := []model.SourceFact{}
	for _, pat := range factPatterns {
		for idx, line := range lines {
			if !commentLineRe.MatchString(line) && pat.re.MatchString(line) {
				out = append(out, model.SourceFact{
					Fact:   pat.fact,
					Line:   idx + 1,
					Source: "bounded-source-check",
				})
				break
			}
		}
	}
	return out
}

func FindIntegrationPoints(root string, rows []SymbolRow, intent string, maxFiles int) []RankedSymbol {
	if intent != "rate-limiting" && intent != "authentication" {
		return nil
	}
	if maxFiles <= 0 {
		maxFiles = 24
	}
	seen := map[string]bool{}
	var files []string
	firstRow := map[string]SymbolRow{}
	for _, row := range rows {
		if _, ok := firstRow[row.FilePath]; !ok {
			firstRow[row.FilePath] = row
		}
		if seen[row.FilePath] {
			continue
		}
		seen[row.FilePath] = true
		rel, err := filepath.Rel(root, row.FilePath)
		if err != nil {
			continue
		}
		relSlash := filepath.ToSlash(rel)
		if testOrFixRe.MatchString(relSlash) {
			continue
		}
		if integDirRe.MatchString(relSlash) || integEntryRe.MatchString(relSlash) {
			files = append(files, row.FilePath)
		}
	}
	sort.Slice(files, func(i, j int) bool {
		aSupa := strings.Contains(filepath.ToSlash(files[i]), "/supabase/functions/")
		bSupa := strings.Contains(filepath.ToSlash(files[j]), "/supabase/functions/")
		if aSupa != bSupa {
			return aSupa
		}
		return files[i] < files[j]
	})
	if len(files) > maxFiles {
		files = files[:maxFiles]
	}
	var out []RankedSymbol
	for _, f := range files {
		facts := SourceFacts(root, f)
		hasHTTP := false
		for _, fc := range facts {
			if httpFactRe.MatchString(fc.Fact) {
				hasHTTP = true
				break
			}
		}
		if !hasHTTP {
			continue
		}
		out = append(out, RankedSymbol{
			SymbolRow:    firstRow[f],
			Score:        4,
			MatchedTerms: []string{"request boundary"},
			EvidenceKind: "integration-point",
			Facts:        facts,
		})
	}
	return out
}
