package agent

import (
	"context"
	"fmt"

	"github.com/veripr/veripr/internal/llm"
	"github.com/veripr/veripr/internal/sandbox"
)

// Report is the final structured output of a VeriPR run.
type Report struct {
	BaselineTestExit int               `json:"baseline_test_exit"`
	VerifiedFindings []VerifiedFinding `json:"verified_findings"`
	FilteredCount    int               `json:"filtered_count"`
	TotalTokens      int               `json:"total_tokens"`
	Traces           []TraceEvent      `json:"traces"`
}

// Pipeline orchestrates baseline testing, review, sandbox verification, and noise filtering.
type Pipeline struct {
	reviewer *ReviewAgent
	verifier *VerifierAgent
	ws       *sandbox.Workspace
}

func NewPipeline(client llm.Client, ws *sandbox.Workspace) *Pipeline {
	return &Pipeline{
		reviewer: NewReviewAgent(client, ws),
		verifier: NewVerifierAgent(client, ws),
		ws:       ws,
	}
}

// Run executes the end-to-end PR review and sandbox verification pipeline.
func (p *Pipeline) Run(ctx context.Context, diff string) (*Report, error) {
	report := &Report{}

	// Step 1: Run baseline tests in sandbox to establish initial health.
	baseline, err := p.ws.RunGoTest(ctx, "./...", false)
	if err != nil {
		return nil, fmt.Errorf("baseline sandbox test: %w", err)
	}
	report.BaselineTestExit = baseline.ExitCode

	// Step 2: Run read-only ReviewAgent on the diff.
	findings, reviewRes, err := p.reviewer.Review(ctx, diff)
	if reviewRes != nil {
		report.TotalTokens += reviewRes.TotalTokens
		report.Traces = append(report.Traces, reviewRes.Traces...)
	}
	if err != nil {
		return report, fmt.Errorf("review stage: %w", err)
	}

	// Step 3: Verify each suspected finding inside the sandbox.
	for _, f := range findings {
		verified, verRes, err := p.verifier.Verify(ctx, f)
		if verRes != nil {
			report.TotalTokens += verRes.TotalTokens
			report.Traces = append(report.Traces, verRes.Traces...)
		}
		if err != nil {
			return report, fmt.Errorf("verify stage (%s:%d): %w", f.File, f.Line, err)
		}

		// Step 4: Filter out unverified findings to keep PR comments high-signal.
		if verified.Status == StatusVerifiedBug {
			report.VerifiedFindings = append(report.VerifiedFindings, *verified)
		} else {
			report.FilteredCount++
		}
	}

	return report, nil
}
