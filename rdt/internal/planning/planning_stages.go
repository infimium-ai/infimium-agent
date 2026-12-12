package planning

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"time"

	"github.com/infimium-ai/infimium-agent/rdt/internal/ollama"
	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
)

const EvidenceEngine = "snapshot-evidence-ir-v1"

var (
	nonFindingPosRe    = regexp.MustCompile(`(?i)^(?:no (?:contradiction|defect|issue|failure)(?:[.!:]|$)|not applicable(?:[.!:]|$)|n/?a(?:\s*[-:]|[.!]|$))`)
	nonFindingNotDefRe = regexp.MustCompile(`(?i)\b(?:not (?:a|an) (?:defect|contradiction|existing gap)|planned change,? not (?:a|an) (?:existing|implementation) gap)\b`)
	nonFindingExcRe    = regexp.MustCompile(`(?i)\b(?:but|except|however|unless|although)\b`)
	retryableReviewRe  = regexp.MustCompile(`(?i)Planning contract failed|Unchecked source coordinates|citation|proof|source span|review finding|review premise`)
)

func HashStage(v any) string {
	return util.HashJSON(v)
}

func CompilerIdentity() string {
	// Hash the compiled Go binary (or build info fallback) so stage cache invalidates on code changes.
	if exe, err := os.Executable(); err == nil {
		if raw, err := os.ReadFile(exe); err == nil {
			return util.SHA256Hex(raw)
		}
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		return util.HashJSON(bi)
	}
	return util.SHA256String("infimium-private-go-v1:" + filepath.Base(os.Args[0]))
}

type ReviewFinding struct {
	TargetID         string `json:"targetId,omitempty"`
	CandidateFieldID string `json:"candidateFieldId,omitempty"`
	Basis            string `json:"basis,omitempty"`
	Defect           string `json:"defect"`
	Counterexample   string `json:"counterexample"`
	CandidateQuote   string `json:"candidateQuote,omitempty"`
}

func ReviewFindingIdentity(issue ReviewFinding) string {
	return HashStage(map[string]any{
		"targetId":         issue.TargetID,
		"candidateFieldId": issue.CandidateFieldID,
		"defect":           issue.Defect,
		"counterexample":   issue.Counterexample,
	})
}

type InvalidReviewPremiseError struct {
	Message                  string
	InvalidReviewFindingKeys []string
}

func (e *InvalidReviewPremiseError) Error() string { return e.Message }

func NewInvalidReviewPremise(message string, issue ReviewFinding) *InvalidReviewPremiseError {
	return &InvalidReviewPremiseError{
		Message:                  message,
		InvalidReviewFindingKeys: []string{ReviewFindingIdentity(issue)},
	}
}

func IsReviewNonFinding(issue ReviewFinding) bool {
	if issue.Defect == "" || issue.Counterexample == "" {
		return false
	}
	for _, val := range []string{issue.Defect, issue.Counterexample} {
		if (nonFindingPosRe.MatchString(strings.TrimSpace(val)) || nonFindingNotDefRe.MatchString(val)) && !nonFindingExcRe.MatchString(val) {
			return true
		}
	}
	return false
}

type StageCache struct {
	db        *sql.DB
	namespace map[string]string
	Identity  string
}

func NewStageCache(db *sql.DB, namespace map[string]string) (*StageCache, error) {
	for _, k := range []string{"project", "snapshot", "request", "model", "compiler"} {
		if namespace[k] == "" {
			return nil, fmt.Errorf("Stage cache identity missing %s.", k)
		}
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS planning_stage_cache(key TEXT PRIMARY KEY,snapshot_id TEXT NOT NULL,body TEXT NOT NULL,created_at INTEGER NOT NULL)`); err != nil {
		return nil, err
	}
	return &StageCache{
		db:        db,
		namespace: namespace,
		Identity:  HashStage(namespace),
	}, nil
}

func (c *StageCache) key(input any) string {
	return HashStage(map[string]any{"namespace": c.namespace, "input": input})
}

func (c *StageCache) Get(input any) (json.RawMessage, bool) {
	if c == nil {
		return nil, false
	}
	var body string
	err := c.db.QueryRow(`SELECT body FROM planning_stage_cache WHERE key=? AND snapshot_id=?`, c.key(input), c.namespace["snapshot"]).Scan(&body)
	if err != nil {
		return nil, false
	}
	return json.RawMessage(body), true
}

func (c *StageCache) Set(input any, value any) {
	if c == nil {
		return
	}
	b, err := json.Marshal(value)
	if err != nil {
		return
	}
	_, _ = c.db.Exec(`INSERT OR REPLACE INTO planning_stage_cache VALUES(?,?,?,?)`, c.key(input), c.namespace["snapshot"], string(b), time.Now().UnixMilli())
}

type RejectedReviewError struct {
	Message                  string
	RejectedReview           *FieldAssessment
	InvalidReviewFindingKeys []string
}

func (e *RejectedReviewError) Error() string { return e.Message }

type IsolatedReviewOptions struct {
	Attempts int
	OnRetry  func(attempt int, err error)
}

func IsolatedReview(run func(attempt int) (*ResolvedAssessment, error), opts ...IsolatedReviewOptions) (*ResolvedAssessment, error) {
	attempts := 2
	var onRetry func(int, error)
	if len(opts) > 0 {
		if opts[0].Attempts > 0 {
			attempts = opts[0].Attempts
		}
		onRetry = opts[0].OnRetry
	}
	var lastErr error
	var unresolved []ReviewFinding

	for attempt := 0; attempt < attempts; attempt++ {
		res, err := run(attempt)
		if err == nil {
			var findings []ReviewFinding
			if res.FieldEvidence != nil {
				for _, row := range res.FieldEvidence.Requirements {
					findings = append(findings, row.Issues...)
				}
				findings = append(findings, res.FieldEvidence.CrossCuttingIssues...)
			}
			for _, u := range unresolved {
				kept := false
				for _, next := range findings {
					if next.Defect == u.Defect && next.Counterexample == u.Counterexample {
						kept = true
						break
					}
				}
				if !kept {
					return nil, ollama.NewPlanningStageError("review-invalid", "Review retry cannot discard an unresolved failed finding to approve the unchanged candidate.", nil)
				}
			}
			return res, nil
		}
		lastErr = err
		var pse *ollama.PlanningStageError
		if errors.As(err, &pse) {
			return nil, pse
		}
		invalidKeys := map[string]bool{}
		var rre *RejectedReviewError
		if errors.As(err, &rre) {
			for _, k := range rre.InvalidReviewFindingKeys {
				invalidKeys[k] = true
			}
			if rre.RejectedReview != nil {
				var all []ReviewFinding
				for _, row := range rre.RejectedReview.Requirements {
					all = append(all, row.Issues...)
				}
				all = append(all, rre.RejectedReview.CrossCuttingIssues...)
				for _, iss := range all {
					if iss.Defect != "" && !IsReviewNonFinding(iss) && !invalidKeys[ReviewFindingIdentity(iss)] && !strings.HasSuffix(iss.TargetID, "/gap") && iss.Basis != "evidence-gap" {
						unresolved = append(unresolved, iss)
					}
				}
			}
		}
		if !retryableReviewRe.MatchString(err.Error()) {
			return nil, err
		}
		if onRetry != nil {
			onRetry(attempt, err)
		}
	}
	return nil, ollama.NewPlanningStageError("review-invalid", fmt.Sprintf("Reviewer output remained invalid; candidate retained but not approved: %s", lastErr.Error()), lastErr)
}
