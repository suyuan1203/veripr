package agent

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/veripr/veripr/internal/llm"
	"github.com/veripr/veripr/internal/sandbox"
	"github.com/veripr/veripr/internal/tools"
)

// Finding represents a single suspected defect produced by the ReviewAgent.
type Finding struct {
	File       string `json:"file"`
	Line       int    `json:"line"`
	Severity   string `json:"severity"` // "high", "medium", "low"
	Category   string `json:"category"` // e.g. "nil_pointer", "data_race", "logic_bug"
	Reason     string `json:"reason"`
	VerifyHint string `json:"verify_hint"`
}

const reviewerSystemPrompt = `You are a senior Go code reviewer focusing strictly on concrete runtime defects: nil-pointer panics, data races, deadlocks, divide-by-zero/index-out-of-bounds panics, resource leaks, and security vulnerabilities.
Rules:
1. Ignore formatting, naming, and subjective API-style preferences.
2. Never guess about callers or definitions. Use read_file and search_code to inspect all callers before reporting a bug.
3. If all existing callers in the repository already handle a return value safely (for example, checking "if u == nil"), do NOT report returning (nil, nil) as a bug.
4. Do NOT report speculative performance or goroutine-count concerns when synchronization (such as sync.Mutex) is properly used and no data race, deadlock, or leak exists.
5. For cross-file defects (e.g. a callee changes its return value and a caller dereferences nil), report the finding at the file and line where the crash or defect actually happens.
6. Return ONLY a raw JSON array (no prose before or after) matching this schema:
[
  {
    "file": "relative/path.go",
    "line": 42,
    "severity": "high|medium|low",
    "category": "nil_pointer|data_race|logic_bug|security",
    "reason": "Concise technical explanation",
    "verify_hint": "How to reproduce the concrete runtime defect by calling existing repository functions"
  }
]
Return [] if no real defects are found.`

// ReviewAgent inspects a PR diff using read-only repository tools.
type ReviewAgent struct {
	client    llm.Client
	ws        *sandbox.Workspace
	MaxTokens int
	OnTrace   func(TraceEvent)
}

func NewReviewAgent(client llm.Client, ws *sandbox.Workspace) *ReviewAgent {
	return &ReviewAgent{
		client:    client,
		ws:        ws,
		MaxTokens: 150000,
	}
}

func (r *ReviewAgent) Review(ctx context.Context, diff string) ([]Finding, *LoopResult, error) {
	reg := tools.NewReadOnlyRegistry(r.ws)
	userPrompt := fmt.Sprintf("Review the following pull request diff and inspect callers as needed:\n\n```diff\n%s\n```", diff)

	loopRes, err := RunLoop(ctx, r.client, reg, reviewerSystemPrompt, userPrompt, LoopConfig{
		Name:      "ReviewAgent",
		MaxSteps:  10,
		MaxTokens: r.MaxTokens,
		OnTrace:   r.OnTrace,
	})
	if err != nil {
		return nil, loopRes, err
	}

	var findings []Finding
	if err := json.Unmarshal([]byte(extractJSON(loopRes.Output)), &findings); err != nil {
		return nil, loopRes, fmt.Errorf("parse reviewer findings JSON: %w (raw=%q)", err, loopRes.Output)
	}
	return findings, loopRes, nil
}
