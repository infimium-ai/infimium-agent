package ollama

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
)

const (
	defaultThinkingBudget = 2048
	defaultAnswerBudget   = 3500
)

var invalidContinuationDelimRe = regexp.MustCompile(`<\|(?:im_start|im_end|endoftext)\|>|</?think>`)

func QwenSampling(model string, thinking bool) map[string]any {
	newer := IsQwen35Model(model)
	temp := 0.0
	if thinking {
		temp = 0.6
	} else if newer {
		temp = 0.7
	}
	topP := 0.95
	if !thinking && newer {
		topP = 0.8
	}
	presence := 0.0
	if !thinking && newer {
		presence = 1.5
	}
	return map[string]any{
		"temperature":      temp,
		"top_p":            topP,
		"top_k":            20,
		"min_p":            0,
		"presence_penalty": presence,
		"repeat_penalty":   1,
	}
}

func ReasoningBudgetForStage(stage string) int {
	switch stage {
	case "design":
		return 1024
	case "design-review", "behavior-review", "api-contract-repair", "design-obligations":
		return 512
	default:
		return defaultThinkingBudget
	}
}

func GenerationOutputReserve(thinking bool, budget ...int) int {
	b := defaultThinkingBudget
	if len(budget) > 0 && budget[0] > 0 {
		b = budget[0]
	}
	if thinking {
		return defaultAnswerBudget + b
	}
	return defaultAnswerBudget
}

func NormalizeRawReasoning(body *GenerateResponse, counter *Counter, thinking bool) (*GenerateResponse, error) {
	if !thinking || counter == nil || !counter.ReasoningOpened || strings.TrimSpace(body.Thinking) != "" {
		return body, nil
	}
	raw := body.Response
	end := strings.Index(raw, "</think>")
	if end < 0 {
		if body.DoneReason != "length" {
			return nil, errors.New("Raw reasoning did not close its thinking region. No final answer was accepted.")
		}
		cp := *body
		cp.Thinking = raw
		cp.Response = ""
		return &cp, nil
	}
	if strings.Index(raw[end+8:], "</think>") >= 0 {
		return nil, errors.New("Ambiguous raw reasoning delimiters.")
	}
	cp := *body
	cp.Thinking = raw[:end]
	cp.Response = strings.TrimLeft(raw[end+8:], " \t\r\n")
	return &cp, nil
}

type ReasoningStats struct {
	Requested       bool             `json:"requested"`
	ObservedCalls   int              `json:"observedCalls"`
	RecoveryCalls   int              `json:"recoveryCalls,omitempty"`
	CacheHits       int              `json:"cacheHits,omitempty"`
	TokenAccounting []map[string]any `json:"tokenAccounting,omitempty"`
}

type BoundedQwenParams struct {
	Model                string
	Prompt               string
	Format               any
	Counter              *Counter
	Thinking             bool
	ReasoningBudget      int
	ConstrainedAnswer    bool
	AcceptReasonedAnswer func(string) bool
	NeedsSemanticRepair  func(string) bool
	Reasoning            *ReasoningStats
	Stage                string
	Client               HTTPDoer
	TimeoutMs            int
	DeadlineAt           int64
}

func BoundedQwenGeneration(ctx context.Context, p BoundedQwenParams) (*GenerateResponse, error) {
	budget := p.ReasoningBudget
	if budget == 0 {
		budget = defaultThinkingBudget
	}
	if budget < 256 || budget > 2048 {
		return nil, errors.New("Reasoning budget must be between 256 and 2048 tokens.")
	}
	timeoutMs := p.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = 240000
	}
	stage := p.Stage
	if stage == "" {
		stage = "structured"
	}
	end := time.Now().UnixMilli() + int64(timeoutMs)
	if p.DeadlineAt > 0 && p.DeadlineAt < end {
		end = p.DeadlineAt
	}

	call := func(raw string, think bool, output int, completion bool) (*GenerateResponse, error) {
		remaining := int(end - time.Now().UnixMilli())
		if remaining <= 0 {
			return nil, NewPlanningStageError("generation-timeout", "Planning call time budget exhausted; no draft was accepted.", nil)
		}
		outReserve := output
		if think {
			outReserve += defaultAnswerBudget
		}
		accounting, err := EnforceRawTokens(p.Counter, raw, EnforceOptions{Output: outReserve})
		if err != nil {
			return nil, err
		}
		thinkVal := think
		opts := QwenSampling(p.Model, think)
		opts["num_predict"] = output
		opts["num_ctx"] = accounting.ContextTokens
		req := GenerateRequest{
			Model:   p.Model,
			Stream:  false,
			Raw:     true,
			Think:   &thinkVal,
			Prompt:  raw,
			Options: opts,
		}
		if !think {
			req.Format = p.Format
		}
		phaseSuffix := "answer"
		if think {
			phaseSuffix = "reasoning"
		} else if completion {
			phaseSuffix = "completion"
		}
		body, err := LocalGeneration(ctx, req, LocalGenOptions{
			Client:    p.Client,
			TimeoutMs: remaining,
			Stage:     stage + "." + phaseSuffix,
		})
		if err != nil {
			return nil, err
		}
		if err := ValidateRuntimeTokens(accounting, body); err != nil {
			return nil, err
		}
		if p.Reasoning != nil {
			phase := "structured-answer"
			if think {
				phase = "bounded-reasoning"
			} else if completion {
				phase = "reasoning-completion"
			}
			p.Reasoning.TokenAccounting = append(p.Reasoning.TokenAccounting, map[string]any{
				"inputTokens":          accounting.InputTokens,
				"outputReserve":        accounting.OutputReserve,
				"contextTokens":        accounting.ContextTokens,
				"tokenizer":            accounting.Tokenizer,
				"raw":                  accounting.Raw,
				"phase":                phase,
				"observedInputTokens":  body.PromptEvalCount,
				"observedOutputTokens": body.EvalCount,
			})
		}
		return NormalizeRawReasoning(body, p.Counter, think)
	}

	reviewing := stage == "design-review" || stage == "behavior-review"
	audit := "Audit only the supplied candidate and assessed requirement IDs. Do not design a replacement plan. Read its exact file/symbol owners and proposed actions first. Test a concrete event sequence against those actions; a failure needs an actual contradiction or missing planned mechanism. Alternative same-named owners are not the selected owner. Unknown BEFORE-state enforcement is not a failed planned inspection. Empty issues means no observed defect, not verified implementation."
	instruction := ""
	if p.Thinking {
		if reviewing {
			instruction = "\n" + audit + " Do not restate the prompt, list all rules, or speculate about unseen code. Keep analysis concise, then produce the complete JSON."
		} else {
			instruction = "\nReason efficiently: trace only the requested behavior, exact source owners, proposed actions and concrete counterexamples. Do not restate the prompt, list all rules, or speculate about unseen code. Keep analysis concise, then produce the complete JSON."
		}
	}
	seed := "I must test the requested behavior against captured state before designing. One concrete input/event sequence that can violate the request, and the smallest necessary mechanism to prevent it, are: "
	if stage == "api-contract-repair" {
		seed = "I will compare each rejected field with its exact captured API declaration and its field role. I must remove the contradicted assertion, preserve the failure event and retry outcome, and leave uncaptured platform behavior unknown. The necessary corrections are: "
	} else if reviewing {
		seed = "For this counterfactual review I assume the proposed actions are implemented, not present in BEFORE source. I will test their resulting AFTER-state for contradictions or omitted planned mechanisms, using source only for existing contracts. One concrete input/event sequence and the resulting candidate behavior are: "
	}

	raw := RenderedPrompt(p.Counter, p.Prompt+instruction, p.Thinking)
	if p.Thinking && p.Counter.ReasoningOpened {
		raw += seed
	}
	if !p.Thinking {
		return call(raw, false, defaultAnswerBudget, false)
	}

	first, err := call(raw, true, budget, false)
	if err != nil {
		return nil, err
	}
	if p.Counter.ReasoningOpened && strings.TrimSpace(first.Thinking) == "" && first.DoneReason != "length" && strings.TrimSpace(first.Response) != "" {
		recovery := "\nThe previous attempt closed analysis immediately. Before answering, inspect the exact selected source owner, state/data path and a concrete counterexample. Do not immediately close the analysis region."
		raw = RenderedPrompt(p.Counter, p.Prompt+instruction+recovery, true) + seed
		if p.Reasoning != nil {
			p.Reasoning.RecoveryCalls++
		}
		first, err = call(raw, true, budget, false)
		if err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(first.Thinking) == "" {
		return nil, errors.New("The planning backend did not return requested reasoning. No unreasoned result was accepted.")
	}
	if p.Reasoning != nil {
		p.Reasoning.ObservedCalls++
	}
	if first.DoneReason != "length" && (!p.ConstrainedAnswer ||
		(p.AcceptReasonedAnswer != nil && p.AcceptReasonedAnswer(first.Response)) ||
		(p.NeedsSemanticRepair != nil && p.NeedsSemanticRepair(first.Response))) {
		return first, nil
	}
	if invalidContinuationDelimRe.MatchString(first.Thinking) {
		return nil, errors.New("Invalid reasoning continuation delimiters. Output rejected.")
	}
	constraint := "The analysis budget is reached."
	if stage == "design-obligations" {
		constraint = "Analysis is complete. Use only the supplied obligation and requirement keys. Keep every action and scenario within its schema length. Access obligations concern backend data-read authorization, not device or clipboard permissions."
	} else if p.ConstrainedAnswer {
		constraint = "Analysis is complete. Select only the supplied field and evidence handles; do not invent citation IDs or line numbers."
	}
	openThink := "<think>\n"
	if p.Counter.ReasoningOpened {
		openThink = ""
	}
	guidance := "Provide the complete requested JSON now, retaining every requirement and evidence limitation."
	if reviewing {
		guidance = audit
	}
	continuation := raw + openThink + first.Thinking + "\n" + constraint + " " + guidance + " Captured client query code is not a server authorization boundary. Unknown enforcement requires inspection of the actual relation-owned backend policy plus observable rejection tests, not a statement that fetch already enforces access. Same-named methods in different owners are not shared implementations.\n</think>\n\n"
	finalResp, err := call(continuation, false, defaultAnswerBudget, true)
	if err != nil {
		return nil, err
	}
	finalResp.Thinking = first.Thinking
	if p.ConstrainedAnswer && first.DoneReason != "length" {
		finalResp.ReasoningDraft = first.Response
	}
	return finalResp, nil
}
