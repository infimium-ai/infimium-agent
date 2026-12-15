package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/infimium-ai/infimium-agent/rdt/internal/indexer"
	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
	"gopkg.in/yaml.v3"
)

type LanguageCount struct {
	Name  string `json:"name"`
	Files int    `json:"files"`
}

type ProjectOverview struct {
	ProjectID   string          `json:"projectId"`
	Name        string          `json:"name"`
	Path        string          `json:"path"`
	Repository  *string         `json:"repository"`
	Branch      *string         `json:"branch"`
	Summary     string          `json:"summary"`
	Kind        string          `json:"kind"`
	Frameworks  []string        `json:"frameworks"`
	Languages   []LanguageCount `json:"languages"`
	EntryPoints []string        `json:"entryPoints"`
	Modules     []string        `json:"modules"`
	Commands    []string        `json:"commands"`
	GeneratedAt string          `json:"generatedAt"`
}

var (
	readmeNameRe     = regexp.MustCompile(`(?i)^readme(?:\.md|\.txt)?$`)
	readmeHeadingRe  = regexp.MustCompile(`(?m)^#\s+(.+)$`)
	gitCredsRe       = regexp.MustCompile(`//[^/@]+@`)
	genericProjNames = map[string]bool{"app": true, "application": true, "project": true, "user": true, "web": true}
	entryCandidates  = []string{"lib/main.dart", "src/index.ts", "src/index.js", "src/main.ts", "src/main.js", "app/page.tsx", "index.ts", "index.js", "main.py"}
	moduleRoots      = []string{"src", "lib", "app", "api", "services", "packages", "supabase"}
)

func ReadProjectOverview(projectPath string) ProjectOverview {
	rootPath := util.CanonicalizePathCase(projectPath)
	projectID := util.SHA256String(rootPath)
	if len(projectID) > 12 {
		projectID = projectID[:12]
	}

	var pkg map[string]any
	if b, err := os.ReadFile(filepath.Join(rootPath, "package.json")); err == nil {
		_ = json.Unmarshal(b, &pkg)
	}
	var pubspec map[string]any
	pubspecExists := false
	if b, err := os.ReadFile(filepath.Join(rootPath, "pubspec.yaml")); err == nil {
		pubspecExists = true
		_ = yaml.Unmarshal(b, &pubspec)
	}
	kind := "generic"
	if pubspecExists {
		kind = "flutter"
	}

	// Read README
	readmeText := ""
	if entries, err := os.ReadDir(rootPath); err == nil {
		for _, e := range entries {
			if !e.IsDir() && readmeNameRe.MatchString(e.Name()) {
				if b, err := os.ReadFile(filepath.Join(rootPath, e.Name())); err == nil {
					readmeText = string(b)
				}
				break
			}
		}
	}

	// Name
	name := ""
	if s, ok := pkg["name"].(string); ok && strings.TrimSpace(s) != "" {
		name = strings.TrimSpace(s)
	} else if s, ok := pubspec["name"].(string); ok && strings.TrimSpace(s) != "" {
		name = strings.TrimSpace(s)
	} else {
		name = filepath.Base(rootPath)
	}
	if genericProjNames[strings.ToLower(name)] && readmeText != "" {
		if m := readmeHeadingRe.FindStringSubmatch(readmeText); len(m) == 2 {
			if heading := strings.TrimSpace(m[1]); heading != "" {
				name = heading
			}
		}
	}

	// Summary
	summary := extractReadmeSummary(readmeText)
	if summary == "" {
		if d, ok := pkg["description"].(string); ok && strings.TrimSpace(d) != "" {
			summary = strings.TrimSpace(d)
		} else if d, ok := pubspec["description"].(string); ok && strings.TrimSpace(d) != "" {
			summary = strings.TrimSpace(d)
		} else {
			summary = name + " project."
		}
	}
	if len(summary) > 360 {
		summary = summary[:359] + "…"
	}

	// Git info
	runGit := func(args ...string) *string {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = rootPath
		var out bytes.Buffer
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil {
			return nil
		}
		s := strings.TrimSpace(out.String())
		if s == "" {
			return nil
		}
		return &s
	}
	repo := runGit("remote", "get-url", "origin")
	if repo != nil {
		clean := gitCredsRe.ReplaceAllString(*repo, "//")
		repo = &clean
	}
	branch := runGit("branch", "--show-current")

	// Frameworks
	fwSeen := map[string]bool{}
	frameworks := []string{}
	addFW := func(fw string) {
		if !fwSeen[fw] && len(frameworks) < 12 {
			fwSeen[fw] = true
			frameworks = append(frameworks, fw)
		}
	}
	if pubspecExists {
		addFW("Flutter")
	}
	allDeps := map[string]bool{}
	for _, key := range []string{"dependencies", "devDependencies"} {
		if m, ok := pkg[key].(map[string]any); ok {
			for k := range m {
				allDeps[strings.ToLower(k)] = true
			}
		}
	}
	if m, ok := pubspec["dependencies"].(map[string]any); ok {
		for k := range m {
			allDeps[strings.ToLower(k)] = true
		}
	}
	for dep := range allDeps {
		switch {
		case strings.Contains(dep, "supabase"):
			addFW("Supabase")
		case strings.Contains(dep, "firebase"):
			addFW("Firebase")
		case dep == "next":
			addFW("Next.js")
		case dep == "react":
			addFW("React")
		case dep == "vite":
			addFW("Vite")
		case dep == "express":
			addFW("Express")
		}
	}
	if st, err := os.Stat(filepath.Join(rootPath, "supabase")); err == nil && st.IsDir() {
		addFW("Supabase")
		if st2, err2 := os.Stat(filepath.Join(rootPath, "supabase", "functions")); err2 == nil && st2.IsDir() {
			addFW("Supabase Edge Functions")
		}
	}

	// Count languages respecting ProjectFilePolicy
	policy := indexer.CreateProjectFilePolicy(rootPath)
	langCounts := map[string]int{}
	_ = filepath.WalkDir(rootPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != rootPath && policy.IsIgnored(p) {
				return filepath.SkipDir
			}
			return nil
		}
		if policy.IsIgnored(p) {
			return nil
		}
		switch strings.ToLower(filepath.Ext(p)) {
		case ".dart":
			langCounts["Dart"]++
		case ".js", ".jsx", ".mjs":
			langCounts["JavaScript"]++
		case ".py":
			langCounts["Python"]++
		case ".ts", ".tsx":
			langCounts["TypeScript"]++
		}
		return nil
	})
	languages := make([]LanguageCount, 0, len(langCounts))
	for l, c := range langCounts {
		languages = append(languages, LanguageCount{Name: l, Files: c})
	}
	sort.Slice(languages, func(i, j int) bool {
		if languages[i].Files != languages[j].Files {
			return languages[i].Files > languages[j].Files
		}
		return languages[i].Name < languages[j].Name
	})

	// Entry points
	entryPoints := []string{}
	for _, cand := range entryCandidates {
		if st, err := os.Stat(filepath.Join(rootPath, filepath.FromSlash(cand))); err == nil && !st.IsDir() {
			entryPoints = append(entryPoints, cand)
		}
	}

	// Modules
	modules := []string{}
	for _, mr := range moduleRoots {
		dir := filepath.Join(rootPath, mr)
		st, err := os.Stat(dir)
		if err != nil || !st.IsDir() {
			continue
		}
		if len(modules) < 12 {
			modules = append(modules, mr)
		}
		if entries, err := os.ReadDir(dir); err == nil {
			for _, e := range entries {
				if e.IsDir() && !strings.HasPrefix(e.Name(), ".") && len(modules) < 12 {
					modules = append(modules, mr+"/"+e.Name())
				}
			}
		}
	}

	// Commands
	cmdSeen := map[string]bool{}
	commands := []string{}
	addCmd := func(c string) {
		if !cmdSeen[c] && len(commands) < 12 {
			cmdSeen[c] = true
			commands = append(commands, c)
		}
	}
	if pubspecExists {
		addCmd("flutter pub get")
		addCmd("flutter run")
		addCmd("flutter test")
	}
	if scripts, ok := pkg["scripts"].(map[string]any); ok {
		keys := make([]string, 0, len(scripts))
		for k := range scripts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			addCmd("npm run " + k)
		}
	}

	return ProjectOverview{
		ProjectID:   projectID,
		Name:        name,
		Path:        rootPath,
		Repository:  repo,
		Branch:      branch,
		Summary:     summary,
		Kind:        kind,
		Frameworks:  frameworks,
		Languages:   languages,
		EntryPoints: entryPoints,
		Modules:     modules,
		Commands:    commands,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
	}
}

func extractReadmeSummary(text string) string {
	if text == "" {
		return ""
	}
	for _, para := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n") {
		p := strings.TrimSpace(para)
		if p == "" || strings.HasPrefix(p, "#") || strings.HasPrefix(p, "![") || strings.HasPrefix(p, "```") {
			continue
		}
		clean := strings.Join(strings.Fields(p), " ")
		if len(clean) >= 24 {
			return clean
		}
	}
	return ""
}
