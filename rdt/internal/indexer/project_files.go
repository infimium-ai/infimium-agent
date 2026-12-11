package indexer

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var commonIgnoreGlobs = []string{
	"**/.git/**", "**/.hg/**", "**/.svn/**",
	"**/node_modules/**", "**/dist/**", "**/build/**", "**/coverage/**",
	"**/.next/**", "**/.nuxt/**", "**/.turbo/**", "**/.cache/**",
	"**/chroma_db/**", "**/DerivedData/**", "**/*.framework/**", "**/*.app/**", "**/*.xcarchive/**",
	"**/.env", "**/.env.*", "**/*.db", "**/context/layer.md",
}

var flutterIgnoreGlobs = []string{
	"**/.dart_tool/**", "**/.flutter-plugins", "**/.flutter-plugins-dependencies",
	"**/ios/Pods/**", "**/macos/Pods/**", "**/android/.gradle/**",
	"**/*.g.dart", "**/*.freezed.dart",
}

var binaryExtensions = map[string]bool{
	".a": true, ".app": true, ".bin": true, ".class": true, ".dylib": true,
	".framework": true, ".jar": true, ".lock": true, ".o": true, ".pyc": true,
	".so": true, ".wasm": true, ".xcarchive": true, ".zip": true,
}

type ignoreRule struct {
	negate  bool
	dirOnly bool
	re      *regexp.Regexp
}

type IgnoreMatcher struct {
	rules []ignoreRule
}

func NewIgnoreMatcher(patterns []string) *IgnoreMatcher {
	m := &IgnoreMatcher{}
	m.Add(patterns)
	return m
}

func (m *IgnoreMatcher) Add(patterns []string) {
	for _, raw := range patterns {
		line := strings.TrimRight(raw, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		negate := false
		if strings.HasPrefix(line, "!") {
			negate = true
			line = line[1:]
		}
		dirOnly := strings.HasSuffix(line, "/")
		line = strings.TrimSuffix(line, "/")
		if line == "" {
			continue
		}
		re := compileGitignorePattern(line, dirOnly)
		if re != nil {
			m.rules = append(m.rules, ignoreRule{negate: negate, dirOnly: dirOnly, re: re})
		}
	}
}

func compileGitignorePattern(pat string, dirOnly bool) *regexp.Regexp {
	anchored := strings.HasPrefix(pat, "/")
	pat = strings.TrimPrefix(pat, "/")
	hasSlash := strings.Contains(pat, "/")

	var sb strings.Builder
	if anchored || hasSlash {
		sb.WriteString("^")
	} else {
		sb.WriteString(`(?:^|/)`)
	}

	for i := 0; i < len(pat); i++ {
		if i+2 < len(pat) && pat[i:i+3] == "**/" {
			sb.WriteString(`(?:.*/)?`)
			i += 2
		} else if i+1 < len(pat) && pat[i:i+2] == "**" {
			sb.WriteString(`.*`)
			i++
		} else if pat[i] == '*' {
			sb.WriteString(`[^/]*`)
		} else if pat[i] == '?' {
			sb.WriteString(`[^/]`)
		} else {
			sb.WriteString(regexp.QuoteMeta(string(pat[i])))
		}
	}
	if dirOnly {
		sb.WriteString(`(?:/.*)?$`)
	} else {
		sb.WriteString(`(?:/.*)?$`)
	}
	re, err := regexp.Compile(sb.String())
	if err != nil {
		return nil
	}
	return re
}

func (m *IgnoreMatcher) Ignores(relSlash string) bool {
	relSlash = strings.TrimPrefix(relSlash, "./")
	ignored := false
	for _, r := range m.rules {
		if r.re.MatchString(relSlash) {
			ignored = !r.negate
		}
	}
	return ignored
}

type ProjectFilePolicy struct {
	RootPath           string
	CanonicalRootPath  string
	Kind               string
	GlobIgnorePatterns []string
	matcher            *IgnoreMatcher
}

func CreateProjectFilePolicy(projectPath string) *ProjectFilePolicy {
	rootPath, err := filepath.Abs(projectPath)
	if err != nil {
		rootPath = projectPath
	}
	canonicalRoot, err := filepath.EvalSymlinks(rootPath)
	if err != nil {
		canonicalRoot = rootPath
	}
	kind := "generic"
	if _, err := os.Stat(filepath.Join(rootPath, "pubspec.yaml")); err == nil {
		kind = "flutter"
	}
	globs := append([]string{}, commonIgnoreGlobs...)
	if kind == "flutter" {
		globs = append(globs, flutterIgnoreGlobs...)
	}
	matcher := NewIgnoreMatcher(nil)
	for _, g := range globs {
		p := strings.TrimPrefix(g, "**/")
		if strings.HasSuffix(p, "/**") {
			p = strings.TrimSuffix(p, "/**") + "/"
		}
		matcher.Add([]string{p})
	}
	for _, name := range []string{".gitignore", ".infimiumignore"} {
		if b, err := os.ReadFile(filepath.Join(rootPath, name)); err == nil {
			matcher.Add(strings.Split(string(b), "\n"))
		}
	}
	return &ProjectFilePolicy{
		RootPath:           rootPath,
		CanonicalRootPath:  canonicalRoot,
		Kind:               kind,
		GlobIgnorePatterns: globs,
		matcher:            matcher,
	}
}

func (p *ProjectFilePolicy) IsIgnored(filePath string) bool {
	abs, err := filepath.Abs(filePath)
	if err != nil {
		return true
	}
	rel, err := filepath.Rel(p.RootPath, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		// Try canonical path
		canon, cErr := filepath.EvalSymlinks(abs)
		if cErr != nil {
			return true
		}
		rel, err = filepath.Rel(p.CanonicalRootPath, canon)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return true
		}
	}
	if rel == "." || rel == "" {
		return false
	}
	ext := strings.ToLower(filepath.Ext(abs))
	if binaryExtensions[ext] {
		return true
	}
	relSlash := filepath.ToSlash(rel)
	for _, seg := range strings.Split(relSlash, "/") {
		if strings.HasSuffix(seg, ".framework") || strings.HasSuffix(seg, ".app") || strings.HasSuffix(seg, ".xcarchive") {
			return true
		}
	}
	return p.matcher.Ignores(relSlash)
}
