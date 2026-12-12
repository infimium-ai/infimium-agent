package planning

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
)

var (
	supaFnIndexRe  = regexp.MustCompile(`^supabase/functions/[^/]+/index\.[jt]s$`)
	rateBudgetRe   = regexp.MustCompile(`(?i)\b(\d+)\s*(?:requests?|reqs?)\s*(?:per|/|every)\s*(?:(\d+)\s*)?(second|sec|minute|min|hour|hr)s?\b`)
	nonFixedAlgRe  = regexp.MustCompile(`(?i)token[ -]?bucket|sliding[ -]?window|leaky[ -]?bucket`)
	wordBudgetRe   = regexp.MustCompile(`(?i)\b(?:\d+|one|two|three|five|ten|twenty|hundred)\b[^.\n]{0,30}\brequests?\s+(?:per|every|/)`)
	failOpenRe     = regexp.MustCompile(`(?i)fail[ -]?open|allow requests (?:if|when).{0,40}(?:store|database|counter).{0,20}(?:fail|down)`)
	onlyKeywordRe  = regexp.MustCompile(`(?i)\bonly\b`)
)

func EndpointExcluded(task, path string) bool {
	if !supaFnIndexRe.MatchString(path) {
		return false
	}
	parts := strings.Split(path, "/")
	name := regexp.QuoteMeta(parts[len(parts)-2])
	excluded := regexp.MustCompile(`(?i)\b(?:leave|keep)\s+(?:the\s+)?` + name + `\s+(?:unchanged|untouched)|\b(?:exclude|skip)\s+(?:the\s+)?` + name + `\b|\b(?:do not|don't)\s+(?:change|modify|touch)\s+(?:the\s+)?` + name + `\b`)
	return excluded.MatchString(task)
}

type RatePolicyConfig struct {
	Limit    int
	Window   int
	Explicit bool
	FailOpen bool
}

func RatePolicy(task string) (RatePolicyConfig, error) {
	matches := rateBudgetRe.FindAllStringSubmatch(task, -1)
	type pol struct{ limit, window int }
	var policies []pol
	distinct := map[string]bool{}
	for _, m := range matches {
		limit, _ := strconv.Atoi(m[1])
		mult := 1
		if m[2] != "" {
			mult, _ = strconv.Atoi(m[2])
		}
		unit := strings.ToLower(m[3])
		sec := 1
		if unit == "hour" || unit == "hr" {
			sec = 3600
		} else if unit == "minute" || unit == "min" {
			sec = 60
		}
		w := mult * sec
		policies = append(policies, pol{limit, w})
		distinct[fmt.Sprintf("%d:%d", limit, w)] = true
	}
	if len(distinct) > 1 {
		return RatePolicyConfig{}, errors.New("Multiple request budgets were specified. Clarify the per-endpoint policy before generation.")
	}
	chosen := pol{limit: 60, window: 60}
	if len(policies) > 0 {
		chosen = policies[0]
	}
	if chosen.limit < 1 || chosen.limit > 1000000 || chosen.window < 1 || chosen.window > 86400 {
		return RatePolicyConfig{}, errors.New("Request budget must be 1-1000000 requests over 1-86400 seconds.")
	}
	if nonFixedAlgRe.MatchString(task) {
		return RatePolicyConfig{}, errors.New("This verified Supabase planning rule currently supports fixed-window limits. Refine the algorithm-specific plan through your agent instead of silently substituting another algorithm.")
	}
	if wordBudgetRe.MatchString(task) && len(policies) == 0 {
		return RatePolicyConfig{}, errors.New("Write the request budget as a number, for example 25 requests per minute.")
	}
	return RatePolicyConfig{
		Limit:    chosen.limit,
		Window:   chosen.window,
		Explicit: len(policies) > 0,
		FailOpen: failOpenRe.MatchString(task),
	}, nil
}

func CompileSupabaseRatePlan(g model.Graph, references []string) (*model.Plan, error) {
	pol, err := RatePolicy(g.Task)
	if err != nil {
		return nil, err
	}
	var endpoints []string
	for _, p := range references {
		if supaFnIndexRe.MatchString(p) {
			endpoints = append(endpoints, p)
		}
	}
	if len(endpoints) == 0 {
		return nil, errors.New("Select an indexed Supabase request handler for rate-limit integration.")
	}
	for _, p := range endpoints {
		if EndpointExcluded(g.Task, p) {
			return nil, errors.New("The user restricted endpoint scope. Do not select an explicitly excluded endpoint file ID.")
		}
	}
	var mentioned []string
	lowerTask := strings.ToLower(g.Task)
	for _, n := range g.Nodes {
		if strings.HasPrefix(n.Path, "supabase/functions/") {
			parts := strings.Split(n.Path, "/")
			if len(parts) >= 2 && strings.Contains(lowerTask, strings.ToLower(parts[len(parts)-2])) {
				mentioned = append(mentioned, n.Path)
			}
		}
	}
	if onlyKeywordRe.MatchString(g.Task) && len(mentioned) > 0 {
		for _, p := range endpoints {
			if !slices.Contains(mentioned, p) {
				return nil, errors.New("The user restricted endpoint scope. Select only the named endpoint file IDs.")
			}
		}
	}

	migration := "supabase/migrations/<timestamp>_request_rate_limits.sql"
	helper := "supabase/functions/_shared/request-rate-limit.ts"
	budget := fmt.Sprintf("%d requests per %d seconds", pol.Limit, pol.Window)
	outage := "Return a retryable HTTP 503 on counter-store failure before notification side effects; do not silently drop the event."
	outageRisk := "Fail-closed requires a retry-capable sender to avoid lost notifications."
	if pol.FailOpen {
		outage = "Allow the request on counter-store failure and emit a redacted availability metric; rate enforcement is unavailable during the outage."
		outageRisk = "Fail-open trades abuse protection for availability."
	}
	budgetLabel := "Proposed default for approval"
	if pol.Explicit {
		budgetLabel = "Requested budget"
	}

	requirements := []model.Requirement{
		{ID: "R1", Text: "Enforce a configurable request budget at the selected backend boundaries", Acceptance: fmt.Sprintf("For a verified caller and endpoint, allow at most %s; reject the next request with HTTP 429 and Retry-After. Concurrent requests must not exceed the budget. Other callers and endpoints have independent counters; a new window restores the budget.", budget)},
		{ID: "R2", Text: "Preserve authentication and accepted notification delivery", Acceptance: "Existing method checks and authentication remain effective. Reject unauthorized callers before quota accounting; derive identity from verified credentials, not an untrusted payload or forwarded IP. Allowed requests retain existing token registration, notification content and order navigation behavior."},
		{ID: "R3", Text: "Make failure and retry behavior explicit", Acceptance: outage + " Verify upstream retry behavior and duplicate-event handling without adding a retry scheduler to the receiver. Do not promise delivery without testing the sender and receiver together."},
	}
	design := &model.Design{
		Summary: fmt.Sprintf("Proposed fixed-window rate limiting for %s. After existing method/authentication checks and before notification work, a shared helper invokes an atomic Postgres RPC. The RPC uses database time to count requests per verified caller and endpoint. SQL definitions live in a new migration, not in edge-function TypeScript.", strings.Join(endpoints, " and ")),
		Decisions: []string{
			fmt.Sprintf("%s: %s. Keep the budget configurable per endpoint. Verify expected webhook burst volume before rollout.", budgetLabel, budget),
			fmt.Sprintf("PROPOSED NEW %s: a counter table keyed by caller identity, endpoint and window start; a single atomic INSERT/ON CONFLICT or equivalent transaction enforces the cap and returns remaining budget/reset time. Use database time and expire old windows.", migration),
			fmt.Sprintf("PROPOSED NEW %s: one shared typed allow/deny/unavailable result and HTTP response mapping, reused by all selected handlers. Do not create one limiter implementation per endpoint.", helper),
			"Keep counter tables and RPC backend-only. Review RLS, service-role grants, SECURITY DEFINER/search_path if used, and payload validation. Never expose backend credentials to Flutter clients.",
			"Return HTTP 429 with a nonnegative Retry-After derived from the same database window. Preserve existing method and unauthorized responses.",
			"Proposed outage policy: " + outage,
		},
		Risks: []string{
			"This is a proposed architecture, not proof that the counter table, RPC, helper, identity verification or caller retry support currently exists.",
			"Confirm the verified sender identity for each endpoint. In particular, an indexed HTTP handler alone does not establish authentication.",
			"A fixed window permits bursts around a window boundary. Confirm whether this meets product requirements before approval.",
			"A shared webhook sender may represent many users; avoid treating an unverified payload user ID as an identity or choosing a quota that drops normal traffic.",
			outageRisk + " Test this operational assumption before deployment.",
			"Verify proposed filenames are available and check existing migrations/helpers before creating them. Review database load, counter retention and rollback.",
		},
		References: endpoints,
	}

	t1Details := make([]string, 0, len(endpoints)+1)
	for _, p := range endpoints {
		t1Details = append(t1Details, fmt.Sprintf("Inspect %s at its indexed HTTP entry point; verify method checks, credential validation and the boundary before notification side effects.", p))
	}
	t1Details = append(t1Details, fmt.Sprintf("Confirm %s, caller key, sender retry support and the proposed outage policy. Do not implement until these assumptions are approved.", budget))

	t3Details := []string{fmt.Sprintf("PROPOSED NEW %s: call the quota RPC and map results to allow, HTTP 429 plus Retry-After, or the approved unavailable behavior.", helper)}
	for _, p := range endpoints {
		t3Details = append(t3Details, fmt.Sprintf("Update %s: preserve existing method/authentication handling; use verified identity, call the shared helper before notification work, and leave allowed-request behavior unchanged.", p))
	}
	t3Details = append(t3Details, "Confirm duplicate delivery/idempotency with the existing sender. Do not add outbound retries to the receiver or trust client-supplied identity.")

	tasks := []model.Task{
		{ID: "T1", Title: "Confirm caller identity, endpoint scope and request budget", DependsOn: []string{}, Requirements: []string{"R1", "R2", "R3"}, Details: t1Details},
		{ID: "T2", Title: "Add atomic quota storage in a SQL migration", DependsOn: []string{"T1"}, Requirements: []string{"R1", "R3"}, Details: []string{
			fmt.Sprintf("PROPOSED NEW %s: define the counter table, uniqueness key and atomic quota RPC with database time, bounded inputs and expiry cleanup.", migration),
			"Restrict table/RPC access to the backend. Review RLS, grants and function search_path. Include rollback and test concurrent calls against the same quota key.",
		}},
		{ID: "T3", Title: "Add one shared limiter helper and wire the selected handlers", DependsOn: []string{"T2"}, Requirements: []string{"R1", "R2", "R3"}, Details: t3Details},
		{ID: "T4", Title: "Test concurrency, regression behavior and deployment safety", DependsOn: []string{"T3"}, Requirements: []string{"R1", "R2", "R3"}, Details: []string{
			fmt.Sprintf("Test requests 1 through %d, rejection of request %d, window reset, independent identities/endpoints, and concurrent callers at the quota boundary.", pol.Limit, pol.Limit+1),
			"Test unauthorized callers, malformed identity, counter-store outage, Retry-After values, and preserved notification behavior for accepted requests.",
			"Run relevant existing tests plus proposed limiter tests; record actual commands and outcomes. Test upstream retry and duplicate-event behavior rather than assuming it.",
			"Complete Security and Code Review with evidence: backend-only RPC grants, secrets, rollback, bounded retention, numeric limits, and no semantically duplicate limiter helpers. All checks remain pending until performed.",
		}},
	}
	return &model.Plan{Requirements: requirements, Design: design, Tasks: tasks}, nil
}
