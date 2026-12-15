package util

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	camelSplitRe = regexp.MustCompile(`([a-z])([A-Z])`)
	wordRe       = regexp.MustCompile(`[a-z][a-z0-9]{2,}`)
	stopWords    = map[string]struct{}{}
)

func init() {
	for _, w := range strings.Fields("the and add with for from this that into build please want make user should feature implement improve support without using can code test ts dart lib src have mean currently only see not also where already just then them they their there does need task app admin brand load") {
		stopWords[w] = struct{}{}
	}
}

// ProjectRoot resolves symlinks and verifies that path is an existing directory.
func ProjectRoot(p string) (string, error) {
	if p == "" {
		return "", errors.New("Project must be a directory.")
	}
	root, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(root)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("Project must be a directory.")
	}
	return root, nil
}

// Within reports whether absolute path target is inside root (or equal to root).
func Within(root, target string) bool {
	if !filepath.IsAbs(target) {
		return false
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

// Inside checks whether target is inside root (matches planning-snapshot/implementation-evidence helper).
func Inside(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// NormalizeTerm corrects common known typos.
func NormalizeTerm(word string) string {
	switch word {
	case "nortification", "notificaton", "notifcation":
		return "notification"
	default:
		return word
	}
}

// Terms tokenizes text into deduplicated lowercase domain terms, matching graph.mjs.
func Terms(text string) []string {
	split := camelSplitRe.ReplaceAllString(text, "$1 $2")
	lower := strings.ToLower(split)
	raw := wordRe.FindAllString(lower, -1)
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, w := range raw {
		if strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") {
			w = w[:len(w)-1]
		}
		w = NormalizeTerm(w)
		if _, isStop := stopWords[w]; isStop {
			continue
		}
		if _, dup := seen[w]; dup {
			continue
		}
		seen[w] = struct{}{}
		out = append(out, w)
	}
	return out
}

// SHA256Hex returns lowercase hex SHA-256 of bytes.
func SHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// SHA256String returns lowercase hex SHA-256 of a string.
func SHA256String(s string) string {
	return SHA256Hex([]byte(s))
}

// HashJSON returns SHA-256 hex of JSON-marshaled value.
func HashJSON(v any) string {
	b, _ := json.Marshal(v)
	return SHA256Hex(b)
}

// SafeRelativePath validates a project-relative path without traversal or .git segments.
func SafeRelativePath(p string) bool {
	if len(p) == 0 || len(p) > 500 {
		return false
	}
	if strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || strings.Contains(p, ":") {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." || seg == ".git" {
			return false
		}
	}
	return true
}

// SafeProposedPath validates proposed new file paths (matches plan-compiler / proposed-files / traceable-planner).
func SafeProposedPath(p string) bool {
	if len(p) < 3 || len(p) > 250 {
		return false
	}
	if strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || strings.Contains(p, ":") {
		return false
	}
	// posix.normalize equivalent check
	cleaned := posixNormalize(p)
	if cleaned != p {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." || strings.HasPrefix(part, ".env") || part == ".git" || part == "node_modules" {
			return false
		}
	}
	return true
}

func posixNormalize(p string) string {
	if p == "" {
		return "."
	}
	trailing := strings.HasSuffix(p, "/")
	parts := strings.Split(p, "/")
	stack := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			if len(stack) > 0 && stack[len(stack)-1] != ".." {
				stack = stack[:len(stack)-1]
			} else {
				stack = append(stack, "..")
			}
		} else {
			stack = append(stack, part)
		}
	}
	res := strings.Join(stack, "/")
	if res == "" {
		res = "."
	}
	if trailing && !strings.HasSuffix(res, "/") {
		res += "/"
	}
	return res
}

// CanonicalizePathCase returns canonical realpath when available, falling back to Abs.
func CanonicalizePathCase(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return abs
	}
	return real
}
