package gitinfo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

var scpRemoteRe = regexp.MustCompile(`^git@([a-zA-Z0-9.-]+):([\w./-]+)$`)

type Worktree struct {
	Path     string `json:"path"`
	Branch   string `json:"branch,omitempty"`
	Head     string `json:"head,omitempty"`
	Detached bool   `json:"detached,omitempty"`
	Current  bool   `json:"current"`
}

type OpenWorktreeResult struct {
	Opened bool   `json:"opened"`
	Path   string `json:"path"`
}

type RuntimeStatusSummary struct {
	IndexedFiles   *int
	IndexedSymbols *int
	LastChecked    *int64
	Checking       bool
	Enabled        bool
	Limitations    *int
}

type RepositoryInfo struct {
	Project        string  `json:"project"`
	Name           string  `json:"name"`
	Description    string  `json:"description"`
	Git            bool    `json:"git"`
	Branch         *string `json:"branch"`
	Origin         *string `json:"origin"`
	Version        *string `json:"version"`
	IndexedFiles   *int    `json:"indexedFiles"`
	IndexedSymbols *int    `json:"indexedSymbols"`
	LastIndexed    *int64  `json:"lastIndexed"`
	Indexing       bool    `json:"indexing"`
	AutoIndex      bool    `json:"autoIndex"`
	Limitations    *int    `json:"limitations"`
}

func runGitNoLock(project string, args []string, timeoutMs int) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()
	fullArgs := append([]string{"-C", project}, args...)
	cmd := exec.CommandContext(ctx, gitBinary(), fullArgs...)
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return out.String(), nil
}

func RepositoryWorktrees(project string) ([]Worktree, error) {
	out, err := runGitNoLock(project, []string{"worktree", "list", "--porcelain", "-z"}, 3000)
	if err != nil {
		return nil, err
	}
	rows := []Worktree{}
	var cur *Worktree
	for _, field := range strings.Split(out, "\x00") {
		switch {
		case strings.HasPrefix(field, "worktree "):
			rows = append(rows, Worktree{Path: field[9:]})
			cur = &rows[len(rows)-1]
		case cur != nil && strings.HasPrefix(field, "branch "):
			cur.Branch = strings.TrimPrefix(field[7:], "refs/heads/")
		case cur != nil && strings.HasPrefix(field, "HEAD "):
			cur.Head = field[5:]
		case cur != nil && field == "detached":
			cur.Detached = true
		}
	}
	canonical, err := filepath.EvalSymlinks(project)
	if err != nil {
		canonical = project
	}
	for i := range rows {
		if rp, err := filepath.EvalSymlinks(rows[i].Path); err == nil && rp == canonical {
			rows[i].Current = true
		}
	}
	return rows, nil
}

func OpenRepositoryWorktree(project, targetPath string) (*OpenWorktreeResult, error) {
	rows, err := RepositoryWorktrees(project)
	if err != nil {
		return nil, err
	}
	found := false
	for _, r := range rows {
		if r.Path == targetPath {
			found = true
			break
		}
	}
	if !found {
		return nil, errors.New("Worktree is not part of the selected repository.")
	}
	if runtime.GOOS != "darwin" {
		return nil, errors.New("Open the displayed worktree path in your editor; automatic folder opening is supported on macOS.")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := exec.CommandContext(ctx, "/usr/bin/open", targetPath).Run(); err != nil {
		return nil, err
	}
	return &OpenWorktreeResult{Opened: true, Path: targetPath}, nil
}

func ReadRepositoryInfo(project string, rt RuntimeStatusSummary) RepositoryInfo {
	git := func(args ...string) *string {
		out, err := runGitNoLock(project, args, 2000)
		if err != nil {
			return nil
		}
		s := strings.TrimSpace(out)
		if s == "" {
			return nil
		}
		return &s
	}

	var pkg struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Version     string `json:"version"`
	}
	if b, err := os.ReadFile(filepath.Join(project, "package.json")); err == nil {
		_ = json.Unmarshal(b, &pkg)
	}

	root := git("rev-parse", "--show-toplevel")
	var branch *string
	var remote *string
	if root != nil {
		branch = git("symbolic-ref", "--short", "HEAD")
		if branch == nil {
			branch = git("rev-parse", "--short", "HEAD")
		}
		remote = git("remote", "get-url", "origin")
	}

	var origin *string
	if remote != nil {
		r := *remote
		if u, err := url.Parse(r); err == nil && (u.Scheme == "https" || u.Scheme == "http") {
			val := u.Hostname() + strings.TrimSuffix(u.Path, ".git")
			origin = &val
		} else if m := scpRemoteRe.FindStringSubmatch(r); len(m) == 3 {
			val := m[1] + "/" + strings.TrimSuffix(m[2], ".git")
			origin = &val
		}
	}

	name := pkg.Name
	if name == "" {
		name = filepath.Base(project)
	}
	desc := "Local project"
	if pkg.Description != "" {
		desc = pkg.Description
		if len(desc) > 300 {
			desc = desc[:300]
		}
	}
	var version *string
	if pkg.Version != "" {
		v := pkg.Version
		version = &v
	}

	return RepositoryInfo{
		Project:        project,
		Name:           name,
		Description:    desc,
		Git:            root != nil,
		Branch:         branch,
		Origin:         origin,
		Version:        version,
		IndexedFiles:   rt.IndexedFiles,
		IndexedSymbols: rt.IndexedSymbols,
		LastIndexed:    rt.LastChecked,
		Indexing:       rt.Checking,
		AutoIndex:      rt.Enabled,
		Limitations:    rt.Limitations,
	}
}
