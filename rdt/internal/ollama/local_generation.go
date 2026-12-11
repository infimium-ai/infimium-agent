package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/infimium-ai/infimium-agent/rdt/internal/trace"
)

// PlanningStageError categorizes planning/generation failures.
type PlanningStageError struct {
	Category         string
	Message          string
	Cause            error
	RetrievalTargets []map[string]string
}

func (e *PlanningStageError) Error() string { return e.Message }
func (e *PlanningStageError) Unwrap() error { return e.Cause }

func NewPlanningStageError(category, message string, cause error) *PlanningStageError {
	return &PlanningStageError{Category: category, Message: message, Cause: cause}
}

type GenerateRequest struct {
	Model   string         `json:"model"`
	Stream  bool           `json:"stream"`
	Raw     bool           `json:"raw,omitempty"`
	Think   *bool          `json:"think,omitempty"`
	Format  any            `json:"format,omitempty"`
	Prompt  string         `json:"prompt"`
	Options map[string]any `json:"options,omitempty"`
}

type GenerateResponse struct {
	Response           string `json:"response"`
	Thinking           string `json:"thinking,omitempty"`
	DoneReason         string `json:"done_reason,omitempty"`
	PromptEvalCount    *int   `json:"prompt_eval_count,omitempty"`
	EvalCount          *int   `json:"eval_count,omitempty"`
	TotalDuration      *int64 `json:"total_duration,omitempty"`
	InfimiumQueueWait  int64  `json:"infimium_queue_wait_ms,omitempty"`
	ReasoningDraft     string `json:"reasoningDraft,omitempty"`
}

type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

type LocalGenOptions struct {
	Client    HTTPDoer
	TimeoutMs int
	Stage     string
	Now       func() int64
	LeasePath string
}

var (
	inferenceQueueMu sync.Mutex
	llama31Re        = regexp.MustCompile(`^llama3\.1(?::|$)`)
	knownModelRe     = regexp.MustCompile(`(?i)^(?:qwen|llama|gemma|mistral|deepseek)`)
)

func LocalGeneration(ctx context.Context, req GenerateRequest, opts ...LocalGenOptions) (*GenerateResponse, error) {
	timeoutMs := 180000
	stage := "generate"
	var client HTTPDoer
	nowFn := func() int64 { return time.Now().UnixMilli() }
	leasePath := ""
	if len(opts) > 0 {
		if opts[0].TimeoutMs > 0 {
			timeoutMs = opts[0].TimeoutMs
		}
		if opts[0].Stage != "" {
			stage = opts[0].Stage
		}
		if opts[0].Client != nil {
			client = opts[0].Client
		}
		if opts[0].Now != nil {
			nowFn = opts[0].Now
		}
		leasePath = opts[0].LeasePath
	}
	if client == nil {
		client = &http.Client{}
	}

	resolved := req
	if IsQwenModel(req.Model) {
		merged := map[string]any{"presence_penalty": 0, "repeat_penalty": 1}
		for k, v := range req.Options {
			merged[k] = v
		}
		resolved.Options = merged
	}

	return trace.EngineSpan(ctx, "ollama."+stage, "model", map[string]any{"model": req.Model}, func(ctx context.Context, _ *trace.Span) (*GenerateResponse, error) {
		deadline := nowFn() + int64(timeoutMs)
		deadlineError := func() error {
			if nowFn() > deadline+30000 {
				return NewPlanningStageError("runtime-interrupted", "Local runtime was suspended or its scheduler stalled beyond the planning deadline. Keep the machine awake and retry; no late result was accepted. This is not a roadmap-quality verdict.", nil)
			}
			return NewPlanningStageError("generation-timeout", "Local planning wall-clock budget exhausted; no late result was accepted.", nil)
		}

		callCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
		defer cancel()

		queuedAt := time.Now().UnixMilli()
		queueSpan := trace.StartEngineSpan(callCtx, "runtime.queue", "io", nil)
		defer func() {
			if callCtx.Err() != nil {
				queueSpan.Finish("failed", nil)
			} else {
				queueSpan.Finish("interrupted", nil)
			}
		}()

		// Serialize in-process inference calls while still honoring callCtx cancellation
		acquired := make(chan struct{})
		go func() {
			inferenceQueueMu.Lock()
			select {
			case <-callCtx.Done():
				inferenceQueueMu.Unlock()
			default:
				close(acquired)
			}
		}()
		select {
		case <-callCtx.Done():
			return nil, deadlineError()
		case <-acquired:
		}
		defer inferenceQueueMu.Unlock()

		epURL, err := OllamaURL("/")
		if err != nil {
			return nil, err
		}
		parsedURL, _ := url.Parse(epURL)
		port := parsedURL.Port()
		if port == "" {
			port = "80"
		}
		runtimeName := "ollama-loopback:" + port

		res, err := WithInferenceLease(callCtx, runtimeName, func(info LeaseInfo) (*GenerateResponse, error) {
			queueSpan.Finish("completed", map[string]any{
				"queueWaitMs": time.Now().UnixMilli() - queuedAt,
				"leaseWaitMs": info.QueueWaitMs,
			})
			return trace.EngineSpan(callCtx, "model."+stage, "model", map[string]any{"model": req.Model}, func(ctx context.Context, infSpan *trace.Span) (*GenerateResponse, error) {
				body, err := doGenerate(ctx, resolved, client)
				if err != nil {
					return nil, err
				}
				if nowFn() > deadline {
					return nil, deadlineError()
				}
				infSpan.Finish("completed", map[string]any{
					"inputTokens":     body.PromptEvalCount,
					"outputTokens":    body.EvalCount,
					"totalDurationNs": body.TotalDuration,
					"doneReason":      body.DoneReason,
				})
				body.InfimiumQueueWait = info.QueueWaitMs
				return body, nil
			})
		}, LeaseOptions{Path: leasePath})

		if err != nil {
			if callCtx.Err() != nil {
				return nil, deadlineError()
			}
			var pse *PlanningStageError
			if errors.As(err, &pse) {
				return nil, pse
			}
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				return nil, NewPlanningStageError("generation-timeout", "Local inference was interrupted before completion; no draft was accepted.", err)
			}
			return nil, err
		}
		return res, nil
	})
}

func doGenerate(ctx context.Context, req GenerateRequest, client HTTPDoer) (*GenerateResponse, error) {
	genURL, err := OllamaURL("/api/generate")
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	for attempt := 0; attempt < 2; attempt++ {
		span := trace.StartEngineSpan(ctx, "ollama.request", "io", map[string]any{"attempt": attempt + 1})
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, genURL, bytes.NewReader(payload))
		if err != nil {
			span.Finish("failed", map[string]any{"error": err.Error()})
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(httpReq)
		if err != nil {
			msg := err.Error()
			if len(msg) > 300 {
				msg = msg[:300]
			}
			span.Finish("failed", map[string]any{"error": msg})
			if attempt > 0 || ctx.Err() != nil {
				return nil, err
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(200 * time.Millisecond):
			}
			continue
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			var body GenerateResponse
			decErr := json.NewDecoder(resp.Body).Decode(&body)
			resp.Body.Close()
			if decErr != nil {
				span.Finish("failed", map[string]any{"httpStatus": resp.StatusCode, "error": "Invalid JSON response"})
				return nil, decErr
			}
			span.Finish("completed", map[string]any{"httpStatus": resp.StatusCode})
			return &body, nil
		}
		status := resp.StatusCode
		resp.Body.Close()
		span.Finish("failed", map[string]any{"httpStatus": status})
		if attempt == 0 && (status == 429 || status == 500 || status == 502 || status == 503 || status == 504) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(200 * time.Millisecond):
			}
			continue
		}
		return nil, fmt.Errorf("Planning backend HTTP %d; no generated plan was accepted.", status)
	}
	return nil, errors.New("Planning backend request failed.")
}

// DiscoverPlanningModel queries Ollama /api/tags to pick a default local model.
func DiscoverPlanningModel(client HTTPDoer) string {
	if client == nil {
		client = &http.Client{Timeout: 1500 * time.Millisecond}
	}
	u, err := OllamaURL("/api/tags")
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return ""
	}
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	var payload struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return ""
	}
	var names []string
	for _, m := range payload.Models {
		if m.Name != "" && !strings.Contains(strings.ToLower(m.Name), "embed") {
			names = append(names, m.Name)
		}
	}
	for _, n := range names {
		if llama31Re.MatchString(n) {
			return n
		}
	}
	for _, n := range names {
		if knownModelRe.MatchString(n) {
			return n
		}
	}
	return ""
}
