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

const reviewerSystemPrompt = `You are a senior Go code reviewer focusing strictly on correctness, concurrency safety, nil-pointer risks, and resource leaks.
Rules:
1. Ignore formatting and style nits.
2. Never guess about callers or definitions. Use read_file and search_code to verify context before reporting a bug.
3. When finished, return ONLY a JSON array of findings matching this schema:
[
  {
    "file": "relative/path.go",
    "line": 42,
    "severity": "high|medium|low",
    "category": "nil_pointer|data_race|logic_bug|security",
    "reason": "Concise technical explanation",
    "verify_hint": "How to write a Go unit test to reproduce this defect"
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
