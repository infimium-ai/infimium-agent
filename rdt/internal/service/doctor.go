package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/infimium-ai/infimium-agent/rdt/internal/access"
	"github.com/infimium-ai/infimium-agent/rdt/internal/ollama"
)

const defaultCLICommand = "infimium-rdt"

var (
	qwen35NameRe = regexp.MustCompile(`(?i)^qwen3\.5(?::|$)`)
	qwen3NameRe  = regexp.MustCompile(`(?i)^qwen3(?::|$)`)
	qwenAnyRe    = regexp.MustCompile(`(?i)^qwen3(?:\.5)?(?::|$)`)
	embedNameRe  = regexp.MustCompile(`(?i)embed`)
	busyErrRe    = regexp.MustCompile(`(?i)locked|busy`)
)

// DoctorCheck represents a single readiness check.
type DoctorCheck struct {
	ID     string `json:"id"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

// DoctorOptions configures PremiumDoctor.
type DoctorOptions struct {
	Project        string
	GraphDB        string
	MapDB          string
	Model          string
	HostOnly       bool
	PlanningEngine string
	LocalDev       bool
	LicensePath    string
	PublicKey      string
	Smoke          bool
	HTTPClient     ollama.HTTPDoer
	CLICommand     string
}

// DoctorReport summarizes readiness of the local Infimium Premium environment.
type DoctorReport struct {
	Ready          bool          `json:"ready"`
	Checks         []DoctorCheck `json:"checks"`
	Project        string        `json:"project"`
	GraphDB        string        `json:"graphDb"`
	MapDB          string        `json:"mapDb"`
	Model          string        `json:"model,omitempty"`
	PlanningEngine string        `json:"planningEngine"`
	HostOnly       bool          `json:"hostOnly"`
	LocalDev       bool          `json:"localDev"`
	LicensePath    string        `json:"licensePath,omitempty"`
	PublicKey      string        `json:"publicKey,omitempty"`
	CLICommand     string        `json:"-"`
}

func makeCheck(id string, ok bool, detail, fix string) DoctorCheck {
	c := DoctorCheck{ID: id, OK: ok, Detail: detail}
	if !ok {
		c.Fix = fix
	}
	return c
}

type ollamaTagModel struct {
	Name   string `json:"name"`
	Digest string `json:"digest"`
}

func findMatchingModel(models []ollamaTagModel, name string) *ollamaTagModel {
	for i := range models {
		if models[i].Name == name || models[i].Name == name+":latest" {
			return &models[i]
		}
	}
	return nil
}

// DefaultGraphDB returns ~/.infimium/data/infimium.db.
func DefaultGraphDB() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".", ".infimium", "data", "infimium.db")
	}
	return filepath.Join(home, ".infimium", "data", "infimium.db")
}

// DefaultMapDB resolves flagship/data/maps.db relative to the current directory or executable.
func DefaultMapDB() string {
	candidates := []string{
		filepath.Join("data", "maps.db"),
		filepath.Join("flagship", "data", "maps.db"),
	}
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(exeDir, "..", "data", "maps.db"),
			filepath.Join(exeDir, "data", "maps.db"),
		)
	}
	for _, c := range candidates {
		if info, err := os.Stat(filepath.Dir(c)); err == nil && info.IsDir() {
			if abs, err := filepath.Abs(c); err == nil {
				return abs
			}
		}
	}
	abs, _ := filepath.Abs(filepath.Join("data", "maps.db"))
	return abs
}

// PremiumDoctor verifies runtime, project, index, roadmap store, access, Ollama, tokenizer, and optional smoke inference.
func PremiumDoctor(ctx context.Context, opts DoctorOptions) DoctorReport {
	cli := opts.CLICommand
	if cli == "" {
		cli = defaultCLICommand
	}
	graphDB := opts.GraphDB
	if graphDB == "" {
		graphDB = DefaultGraphDB()
	}
	mapDB := opts.MapDB
	if mapDB == "" {
		mapDB = DefaultMapDB()
	}
	engine := opts.PlanningEngine
	if engine == "" {
		engine = "legacy"
	}

	checks := []DoctorCheck{}
	checks = append(checks, makeCheck("Runtime", true, fmt.Sprintf("Go %s (%s/%s) native engine", runtime.Version(), runtime.GOOS, runtime.GOARCH), ""))

	var root string
	if opts.Project != "" {
		if resolved, err := filepath.EvalSymlinks(opts.Project); err == nil {
			if info, err := os.Stat(resolved); err == nil && info.IsDir() {
				root = resolved
			}
		} else if abs, err := filepath.Abs(opts.Project); err == nil {
			if info, err := os.Stat(abs); err == nil && info.IsDir() {
				root = abs
			}
		}
	}
	if root == "" {
		missing := opts.Project
		if missing == "" {
			missing = "(missing)"
		}
		checks = append(checks, makeCheck("Project", false,
			"Project path is unavailable: "+missing,
			fmt.Sprintf("Run %s doctor --project /absolute/project --local-dev --model qwen3.5:9b --planning-engine evidence", cli),
		))
	} else {
		checks = append(checks, makeCheck("Project", true, root, ""))
	}

	checks = append(checks, makeCheck("Indexer runtime", true, "Embedded Go parser and SQLite indexer", ""))

	symbols := 0
	files := 0
	var indexErr error
	if root != "" {
		if _, err := os.Stat(graphDB); err == nil {
			symbols, files, indexErr = countIndexedSymbols(graphDB, root)
		}
	}
	indexBusy := indexErr != nil && busyErrRe.MatchString(indexErr.Error())
	indexDetail := fmt.Sprintf("%d symbols in %d files for the selected project", symbols, files)
	if indexErr != nil {
		indexDetail = "Cannot read local index: " + indexErr.Error()
	}
	indexFix := "Select an existing project before indexing."
	if indexBusy {
		indexFix = "Wait for the current index writer to finish, then rerun Premium doctor. No missing-index conclusion was made."
	} else if indexErr != nil {
		indexFix = "Check the local SQLite index and its permissions; restore or re-index only after resolving the storage error."
	} else if root != "" {
		indexFix = fmt.Sprintf("Run npx infimium index --yes from %s. Then rerun Premium doctor.", root)
	}
	checks = append(checks, makeCheck("Project index", indexErr == nil && symbols > 0 && files > 0, indexDetail, indexFix))

	mapDir := filepath.Dir(mapDB)
	if isDirWritable(mapDir) {
		checks = append(checks, makeCheck("Local roadmap store", true, mapDir, ""))
	} else {
		checks = append(checks, makeCheck("Local roadmap store", false,
			"Cannot write roadmap directory: "+mapDir,
			"Create a writable local roadmap directory or pass --map-db /writable/path/maps.db.",
		))
	}

	var pubKeyPEM string
	var pubKeyErr error
	if opts.PublicKey != "" {
		data, err := os.ReadFile(opts.PublicKey)
		if err != nil {
			pubKeyErr = err
		} else {
			pubKeyPEM = string(data)
		}
	}
	accessOK := false
	if pubKeyErr == nil {
		acc := access.CreateAccess(access.Options{
			LocalDev:    opts.LocalDev,
			LicensePath: opts.LicensePath,
			PublicKey:   pubKeyPEM,
		})
		if _, err1 := acc.Require("infimium_map"); err1 == nil {
			if _, err2 := acc.Require("graph_engineering"); err2 == nil {
				accessOK = true
			}
		}
	}
	accessDetail := "No valid local-development mode or signed entitlement"
	if accessOK {
		if opts.LocalDev {
			accessDetail = "Private local-development mode"
		} else {
			accessDetail = "Signed entitlement valid"
		}
	}
	checks = append(checks, makeCheck("Premium access", accessOK, accessDetail, "For private local testing, add --local-dev. For licensed use, supply --license and --public-key."))

	if opts.HostOnly {
		checks = append(checks, makeCheck("Planning backend", true, "Host-agent mode selected; local roadmap generation is intentionally disabled.", ""))
	} else {
		client := opts.HTTPClient
		if client == nil {
			client = &http.Client{Timeout: 3 * time.Second}
		}
		var models []ollamaTagModel
		tagsURL, urlErr := ollama.OllamaURL("/api/tags")
		if urlErr != nil {
			checks = append(checks, makeCheck("Ollama connection", false, "Local Ollama unavailable: "+urlErr.Error(), "Install Ollama, run ollama serve, and confirm OLLAMA_HOST points to a local HTTP origin."))
		} else {
			reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, tagsURL, nil)
			resp, err := client.Do(req)
			cancel()
			if err != nil {
				checks = append(checks, makeCheck("Ollama connection", false, "Local Ollama unavailable: "+err.Error(), "Install Ollama, run ollama serve, and confirm OLLAMA_HOST points to a local HTTP origin."))
			} else {
				bodyBytes, readErr := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				var parsed struct {
					Models []ollamaTagModel `json:"models"`
				}
				if resp.StatusCode < 200 || resp.StatusCode >= 300 {
					checks = append(checks, makeCheck("Ollama connection", false, fmt.Sprintf("Local Ollama unavailable: HTTP %d", resp.StatusCode), "Install Ollama, run ollama serve, and confirm OLLAMA_HOST points to a local HTTP origin."))
				} else if readErr != nil || json.Unmarshal(bodyBytes, &parsed) != nil || parsed.Models == nil {
					checks = append(checks, makeCheck("Ollama connection", false, "Local Ollama unavailable: Invalid model list", "Install Ollama, run ollama serve, and confirm OLLAMA_HOST points to a local HTTP origin."))
				} else {
					models = parsed.Models
					checks = append(checks, makeCheck("Ollama connection", true, tagsURL, ""))
				}
			}
		}

		available := []string{}
		recommended := ""
		for _, item := range models {
			if item.Name != "" && !embedNameRe.MatchString(item.Name) {
				available = append(available, item.Name)
			}
		}
		for _, name := range available {
			if qwen35NameRe.MatchString(name) {
				recommended = name
				break
			}
		}
		if recommended == "" {
			for _, name := range available {
				if qwen3NameRe.MatchString(name) {
					recommended = name
					break
				}
			}
		}
		if recommended == "" {
			recommended = "qwen3.5:9b"
		}

		selected := (*ollamaTagModel)(nil)
		if opts.Model != "" {
			selected = findMatchingModel(models, opts.Model)
		}
		modelOK := opts.Model != "" && selected != nil && selected.Digest != ""
		var modelDetail, modelFix string
		if opts.Model != "" {
			if selected != nil && selected.Digest != "" {
				shortDigest := selected.Digest
				if len(shortDigest) > 12 {
					shortDigest = shortDigest[:12]
				}
				modelDetail = fmt.Sprintf("%s (%s)", selected.Name, shortDigest)
			} else {
				modelDetail = opts.Model + " is not installed"
			}
			modelFix = fmt.Sprintf("Run ollama pull %s, then rerun doctor.", opts.Model)
		} else {
			installedStr := "none"
			if len(available) > 0 {
				installedStr = strings.Join(available, ", ")
			}
			modelDetail = "No model selected; installed: " + installedStr
			modelFix = fmt.Sprintf("Choose --model %s explicitly. If missing, run ollama pull %s first.", recommended, recommended)
		}
		checks = append(checks, makeCheck("Planning model", modelOK, modelDetail, modelFix))

		if engine == "evidence" {
			evDetail := opts.Model
			if evDetail == "" {
				evDetail = "No model selected"
			}
			checks = append(checks, makeCheck("Evidence engine compatibility", opts.Model != "" && qwenAnyRe.MatchString(opts.Model), evDetail, "The evidence engine requires --model qwen3.5:9b (or another supported Qwen3 variant)."))
		}

		if selected != nil && qwenAnyRe.MatchString(opts.Model) {
			var httpClient *http.Client
			if hc, ok := opts.HTTPClient.(*http.Client); ok {
				httpClient = hc
			}
			counter, err := ollama.TokenCounter(opts.Model, ollama.TokenCounterOptions{
				AllowDownload: false,
				HTTPClient:    httpClient,
			})
			if err != nil {
				proj := root
				if proj == "" {
					proj = "/absolute/project"
				}
				checks = append(checks, makeCheck("Exact tokenizer", false, err.Error(), fmt.Sprintf("Run %s prepare-tokenizer --project %s --model %s --local-dev, then rerun doctor.", cli, proj, opts.Model)))
			} else {
				checks = append(checks, makeCheck("Exact tokenizer", true, "Installed Qwen vocabulary matches the pinned local tokenizer", ""))
				ctxLabel := "16K ceiling on this model/machine"
				if counter.ContextCeiling == 32768 {
					ctxLabel = "verified 32K fallback for evidence that cannot fit"
				}
				checks = append(checks, makeCheck("Planning context", true, fmt.Sprintf("16K default; %s. Larger packets require more RAM; this is a capacity check, not a quality guarantee.", ctxLabel), ""))
			}
		}

		if opts.Smoke && selected != nil && selected.Digest != "" {
			if err := runInferenceSmoke(ctx, opts.Model, opts.HTTPClient); err != nil {
				checks = append(checks, makeCheck("Local inference smoke", false, err.Error(), "Check local RAM/Ollama logs, confirm model installation, and rerun doctor --smoke."))
			} else {
				checks = append(checks, makeCheck("Local inference smoke", true, "Typed action arrays and closed finding handles decoded correctly; this checks runtime compatibility, not roadmap quality", ""))
			}
		}
	}

	if engine != "legacy" && engine != "evidence" {
		checks = append(checks, makeCheck("Planning engine", false, engine, "Choose --planning-engine legacy or evidence."))
	}

	ready := true
	for _, c := range checks {
		if !c.OK {
			ready = false
			break
		}
	}
	return DoctorReport{
		Ready:          ready,
		Checks:         checks,
		Project:        root,
		GraphDB:        graphDB,
		MapDB:          mapDB,
		Model:          opts.Model,
		PlanningEngine: engine,
		HostOnly:       opts.HostOnly,
		LocalDev:       opts.LocalDev,
		LicensePath:    opts.LicensePath,
		PublicKey:      opts.PublicKey,
		CLICommand:     cli,
	}
}

// FormatPremiumDoctor renders a human-readable doctor report with next steps.
func FormatPremiumDoctor(report DoctorReport) string {
	cli := report.CLICommand
	if cli == "" {
		cli = defaultCLICommand
	}
	lines := []string{"Infimium Premium doctor"}
	for _, item := range report.Checks {
		prefix := "FIX "
		if item.OK {
			prefix = "PASS"
		}
		line := fmt.Sprintf("%s %s: %s", prefix, item.ID, item.Detail)
		if item.Fix != "" {
			line += "\n     Next: " + item.Fix
		}
		lines = append(lines, line)
	}
	quote := func(v string) string {
		return "'" + strings.ReplaceAll(v, "'", "'\\''") + "'"
	}
	if report.Ready {
		authFlag := "--local-dev"
		if !report.LocalDev {
			authFlag = fmt.Sprintf("--license %s --public-key %s", quote(report.LicensePath), quote(report.PublicKey))
		}
		modelFlag := "--host-only"
		if !report.HostOnly {
			modelFlag = "--model " + quote(report.Model)
		}
		start := fmt.Sprintf("%s serve --project %s --graph-db %s --map-db %s %s %s --planning-engine %s --open",
			cli, quote(report.Project), quote(report.GraphDB), quote(report.MapDB), authFlag, modelFlag, report.PlanningEngine)
		lines = append(lines, "Ready. Start from the Infimium repository:\n"+start)
	} else {
		lines = append(lines, "Not ready. Complete the FIX steps and rerun doctor; no roadmap generation was started.")
	}
	return strings.Join(lines, "\n")
}

func countIndexedSymbols(graphDB, root string) (int, int, error) {
	db, err := sql.Open("sqlite", graphDB+"?mode=ro&_busy_timeout=2000")
	if err != nil {
		return 0, 0, err
	}
	defer db.Close()
	var exists int
	if err := db.QueryRow("SELECT 1 FROM sqlite_master WHERE type='table' AND name='symbol_locations'").Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	prefix := root
	if !strings.HasSuffix(prefix, string(os.PathSeparator)) {
		prefix += string(os.PathSeparator)
	}
	var symbols, files int
	if err := db.QueryRow("SELECT COUNT(*), COUNT(DISTINCT file_path) FROM symbol_locations WHERE substr(file_path,1,?)=?", len([]rune(prefix)), prefix).Scan(&symbols, &files); err != nil {
		return 0, 0, err
	}
	return symbols, files, nil
}

func isDirWritable(dir string) bool {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return false
	}
	f, err := os.CreateTemp(dir, ".infimium-write-check-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

func runInferenceSmoke(ctx context.Context, modelName string, client ollama.HTTPDoer) error {
	format := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"ready", "actions", "finding"},
		"properties": map[string]any{
			"ready": map[string]any{"type": "boolean", "const": true},
			"actions": map[string]any{
				"type":     "array",
				"minItems": 1,
				"maxItems": 2,
				"items":    map[string]any{"type": "string", "minLength": 20, "maxLength": 120},
			},
			"finding": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"targetId", "detail"},
				"properties": map[string]any{
					"targetId": map[string]any{"type": "string", "const": "C1/candidate"},
					"detail":   map[string]any{"type": "string", "minLength": 20, "maxLength": 120},
				},
			},
		},
	}
	formatBytes, _ := json.Marshal(format)
	prompt := "Return a synthetic health response with ready true, an actions array describing a local structured-output check, and finding with targetId C1/candidate and detail stating this is a synthetic fixture, not a real defect. No project source is supplied. Return only JSON matching: " + string(formatBytes)

	thinkFalse := false
	resp, err := ollama.LocalGeneration(ctx, ollama.GenerateRequest{
		Model:  modelName,
		Stream: false,
		Think:  &thinkFalse,
		Format: format,
		Prompt: prompt,
		Options: map[string]any{
			"temperature": 0,
			"num_ctx":     16384,
			"num_predict": 256,
		},
	}, ollama.LocalGenOptions{
		Client:    client,
		TimeoutMs: 90000,
	})
	if err != nil {
		return err
	}
	if resp.DoneReason == "length" {
		return errors.New("Incomplete structured health response")
	}
	var parsed struct {
		Ready   bool     `json:"ready"`
		Actions []string `json:"actions"`
		Finding struct {
			TargetID string `json:"targetId"`
			Detail   string `json:"detail"`
		} `json:"finding"`
	}
	if err := json.Unmarshal([]byte(resp.Response), &parsed); err != nil {
		return err
	}
	if !parsed.Ready || len(parsed.Actions) < 1 || len(parsed.Actions) > 2 || parsed.Finding.TargetID != "C1/candidate" {
		return errors.New("Structured health response failed schema validation")
	}
	for _, a := range parsed.Actions {
		if len(a) < 20 || len(a) > 120 {
			return errors.New("Structured health action failed length validation")
		}
	}
	if len(parsed.Finding.Detail) < 20 || len(parsed.Finding.Detail) > 120 {
		return errors.New("Structured health finding detail failed length validation")
	}
	return nil
}
