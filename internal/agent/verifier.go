package agent

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/veripr/veripr/internal/llm"
	"github.com/veripr/veripr/internal/sandbox"
	"github.com/veripr/veripr/internal/tools"
)

// VerificationStatus indicates whether the sandbox test confirmed a suspected bug.
type VerificationStatus string

const (
	StatusVerifiedBug VerificationStatus = "VERIFIED_BUG"
	StatusUnverified  VerificationStatus = "UNVERIFIED"
)

// VerifiedFinding pairs a ReviewAgent finding with sandbox execution evidence.
type VerifiedFinding struct {
	Finding
	Status   VerificationStatus `json:"status"`
	TestFile string             `json:"test_file,omitempty"`
	Evidence string             `json:"evidence"`
}

const verifierSystemPrompt = `You are a Go test verification agent running inside an isolated sandbox.
Given a suspected bug finding, your job is to verify whether it is a REAL runtime defect:
1. Read the relevant code and its existing callers using read_file.
2. Write a minimal Go unit test (*_test.go) using write_test_file that calls EXISTING repository functions to reproduce the suspected defect.
3. Run the test with run_go_test (set race=true for concurrency issues).
4. If the test fails to compile, fix it with edit_test_file and re-run (up to 2 retries).
5. Strict verification rules to avoid false positives:
   - Mark status as "VERIFIED_BUG" ONLY if calling existing repository code triggers an unrecovered runtime panic, a Go race detector failure (WARNING: DATA RACE / concurrent map write), a deadlock, or an objectively wrong calculation on existing functions.
   - Do NOT fabricate hypothetical callers that omit nil checks when all real callers in the repository already guard against nil.
   - Do NOT fail a test using subjective API-style assertions (such as asserting a function "must return a non-nil error instead of (nil, nil)" or asserting arbitrary goroutine counts on properly synchronized code).
   - If existing repository functions execute safely without panic, race, or concrete failure, you MUST return status "UNVERIFIED".
6. Return ONLY a raw JSON object (no prose before or after):
{
  "status": "VERIFIED_BUG" or "UNVERIFIED",
  "test_file": "path/to/repro_test.go",
  "evidence": "Short summary of the sandbox test output proving or disproving the bug"
}`

// VerifierAgent writes reproduction tests and executes them in the sandbox.
type VerifierAgent struct {
	client    llm.Client
	ws        *sandbox.Workspace
	MaxTokens int
	OnTrace   func(TraceEvent)
}

func NewVerifierAgent(client llm.Client, ws *sandbox.Workspace) *VerifierAgent {
	return &VerifierAgent{
		client:    client,
		ws:        ws,
		MaxTokens: 200000,
	}
}

func (v *VerifierAgent) Verify(ctx context.Context, f Finding) (*VerifiedFinding, *LoopResult, error) {
	reg := tools.NewVerifierRegistry(v.ws)
	findingJSON, _ := json.MarshalIndent(f, "", "  ")
	userPrompt := fmt.Sprintf("Verify the following suspected bug by writing and running a Go test in the sandbox:\n\n%s", string(findingJSON))

	loopRes, err := RunLoop(ctx, v.client, reg, verifierSystemPrompt, userPrompt, LoopConfig{
		Name:      "VerifierAgent",
		MaxSteps:  12,
		MaxTokens: v.MaxTokens,
		OnTrace:   v.OnTrace,
	})
	if err != nil {
		return nil, loopRes, err
	}

	var verdict struct {
		Status   VerificationStatus `json:"status"`
		TestFile string             `json:"test_file"`
		Evidence string             `json:"evidence"`
	}
	if err := json.Unmarshal([]byte(extractJSON(loopRes.Output)), &verdict); err != nil {
		return nil, loopRes, fmt.Errorf("parse verifier verdict JSON: %w (raw=%q)", err, loopRes.Output)
	}

	return &VerifiedFinding{
		Finding:  f,
		Status:   verdict.Status,
		TestFile: verdict.TestFile,
		Evidence: verdict.Evidence,
	}, loopRes, nil
}
