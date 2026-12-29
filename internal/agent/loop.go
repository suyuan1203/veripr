package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/veripr/veripr/internal/llm"
	"github.com/veripr/veripr/internal/tools"
)

var (
	ErrMaxStepsExceeded = errors.New("agent exceeded maximum step limit")
	ErrTokenBudgetHit   = errors.New("agent exceeded token budget")
)

// TraceEvent captures a single observable step during an agent run.
type TraceEvent struct {
	AgentName string        `json:"agent_name"`
	Step      int           `json:"step"`
	Kind      string        `json:"kind"` // "llm" or "tool"
	Detail    string        `json:"detail"`
	Duration  time.Duration `json:"duration_ms"`
	Tokens    int           `json:"tokens,omitempty"`
}

// LoopConfig controls safety bounds for an agent execution loop.
type LoopConfig struct {
	Name      string
	MaxSteps  int
	MaxTokens int
	OnTrace   func(TraceEvent)
}

// LoopResult holds the final assistant output and execution telemetry.
type LoopResult struct {
	Output      string
	TotalTokens int
	Traces      []TraceEvent
}

// RunLoop executes the core tool-calling agent loop with step limits,
// token budgets, and consecutive duplicate tool-call protection.
func RunLoop(
	ctx context.Context,
	client llm.Client,
	reg *tools.Registry,
	systemPrompt string,
	userPrompt string,
	cfg LoopConfig,
) (*LoopResult, error) {
	if cfg.MaxSteps <= 0 {
		cfg.MaxSteps = 8
	}
	if cfg.MaxTokens <= 0 {
		cfg.MaxTokens = 150000
	}

	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: systemPrompt},
		{Role: llm.RoleUser, Content: userPrompt},
	}

	res := &LoopResult{}
	var lastCallSig string

	for step := 1; step <= cfg.MaxSteps; step++ {
		if res.TotalTokens >= cfg.MaxTokens {
			return res, ErrTokenBudgetHit
		}

		start := time.Now()
		resp, err := client.Chat(ctx, llm.ChatRequest{
			Messages: messages,
			Tools:    reg.Definitions(),
		})
		if err != nil {
			return res, fmt.Errorf("%s step %d llm call: %w", cfg.Name, step, err)
		}

		res.TotalTokens += resp.Usage.TotalTokens
		llmEvent := TraceEvent{
			AgentName: cfg.Name,
			Step:      step,
			Kind:      "llm",
			Detail:    fmt.Sprintf("tool_calls=%d", len(resp.Message.ToolCalls)),
			Duration:  time.Since(start),
			Tokens:    resp.Usage.TotalTokens,
		}
		res.Traces = append(res.Traces, llmEvent)
		if cfg.OnTrace != nil {
			cfg.OnTrace(llmEvent)
		}

		messages = append(messages, resp.Message)

		// No tool calls means the model produced its final answer.
		if len(resp.Message.ToolCalls) == 0 {
			res.Output = resp.Message.Content
			return res, nil
		}

		for _, tc := range resp.Message.ToolCalls {
			sig := tc.Function.Name + ":" + tc.Function.Arguments
			toolStart := time.Now()

			var toolOut string
			if sig == lastCallSig {
				toolOut = "error: identical tool call repeated consecutively; try a different action or finalize your answer."
			} else {
				toolOut = reg.Execute(ctx, tc.Function.Name, tc.Function.Arguments)
				lastCallSig = sig
			}

			toolEvent := TraceEvent{
				AgentName: cfg.Name,
				Step:      step,
				Kind:      "tool",
				Detail:    fmt.Sprintf("%s(%s)", tc.Function.Name, truncateInline(tc.Function.Arguments, 120)),
				Duration:  time.Since(toolStart),
			}
			res.Traces = append(res.Traces, toolEvent)
			if cfg.OnTrace != nil {
				cfg.OnTrace(toolEvent)
			}

			messages = append(messages, llm.Message{
				Role:       llm.RoleTool,
				ToolCallID: tc.ID,
				Content:    toolOut,
			})
		}
	}

	return res, ErrMaxStepsExceeded
}

func truncateInline(s string, maxLen int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

// extractJSON strips optional markdown code fences around a JSON payload.
func extractJSON(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "```") {
		lines := strings.Split(trimmed, "\n")
		if len(lines) >= 2 {
			lines = lines[1:]
		}
		if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "```" {
			lines = lines[:len(lines)-1]
		}
		trimmed = strings.Join(lines, "\n")
	}
	return strings.TrimSpace(trimmed)
}
