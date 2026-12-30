package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/veripr/veripr/internal/llm"
	"github.com/veripr/veripr/internal/sandbox"
)

func TestPipelineEndToEndWithRealGoTestSandbox(t *testing.T) {
	// Create a minimal target Go module containing a real nil-pointer bug.
	repoDir := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/sample\n\ngo 1.22\n",
		"user.go": `package sample

type User struct {
	Name string
}

// GetUser returns (nil, nil) on cache miss.
func GetUser(id string) (*User, error) {
	if id == "missing" {
		return nil, nil
	}
	return &User{Name: "alice"}, nil
}
`,
		"handler.go": `package sample

func Greeting(id string) (string, error) {
	u, err := GetUser(id)
	if err != nil {
		return "", err
	}
	// Bug: dereferences u without checking u == nil.
	return "hello " + u.Name, nil
}
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(repoDir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write fixture %s: %v", name, err)
		}
	}

	ws, err := sandbox.NewWorkspace(repoDir, sandbox.NewLocalRunner(repoDir))
	if err != nil {
		t.Fatalf("NewWorkspace failed: %v", err)
	}

	reproTestCode := `package sample

import "testing"

func TestGreetingCacheMissPanics(t *testing.T) {
	_, _ = Greeting("missing")
}
`

	// Script the multi-step tool calls for ReviewAgent and VerifierAgent.
	mockLLM := llm.NewScriptedClient(
		// ReviewAgent step 1: search callers of GetUser.
		llm.ChatResponse{
			Usage: llm.Usage{TotalTokens: 120},
			Message: llm.Message{
				Role: llm.RoleAssistant,
				ToolCalls: []llm.ToolCall{{
					ID:   "call_1",
					Type: "function",
					Function: llm.FunctionCall{
						Name:      "search_code",
						Arguments: `{"query":"GetUser"}`,
					},
				}},
			},
		},
		// ReviewAgent step 2: inspect handler.go.
		llm.ChatResponse{
			Usage: llm.Usage{TotalTokens: 150},
			Message: llm.Message{
				Role: llm.RoleAssistant,
				ToolCalls: []llm.ToolCall{{
					ID:   "call_2",
					Type: "function",
					Function: llm.FunctionCall{
						Name:      "read_file",
						Arguments: `{"path":"handler.go","start_line":1,"end_line":20}`,
					},
				}},
			},
		},
		// ReviewAgent step 3: emit structured JSON finding.
		llm.ChatResponse{
			Usage: llm.Usage{TotalTokens: 180},
			Message: llm.Message{
				Role: llm.RoleAssistant,
				Content: `[{
					"file": "handler.go",
					"line": 9,
					"severity": "high",
					"category": "nil_pointer",
					"reason": "GetUser returns (nil, nil) on cache miss and Greeting dereferences u.Name without nil check.",
					"verify_hint": "Call Greeting(\"missing\") in a unit test to trigger nil pointer panic."
				}]`,
			},
		},
		// VerifierAgent step 1: write reproduction test into sandbox.
		llm.ChatResponse{
			Usage: llm.Usage{TotalTokens: 200},
			Message: llm.Message{
				Role: llm.RoleAssistant,
				ToolCalls: []llm.ToolCall{{
					ID:   "call_3",
					Type: "function",
					Function: llm.FunctionCall{
						Name:      "write_test_file",
						Arguments: mustJSON(map[string]string{"path": "repro_test.go", "content": reproTestCode}),
					},
				}},
			},
		},
		// VerifierAgent step 2: execute real `go test` in the sandbox.
		llm.ChatResponse{
			Usage: llm.Usage{TotalTokens: 160},
			Message: llm.Message{
				Role: llm.RoleAssistant,
				ToolCalls: []llm.ToolCall{{
					ID:   "call_4",
					Type: "function",
					Function: llm.FunctionCall{
						Name:      "run_go_test",
						Arguments: `{"package":"./...","race":false}`,
					},
				}},
			},
		},
		// VerifierAgent step 3: confirm bug based on sandbox panic output.
		llm.ChatResponse{
			Usage: llm.Usage{TotalTokens: 140},
			Message: llm.Message{
				Role: llm.RoleAssistant,
				Content: `{
					"status": "VERIFIED_BUG",
					"test_file": "repro_test.go",
					"evidence": "go test failed with runtime error: invalid memory address or nil pointer dereference in Greeting."
				}`,
			},
		},
	)

	pipeline := NewPipeline(mockLLM, ws)
	report, err := pipeline.Run(context.Background(), "+ return nil, nil on cache miss")
	if err != nil {
		t.Fatalf("Pipeline.Run failed: %v", err)
	}

	if report.BaselineTestExit != 0 {
		t.Fatalf("expected baseline exit code 0, got %d", report.BaselineTestExit)
	}
	if len(report.VerifiedFindings) != 1 {
		t.Fatalf("expected 1 verified finding, got %d", len(report.VerifiedFindings))
	}
	if report.VerifiedFindings[0].Status != StatusVerifiedBug {
		t.Fatalf("expected VERIFIED_BUG, got %s", report.VerifiedFindings[0].Status)
	}
	if report.TotalTokens != 950 {
		t.Fatalf("expected 950 total tokens, got %d", report.TotalTokens)
	}
	if len(report.Traces) == 0 {
		t.Fatalf("expected non-empty execution traces")
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func TestExtractJSONWithProseAndFences(t *testing.T) {
	raw := "The evidence is decisive: race detected.\n\n```json\n{\"status\":\"VERIFIED_BUG\",\"test_file\":\"a_test.go\",\"evidence\":\"race\"}\n```\n"
	got := extractJSON(raw)
	var parsed map[string]string
	if err := json.Unmarshal([]byte(got), &parsed); err != nil {
		t.Fatalf("failed to parse extracted JSON: %v (got=%q)", err, got)
	}
	if parsed["status"] != "VERIFIED_BUG" {
		t.Fatalf("expected VERIFIED_BUG, got %q", parsed["status"])
	}

	rawArr := "Summary:\n[{\"file\":\"handler.go\",\"line\":10}]\nDone."
	gotArr := extractJSON(rawArr)
	var arr []map[string]any
	if err := json.Unmarshal([]byte(gotArr), &arr); err != nil {
		t.Fatalf("failed to parse extracted array: %v (got=%q)", err, gotArr)
	}
	if len(arr) != 1 {
		t.Fatalf("expected 1 item, got %d", len(arr))
	}
}
