package server

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/veripr/veripr/internal/llm"
)

func TestHealthAndWebhookSignature(t *testing.T) {
	srv := New(Config{
		LLMClient:     llm.NewScriptedClient(),
		WebhookSecret: "top-secret",
	})

	// 1. Health check.
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /healthz, got %d", rec.Code)
	}

	// 2. Invalid webhook signature must return 401.
	body := []byte(`{"zen":"Keep it logically awesome."}`)
	req = httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", "ping")
	req.Header.Set("X-Hub-Signature-256", "sha256=deadbeef")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad signature, got %d", rec.Code)
	}

	// 3. Valid webhook signature for ping must return 200.
	mac := hmac.New(sha256.New, []byte("top-secret"))
	mac.Write(body)
	validSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	req = httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", "ping")
	req.Header.Set("X-Hub-Signature-256", validSig)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid ping, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestCreateReviewAndSSEStream(t *testing.T) {
	repoDir := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/srvtest\n\ngo 1.22\n",
		"calc.go": `package srvtest

func Divide(a, b int) int {
	return a / b
}
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(repoDir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write fixture %s: %v", name, err)
		}
	}

	reproArgs, _ := json.Marshal(map[string]string{
		"path":    "divide_repro_test.go",
		"content": "package srvtest\n\nimport \"testing\"\n\nfunc TestDivideByZero(t *testing.T) { _ = Divide(1, 0) }\n",
	})

	mockLLM := llm.NewScriptedClient(
		llm.ChatResponse{
			Usage: llm.Usage{TotalTokens: 100},
			Message: llm.Message{
				Role: llm.RoleAssistant,
				Content: `[{
					"file": "calc.go",
					"line": 4,
					"severity": "high",
					"category": "logic_bug",
					"reason": "Divide does not guard against b == 0.",
					"verify_hint": "Call Divide(1, 0) in a unit test."
				}]`,
			},
		},
		llm.ChatResponse{
			Usage: llm.Usage{TotalTokens: 110},
			Message: llm.Message{
				Role: llm.RoleAssistant,
				ToolCalls: []llm.ToolCall{{
					ID:   "tc_1",
					Type: "function",
					Function: llm.FunctionCall{
						Name:      "write_test_file",
						Arguments: string(reproArgs),
					},
				}},
			},
		},
		llm.ChatResponse{
			Usage: llm.Usage{TotalTokens: 90},
			Message: llm.Message{
				Role: llm.RoleAssistant,
				ToolCalls: []llm.ToolCall{{
					ID:   "tc_2",
					Type: "function",
					Function: llm.FunctionCall{
						Name:      "run_go_test",
						Arguments: `{"package":"./...","race":false}`,
					},
				}},
			},
		},
		llm.ChatResponse{
			Usage: llm.Usage{TotalTokens: 80},
			Message: llm.Message{
				Role: llm.RoleAssistant,
				Content: `{
					"status": "VERIFIED_BUG",
					"test_file": "divide_repro_test.go",
					"evidence": "panic: runtime error: integer divide by zero"
				}`,
			},
		},
	)

	srv := New(Config{
		LLMClient:   mockLLM,
		SandboxMode: "local",
	})

	// Trigger async review job via POST /api/reviews.
	payload, _ := json.Marshal(createReviewRequest{
		RepoPath: repoDir,
		Diff:     "+ return a / b",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/reviews", bytes.NewReader(payload))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d (%s)", rec.Code, rec.Body.String())
	}

	var created ReviewJob
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created job: %v", err)
	}

	// Poll until job finishes.
	var finalJob ReviewJob
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		getReq := httptest.NewRequest(http.MethodGet, "/api/reviews/"+created.ID, nil)
		getRec := httptest.NewRecorder()
		srv.ServeHTTP(getRec, getReq)
		if err := json.Unmarshal(getRec.Body.Bytes(), &finalJob); err != nil {
			t.Fatalf("decode job: %v", err)
		}
		if finalJob.Status == StatusCompleted || finalJob.Status == StatusFailed {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	if finalJob.Status != StatusCompleted {
		t.Fatalf("expected completed status, got %s (err=%s)", finalJob.Status, finalJob.Error)
	}
	if finalJob.Report == nil || len(finalJob.Report.VerifiedFindings) != 1 {
		t.Fatalf("expected 1 verified finding, got %+v", finalJob.Report)
	}

	// Verify SSE replay endpoint emits trace and done events.
	sseReq := httptest.NewRequest(http.MethodGet, "/api/reviews/"+created.ID+"/stream", nil)
	sseRec := httptest.NewRecorder()
	srv.ServeHTTP(sseRec, sseReq)
	sseBody := sseRec.Body.String()
	if !strings.Contains(sseBody, "event: trace") || !strings.Contains(sseBody, "event: done") {
		t.Fatalf("expected trace and done SSE events, got:\n%s", sseBody)
	}
}
