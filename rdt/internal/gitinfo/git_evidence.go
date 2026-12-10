package gitinfo

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	shaRe = regexp.MustCompile(`^[a-f0-9]{40,64}$`)

	hotFilesMu    sync.Mutex
	hotFilesCache = map[string]hotCacheEntry{}
)

type hotCacheEntry struct {
	head   string
	at     int64
	result HotFilesResult
}

type GitChange struct {
	Status string `json:"status"`
	Path   string `json:"path"`
}

type HotFile struct {
	Path    string `json:"path"`
	Changes int    `json:"changes"`
}

type HotFilesResult struct {
	Available  bool      `json:"available"`
	WindowDays int       `json:"windowDays,omitempty"`
	Commits    int       `json:"commits,omitempty"`
	Truncated  bool      `json:"truncated,omitempty"`
	Files      []HotFile `json:"files"`
	Limitation string    `json:"limitation"`
}

func gitBinary() string {
	if bin := os.Getenv("INFIMIUM_GIT_BINARY"); bin != "" {
		return bin
	}
	return "git"
}

func GitRead(root string, args []string, timeoutMs int) (string, error) {
	if timeoutMs <= 0 {
		timeoutMs = 5000
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()
	fullArgs := append([]string{"-C", root}, args...)
	cmd := exec.CommandContext(ctx, gitBinary(), fullArgs...)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return "", err
	}
	if out.Len() > 2_000_000 {
		return "", errors.New("git output exceeds buffer limit")
	}
	return out.String(), nil
}

func GitHead(root string) *string {
	out, err := GitRead(root, []string{"rev-parse", "--verify", "HEAD"}, 5000)
	if err != nil {
		return nil
	}
	s := strings.TrimSpace(out)
	if s == "" {
		return nil
	}
	return &s
}

func CommittedChanges(root, base string) ([]GitChange, error) {
	if !shaRe.MatchString(base) {
		return nil, errors.New("Invalid approval revision.")
	}
	topOut, err := GitRead(root, []string{"rev-parse", "--show-toplevel"}, 5000)
	if err != nil {
		return nil, err
	}
	top := strings.TrimSpace(topOut)
	diffOut, err := GitRead(root, []string{"diff", "--name-status", "-z", "--no-renames", base, "--", "."}, 5000)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(diffOut, "\x00")
	result := []GitChange{}
	for i := 0; i < len(parts) && parts[i] != ""; i += 2 {
		if i+1 >= len(parts) {
			return nil, errors.New("Incomplete git change record.")
		}
		rel, err := filepath.Rel(root, filepath.Join(top, parts[i+1]))
		if err != nil {
			rel = parts[i+1]
		}
		result = append(result, GitChange{Status: parts[i], Path: filepath.ToSlash(rel)})
	}
	return result, nil
}

func HistoricalHotFiles(root string) HotFilesResult {
	head := GitHead(root)
	if head == nil {
		return HotFilesResult{Available: false, Files: []HotFile{}, Limitation: "No readable Git history."}
	}
	now := time.Now().UnixMilli()
	hotFilesMu.Lock()
	if existing, ok := hotFilesCache[root]; ok && existing.head == *head && now-existing.at < 300000 {
		hotFilesMu.Unlock()
		return existing.result
	}
	hotFilesMu.Unlock()

	topOut, err := GitRead(root, []string{"rev-parse", "--show-toplevel"}, 2000)
	if err != nil {
		return HotFilesResult{Available: false, Files: []HotFile{}, Limitation: "History could not be read within the bounded Git query."}
	}
	top := strings.TrimSpace(topOut)
	logOut, err := GitRead(root, []string{"log", "--since=30.days", "--format=%H", "-n", "51", "--", "."}, 2000)
	if err != nil {
		return HotFilesResult{Available: false, Files: []HotFile{}, Limitation: "History could not be read within the bounded Git query."}
	}
	var commits []string
	for _, line := range strings.Split(strings.TrimSpace(logOut), "\n") {
		if line != "" {
			commits = append(commits, line)
		}
	}
	counts := map[string]int{}
	deadline := time.Now().UnixMilli() + 2000
	processed := 0
	limit := len(commits)
	if limit > 50 {
		limit = 50
	}
	for _, commit := range commits[:limit] {
		rem := int(deadline - time.Now().UnixMilli())
		if rem <= 0 {
			break
		}
		out, err := GitRead(root, []string{"diff-tree", "--root", "--no-commit-id", "--name-only", "--no-renames", "-r", "-z", commit, "--", "."}, rem)
		if err != nil {
			return HotFilesResult{Available: false, Files: []HotFile{}, Limitation: "History could not be read within the bounded Git query."}
		}
		processed++
		seen := map[string]bool{}
		for _, p := range strings.Split(out, "\x00") {
			if p == "" || seen[p] {
				continue
			}
			seen[p] = true
			local, err := filepath.Rel(root, filepath.Join(top, p))
			if err != nil {
				continue
			}
			local = filepath.ToSlash(local)
			if local == ".." || strings.HasPrefix(local, "../") {
				continue
			}
			counts[local]++
		}
	}
	files := make([]HotFile, 0, len(counts))
	for p, c := range counts {
		files = append(files, HotFile{Path: p, Changes: c})
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].Changes != files[j].Changes {
			return files[i].Changes > files[j].Changes
		}
		return files[i].Path < files[j].Path
	})
	if len(files) > 20 {
		files = files[:20]
	}
	res := HotFilesResult{
		Available:  true,
		WindowDays: 30,
		Commits:    processed,
		Truncated:  len(commits) > processed,
		Files:      files,
		Limitation: "Commit-touch frequency, not defect probability. Limited to 50 commits and a two-second traversal. Merge-only changes may be undercounted.",
	}
	hotFilesMu.Lock()
	hotFilesCache[root] = hotCacheEntry{head: *head, at: time.Now().UnixMilli(), result: res}
	hotFilesMu.Unlock()
	return res
}
